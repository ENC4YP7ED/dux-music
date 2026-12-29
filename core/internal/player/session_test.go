package player

import (
	"context"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Conava/dux-music/core/internal/source"
	"github.com/Conava/dux-music/core/internal/testenv"
	"github.com/stretchr/testify/require"
)

type testSession struct {
	local string
	end   chan struct{}
	heard chan string
}

func (s *testSession) Stream(_ context.Context, ref source.Ref) (Stream, error) {
	if ref.Library == "local" {
		return Stream{URL: s.local}, nil
	}
	return Stream{Playback: s}, nil
}

func (s *testSession) Play(ctx context.Context, id string, initial source.Transport, changes <-chan source.Transport, report func(source.Progress)) error {
	if id == "unavailable" {
		return source.ErrNotFound
	}
	v := source.Progress{Position: *initial.Position, Paused: *initial.Paused}
	report(v)
	s.heard <- id
	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-s.end:
			return nil
		case cmd := <-changes:
			if cmd.Paused != nil {
				v.Paused = *cmd.Paused
			}
			if cmd.Position != nil {
				v.Position = *cmd.Position
			}
			report(v)
		}
	}
}

func TestProviderQueue(t *testing.T) {
	steps := testenv.NewSteps(t)
	steps.Step("the provider keeps the local queue")
	dir := t.TempDir()
	res := &testSession{local: filepath.Join(dir, "local.wav"), end: make(chan struct{}, 1), heard: make(chan string, 8)}
	writeWAV(t, res.local, 0.5)
	rec := &recorder{}
	p := New(Config{Socket: filepath.Join(dir, "mpv.sock"), Resolver: res, Publish: rec.publish, Backend: BackendBuiltin})
	useNull(t)
	ctx := run(t, t.Context(), p)
	tracks := []source.Track{{Library: "sdk", ID: "one", Title: "One", Duration: 60}, {Library: "local", ID: "local", Title: "Local", Duration: 0.5}, {Library: "sdk", ID: "two", Title: "Two", Duration: 45}}
	require.NoError(steps, p.Play(ctx, tracks, 0, Origin{Kind: "adhoc"}))
	wait := func(id string) {
		t.Helper()
		select {
		case got := <-res.heard:
			require.Equal(steps, id, got)
		case <-time.After(testenv.Wait):
			t.Fatal("did not play " + id)
		}
	}
	wait("one")
	require.ErrorIs(steps, p.SetRemote(ctx, &silentRemote{}, true), source.ErrUnsupported)
	require.NoError(steps, p.RemoteUpdate(ctx, 0, 45, true, 0))
	before, err := p.Status(ctx)
	require.NoError(steps, err)
	require.Equal(steps, StatePlaying, before.State)
	require.Equal(steps, "sdk", before.PlaysFrom)
	steps.Step("pause and seek without casting")
	require.NoError(steps, p.Pause(ctx))
	require.NoError(steps, p.Seek(ctx, 8, false))
	require.Eventually(steps, func() bool {
		st, err := p.Status(ctx)
		return err == nil && st.State == StatePaused && !st.Casting && st.Position == 8 && !st.CanCrossfade
	}, testenv.Wait, 10*time.Millisecond)
	steps.Step("repeat the same song, then continue through a local file")
	require.NoError(steps, p.Resume(ctx))
	require.NoError(steps, p.SetRepeat(ctx, RepeatOne))
	res.end <- struct{}{}
	wait("one")
	require.NoError(steps, p.SetRepeat(ctx, RepeatOff))
	res.end <- struct{}{}
	wait("two")
	require.True(steps, rec.saw(func(st Status) bool { return st.Index == 1 && st.State == StatePlaying }))
	steps.Step("the next song keeps its volume")
	require.NoError(steps, p.SetVolume(ctx, 37, false))
	require.NoError(steps, p.Play(ctx, []source.Track{tracks[0], tracks[2]}, 0, Origin{Kind: "adhoc"}))
	wait("one")
	require.NoError(steps, p.Next(ctx))
	wait("two")
	st, err := p.Status(ctx)
	require.NoError(steps, err)
	require.Equal(steps, StatePlaying, st.State)
	require.Equal(steps, 37.0, st.Volume)
	require.NoError(steps, p.Pause(ctx))
	steps.Step("previous stays paused")
	require.NoError(steps, p.Previous(ctx))
	wait("one")
	st, err = p.Status(ctx)
	require.NoError(steps, err)
	require.Equal(steps, StatePaused, st.State)
	require.NoError(steps, p.Stop(ctx))
	st, err = p.Status(ctx)
	require.NoError(steps, err)
	require.Equal(steps, StateStopped, st.State)
}

