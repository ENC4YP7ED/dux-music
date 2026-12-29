package subscription

import (
	"context"
	"encoding/json"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/Conava/dux-music/core/internal/source"
	"github.com/Conava/dux-music/core/internal/testenv"
	"github.com/stretchr/testify/require"
	"golang.org/x/net/websocket"
)

func TestSoloistProgress(t *testing.T) {
	var snap soloistState
	require.NoError(t, json.Unmarshal([]byte(`{"status":"playing","position":{"position_ms":4200,"timestamp_ms":5000,"speed":1}}`), &snap))
	require.Equal(t, source.Progress{Position: 5.7}, snap.progress(time.UnixMilli(6500)))
	snap.Status = "paused"
	require.Equal(t, source.Progress{Position: 4.2, Paused: true}, snap.progress(time.UnixMilli(6500)))
}

func TestSoloistControls(t *testing.T) {
	steps := testenv.NewSteps(t)
	dir := t.TempDir()
	const cmd = `#!/bin/sh
set -eu
case "$1" in
setup-api-key)
    read -r key
    [ "$key" = "test-key" ]
    ;;
--device-name)
    [ "$2" = "Dux Music" ]
    [ "$3" = "--data-dir" ]
    [ "$5" = "--pair" ] && exit 0
    printf '%s\n' "$@" > "$4/args"
    exec /bin/sleep 15
    ;;
*) exit 1 ;;
esac
`
	require.NoError(steps, os.WriteFile(filepath.Join(dir, "soloist"), []byte(cmd), 0700))
	t.Setenv("PATH", dir)
	commands := make(chan map[string]any, 5)
	server := httptest.NewServer(websocket.Handler(func(ws *websocket.Conn) {
		defer ws.Close()
		if websocket.Message.Send(ws, `{"type":"playback_state","status":"playing","item":{"uri":"spotify:track:one"},"position":{"position_ms":1750}}`) != nil {
			return
		}
		for {
			var cmd map[string]any
			if websocket.JSON.Receive(ws, &cmd) != nil {
				return
			}
			select {
			case commands <- cmd:
			case <-t.Context().Done():
				return
			}
		}
	}))
	defer server.Close()
	addr, err := url.Parse(server.URL)
	require.NoError(steps, err)
	require.NoError(steps, os.WriteFile(filepath.Join(dir, "ws.addr"), []byte(addr.Hostname()), 0600))
	require.NoError(steps, os.WriteFile(filepath.Join(dir, "ws.port"), []byte(addr.Port()), 0600))
	steps.Step("pair without passing the key as an argument")
	require.NoError(steps, setupSoloist(t.Context(), dir, "test-key"))
	s := Source{lib: source.Library{Kind: Spotify}, profile: dir}
	paused, volume, pos := true, 34.0, 0.0
	changes := make(chan source.Transport, 1)
	events := make(chan source.Progress, 4)
	done := make(chan error, 1)
	ctx, cancel := context.WithTimeout(t.Context(), testenv.Wait)
	defer cancel()
	go func() {
		done <- s.Play(ctx, "one", source.Transport{Paused: &paused, Position: &pos, Volume: &volume}, changes, func(p source.Progress) {
			select {
			case events <- p:
			case <-ctx.Done():
			}
		})
	}()
	receive := func() source.Progress {
		t.Helper()
		select {
		case progress := <-events:
			return progress
		case err := <-done:
			t.Fatalf("playback ended early: %v", err)
		case <-ctx.Done():
			t.Fatal(ctx.Err())
		}
		return source.Progress{}
	}
	steps.Step("restore without starting audio, then resume one song")
	require.True(steps, receive().Paused)
	require.NoFileExists(steps, filepath.Join(dir, "args"))
	resume := false
	changes <- source.Transport{Paused: &resume}
	require.Equal(steps, 1.75, receive().Position)
	args, err := os.ReadFile(filepath.Join(dir, "args"))
	require.NoError(steps, err)
	require.Contains(steps, string(args), "--initial-volume\n34\n--single-track\nspotify:track:one")
	steps.Step("seek in milliseconds, pause and stop the process")
	seek := 12.5
	level := 17.0
	changes <- source.Transport{Paused: &paused, Position: &seek, Volume: &level}
	for _, want := range []map[string]any{
		{"type": "command", "command": "set_volume", "volume": 17.0},
		{"type": "command", "command": "seek", "position_ms": 12500.0},
		{"type": "command", "command": "pause"},
	} {
		select {
		case got := <-commands:
			require.Equal(steps, want, got)
		case <-ctx.Done():
			t.Fatal("missing Soloist command", want)
		}
	}
	cancel()
	select {
	case err := <-done:
		require.ErrorIs(steps, err, context.Canceled)
	case <-time.After(testenv.Wait):
		t.Fatal("Soloist did not stop")
	}
}

func TestQueuedSongCannotRecreateARemovedProfile(t *testing.T) {
	for _, kind := range []string{Spotify, Apple} {
		t.Run(kind, func(t *testing.T) {
			dir := filepath.Join(t.TempDir(), "removed")
			src := Source{lib: source.Library{Kind: kind}, profile: dir}
			paused, level, pos := false, 40.0, 0.0
			initial := source.Transport{Paused: &paused, Volume: &level, Position: &pos}
			t.Setenv("PATH", t.TempDir())
			err := src.Play(t.Context(), "123", initial, nil, func(source.Progress) {})
			require.ErrorIs(t, err, source.ErrSignInNeeded)
			require.NoDirExists(t, dir)
		})
	}
}
