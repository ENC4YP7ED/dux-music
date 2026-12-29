package subscription

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"golang.org/x/net/websocket"

	"github.com/Conava/dux-music/core/internal/source"
)

var soloistSlot = make(chan struct{}, 1)
var errSoloist = errors.New("could not play this track with Spotify Soloist. Check pairing, Premium and the Soloist version")

func setupSoloist(ctx context.Context, dir, key string) error {
	if len(key) < 1 || len(key) > 4096 || strings.ContainsAny(key, "\r\n") {
		return errors.New("invalid Soloist key")
	}
	select {
	case soloistSlot <- struct{}{}:
		defer func() { <-soloistSlot }()
	default:
		return source.ErrBusy
	}
	if err := os.MkdirAll(dir, 0700); err != nil {
		return err
	}
	setup := exec.CommandContext(ctx, "soloist", "setup-api-key", "--data-dir", dir)
	setup.Stdin = strings.NewReader(key + "\n")
	if err := setup.Run(); err != nil {
		return errors.New("could not save the key with Spotify Soloist")
	}
	pair := exec.CommandContext(ctx, "soloist", "--device-name", "Dux Music", "--data-dir", dir, "--pair")
	if err := pair.Run(); err != nil {
		return errors.New("could not pair Spotify. Select Dux Music in Spotify Connect")
	}
	return nil
}

func volume(v float64) int { return int(min(100, max(0, v)) + 0.5) }

type soloistState struct {
	Type     string
	Item     struct{ URI string }
	Status   string
	Position struct {
		MS    float64 `json:"position_ms"`
		At    int64   `json:"timestamp_ms"`
		Speed float64
	}
}

// Soloist reports the position when the clock last changed.
func (v soloistState) progress(now time.Time) source.Progress {
	ms := v.Position.MS
	if v.Status == "playing" && v.Position.At > 0 && v.Position.Speed > 0 {
		ms += float64(max(0, now.UnixMilli()-v.Position.At)) * v.Position.Speed
	}
	return source.Progress{Position: ms / 1000, Paused: v.Status == "paused"}
}

func (s *Source) soloist(ctx context.Context, id string, initial source.Transport, changes <-chan source.Transport, report func(source.Progress)) error {
	select {
	case soloistSlot <- struct{}{}:
		defer func() { <-soloistSlot }()
	case <-ctx.Done():
		return ctx.Err()
	}
	run, cancel := context.WithCancel(ctx)
	defer cancel()
	args := []string{
		"--device-name", "Dux Music", "--data-dir", s.profile,
		"--cache-dir", filepath.Join(s.profile, "cache"), "--cache-size", "256",
		"--ws", "127.0.0.1:0", "--initial-volume", strconv.Itoa(volume(*initial.Volume)),
		"--single-track", "spotify:track:" + id,
	}
	cmd := exec.CommandContext(run, "soloist", args...)
	cmd.Cancel = func() error { return cmd.Process.Signal(os.Interrupt) }
	cmd.WaitDelay = time.Second
	if err := cmd.Start(); err != nil {
		return errors.New("install Spotify Soloist for playback")
	}
	done := make(chan error, 1)
	go func() { done <- cmd.Wait(); close(done) }()
	defer func() { cancel(); <-done }()
	// The port only exists after Soloist has opened its listener.
	retry := time.NewTicker(100 * time.Millisecond)
	defer retry.Stop()
	start := time.NewTimer(25 * time.Second)
	defer start.Stop()
	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-done:
			return errSoloist
		case <-start.C:
			return errSoloist
		case <-retry.C:
			ws := soloistSocket(run, s.profile)
			if ws == nil {
				continue
			}
			retry.Stop()
			defer ws.Close()
			return controlSoloist(run, ws, done, id, initial, changes, report)
		}
	}
}