func TestProviderPauseCarriesBackToLocalFiles(t *testing.T) {
	tdir := t.TempDir()
	res := &testSession{local: filepath.Join(tdir, "local.wav"), heard: make(chan string, 1)}
	writeWAV(t, res.local, 30)
	p := New(Config{Socket: filepath.Join(tdir, "mpv.sock"), Resolver: res, Backend: BackendBuiltin, Publish: (&recorder{}).publish})
	useNull(t)
	ctx := run(t, t.Context(), p)
	local := source.Track{ID: "local", Library: "local", Duration: 30}
	online := source.Track{ID: "online", Library: "external", Duration: 30}
	require.NoError(t, p.Play(ctx, []source.Track{local, online, local}, 0, Origin{Kind: "adhoc"}))
	require.NoError(t, p.Next(ctx))
	select {
	case <-res.heard:
	case <-time.After(testenv.Wait):
		t.Fatal("provider did not start")
	}
	require.NoError(t, p.Pause(ctx))
	require.NoError(t, p.Next(ctx))
	st, err := p.Status(ctx)
	require.NoError(t, err)
	require.Equal(t, 2, st.Index)
	require.Equal(t, StatePaused, st.State)
	var actual string
	require.NoError(t, p.do(ctx, func(ctx context.Context) error {
		value, err := p.cmd(ctx, "get_property", "pause")
		actual = string(value)
		return err
	}))
	require.Equal(t, "true", actual)
}

func TestProviderErrorSkipsUnavailableSong(t *testing.T) {
	res := &testSession{heard: make(chan string, 1)}
	p := New(Config{Socket: filepath.Join(t.TempDir(), "mpv.sock"), Resolver: res, Backend: BackendBuiltin, Publish: (&recorder{}).publish})
	ctx := run(t, t.Context(), p)
	tracks := []source.Track{{Library: "sdk", ID: "unavailable"}, {Library: "sdk", ID: "next"}}
	require.NoError(t, p.Play(ctx, tracks, 0, Origin{Kind: "adhoc"}))
	select {
	case id := <-res.heard:
		require.Equal(t, "next", id)
	case <-time.After(testenv.Wait):
		t.Fatal("the queue stopped at an unavailable song")
	}
}

type subscriptionCopy struct {
	*testSession
	failed atomic.Bool
}

func (r *subscriptionCopy) Stream(ctx context.Context, ref source.Ref) (Stream, error) {
	if !r.failed.Load() {
		return Stream{Playback: r.testSession, Copy: &source.Track{ID: "unavailable", Library: "sdk"}}, nil
	}
	return r.testSession.Stream(ctx, ref)
}

func (r *subscriptionCopy) CopyFailed(ref source.Ref) { r.failed.Store(true) }
func (r *subscriptionCopy) CopyBroke(ref source.Ref)  { r.failed.Store(true) }

func TestUnavailableProviderCopy(t *testing.T) {
	dir := t.TempDir()
	r := &subscriptionCopy{testSession: &testSession{local: filepath.Join(dir, "own.wav")}}
	writeWAV(t, r.local, 30)
	useNull(t)
	p := New(Config{Socket: filepath.Join(dir, "mpv.sock"), Resolver: r, Backend: BackendBuiltin, Publish: (&recorder{}).publish})
	ctx := run(t, t.Context(), p)
	require.NoError(t, p.Play(ctx, []source.Track{{Library: "local", ID: "own", Duration: 30}}, 0, Origin{Kind: "adhoc"}))
	require.Eventually(t, func() bool {
		st, err := p.Status(ctx)
		return err == nil && r.failed.Load() && st.State == StatePlaying && st.PlaysFrom == "local" && !st.Loading
	}, testenv.Wait, 10*time.Millisecond)
}
