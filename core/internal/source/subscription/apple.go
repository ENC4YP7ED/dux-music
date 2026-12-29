package subscription

import (
	"bufio"
	"context"
	_ "embed"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"time"

	"github.com/Conava/dux-music/core/internal/source"
)

//go:embed musickit.py
var helper string

var kitSlot = make(chan struct{}, 1)
var errKit = errors.New("could not start Apple Music. Check MusicKit authorization, subscription and Qt WebEngine protected playback")

func musicKit(ctx context.Context, profile string, a account, id string, initial source.Transport, changes <-chan source.Transport, report func(source.Progress)) (string, error) {
	select {
	case kitSlot <- struct{}{}:
		defer func() { <-kitSlot }()
	case <-ctx.Done():
		return "", ctx.Err()
	}
	if profile == "" || !filepath.IsAbs(profile) {
		return "", errSignIn
	}
	if id == "" {
		if err := os.MkdirAll(profile, 0700); err != nil {
			return "", err
		}
	}
	run, cancel := context.WithCancel(ctx)
	defer cancel()
	cmd := exec.CommandContext(run, "/usr/bin/python3", "-I", "-u", "-c", helper)
	in, err := cmd.StdinPipe()
	if err != nil {
		return "", err
	}
	out, err := cmd.StdoutPipe()
	if err != nil {
		return "", err
	}
	if err = cmd.Start(); err != nil {
		return "", errKit
	}
	// A stalled WebEngine event loop cannot run its own timeout.
	var watchdog *time.Timer
	if id != "" {
		watchdog = time.AfterFunc(50*time.Second, cancel)
		defer watchdog.Stop()
	}
	// Let WebEngine flush the authorized profile on a clean exit. A stop
	// still cancels the command immediately.
	defer func() {
		timer := time.AfterFunc(3*time.Second, cancel)
		defer timer.Stop()
		_ = cmd.Wait()
		_ = in.Close()
	}()
	encoder := json.NewEncoder(in)
	if encoder.Encode(map[string]any{"profile": profile, "id": id, "developer": a.Developer, "user": a.User, "initial": initial}) != nil {
		cancel()
		return "", errKit
	}
	type event struct {
		Token       string
		Ended       bool
		Expired     bool
		Unavailable bool
		Position    *float64
		Paused      bool
	}
	events := make(chan event)
	go func() {
		defer close(events)
		scan := bufio.NewScanner(out)
		for scan.Scan() {
			var e event
			if json.Unmarshal(scan.Bytes(), &e) != nil {
				return
			}
			select {
			case events <- e:
			case <-run.Done():
				return
			}
		}
	}()
	for {
		select {
		case <-ctx.Done():
			return "", ctx.Err()
		case change := <-changes:
			if encoder.Encode(change) != nil {
				return "", errKit
			}
		case e, ok := <-events:
			if !ok {
				return "", errKit
			}
			if e.Unavailable {
				return "", errors.New("install PyQt6 with Qt WebEngine for /usr/bin/python3 to use Apple Music")
			}
			if e.Expired {
				return "", errSignIn
			}
			if id == "" && e.Token != "" {
				return e.Token, nil
			}
			if id != "" && e.Ended {
				return "", nil
			}
			if e.Position != nil && report != nil {
				watchdog.Reset(20 * time.Second)
				report(source.Progress{Position: *e.Position, Paused: e.Paused})
			}
		}
	}
}