func soloistSocket(ctx context.Context, dir string) *websocket.Conn {
	addr, err := os.ReadFile(filepath.Join(dir, "ws.addr"))
	if err != nil || strings.TrimSpace(string(addr)) != "127.0.0.1" {
		return nil
	}
	raw, err := os.ReadFile(filepath.Join(dir, "ws.port"))
	if err != nil {
		return nil
	}
	port, err := strconv.ParseUint(strings.TrimSpace(string(raw)), 10, 16)
	if err != nil || port == 0 {
		return nil
	}
	config, err := websocket.NewConfig("ws://127.0.0.1:"+strconv.Itoa(int(port))+"/", "http://127.0.0.1")
	if err != nil {
		return nil
	}
	dial, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	ws, err := config.DialContext(dial)
	if err != nil {
		return nil
	}
	ws.MaxPayloadBytes = 2 << 20
	return ws
}

func sendControl(ws *websocket.Conn, cmd string, field string, value any) error {
	msg := map[string]any{"type": "command", "command": cmd}
	if field != "" {
		msg[field] = value
	}
	if ws.SetWriteDeadline(time.Now().Add(2*time.Second)) != nil || websocket.JSON.Send(ws, msg) != nil {
		return errSoloist
	}
	return nil
}

func sendChanges(ws *websocket.Conn, v source.Transport) error {
	if v.Volume != nil {
		if err := sendControl(ws, "set_volume", "volume", volume(*v.Volume)); err != nil {
			return err
		}
	}
	if v.Position != nil {
		if err := sendControl(ws, "seek", "position_ms", int64(*v.Position*1000)); err != nil {
			return err
		}
	}
	if v.Paused != nil {
		cmd := "play"
		if *v.Paused {
			cmd = "pause"
		}
		return sendControl(ws, cmd, "", nil)
	}
	return nil
}

func controlSoloist(ctx context.Context, ws *websocket.Conn, done <-chan error, id string, initial source.Transport, changes <-chan source.Transport, report func(source.Progress)) error {
	events := make(chan soloistState)
	go func() {
		defer close(events)
		for {
			var event soloistState
			if websocket.JSON.Receive(ws, &event) != nil {
				return
			}
			select {
			case events <- event:
			case <-ctx.Done():
				return
			}
		}
	}()
	tick := time.NewTicker(500 * time.Millisecond)
	defer tick.Stop()
	check := time.NewTicker(10 * time.Second)
	defer check.Stop()
	timeout := time.NewTimer(25 * time.Second)
	defer timeout.Stop()
	var state soloistState
	var commands <-chan source.Transport
	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case err := <-done:
			if ctx.Err() != nil {
				return ctx.Err()
			}
			if err != nil || commands == nil {
				return errSoloist
			}
			return nil
		case <-timeout.C:
			return errSoloist
		case <-check.C:
			if commands != nil && events != nil {
				if err := sendControl(ws, "get_state", "", nil); err != nil {
					return err
				}
			}
		case v := <-commands:
			if err := sendChanges(ws, v); err != nil {
				return err
			}
		case <-tick.C:
			if commands != nil && state.Status == "playing" {
				report(state.progress(time.Now()))
			}
		case event, ok := <-events:
			if !ok {
				// In single-track mode a clean process exit signals the end.
				events = nil
				timeout.Reset(3 * time.Second)
				continue
			}
			switch event.Type {
			case "error":
				return errSoloist
			case "playback_state":
				if event.Item.URI != "" && event.Item.URI != "spotify:track:"+id {
					return errSoloist
				}
				state = event
			case "playback_changed":
				state.Status = event.Status
			case "position_sync":
				state.Position = event.Position
			default:
				continue
			}
			if state.Status != "playing" && state.Status != "paused" {
				continue
			}
			timeout.Reset(25 * time.Second)
			if commands == nil {
				commands = changes
				if *initial.Position > 0 {
					if err := sendChanges(ws, source.Transport{Position: initial.Position}); err != nil {
						return err
					}
					continue
				}
			}
			report(state.progress(time.Now()))
		}
	}
}
