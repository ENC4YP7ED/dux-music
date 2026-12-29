package main

import (
	"context"
	"errors"
	"os"
	"sync"
	"time"

	"github.com/duxlabs-dev/dux-go/log"

	"github.com/Conava/dux-music/core/internal/ipc"
	"github.com/Conava/dux-music/core/internal/library"
	"github.com/Conava/dux-music/core/internal/player"
	"github.com/Conava/dux-music/core/internal/source"
	"github.com/Conava/dux-music/core/internal/source/subscription"
)

func init() {
	addFeatureFunc(func() feature {
		var mu sync.Mutex
		var cancel context.CancelFunc
		stop := func() {
			mu.Lock()
			defer mu.Unlock()
			if cancel != nil {
				cancel()
			}
		}
		return feature{stop: stop, register: func(r *ipc.Registry, d *daemon) {
			r.Group("subscription", func(ctx context.Context, w *ipc.ConnWriter, req ipc.Request) {
				if req.Method == "subscription.cancel" {
					stop()
					ipc.ReplyOK(w, req.ID, nil)
					return
				}
				mu.Lock()
				if cancel != nil {
					mu.Unlock()
					w.RespondError(req.ID, "another sign-in is in progress")
					return
				}
				ctx, cancel = context.WithTimeout(ctx, 4*time.Minute)
				mu.Unlock()
				defer func() { mu.Lock(); cancel(); cancel = nil; mu.Unlock() }()
				ipc.Reply(w, req.ID)(addSubscription(ctx, d, req.Params))
			}, ipc.MethodSpec{Name: "subscription.connect", Desc: "Authorize and sync a music account", Params: []ipc.ParamSpec{
				ipc.Req("kind", "spotify or applemusic"),
				ipc.Opt("library", "Sign in to this source again"),
				ipc.Opt("clientId", "Spotify Web API client ID"),
				ipc.Req("password", "Soloist API key or Apple developer token. Use password=-"),
			}},
				ipc.MethodSpec{Name: "subscription.cancel", Desc: "Cancel music account authorization"})
		}}
	})
}

func addSubscription(ctx context.Context, d *daemon, params map[string]any) (source.Library, error) {
	kind := ipc.Str(params, "kind")
	name := map[string]string{subscription.Spotify: "Spotify", subscription.Apple: "Apple Music"}[kind]
	if name == "" {
		return source.Library{}, source.ErrUnsupported
	}
	if ipc.Str(params, "password") == "" {
		return source.Library{}, errors.New("enter the service key")
	}
	libs, err := d.Libraries.List(ctx)
	if err != nil {
		return source.Library{}, err
	}
	id := ipc.Str(params, "library")
	var previous *source.Library
	for _, l := range libs {
		if l.Kind != kind {
			continue
		}
		if id != l.ID {
			return source.Library{}, errors.New("this account type is already connected")
		}
		previous = &l.Library
	}
	renew := id != ""
	if renew {
		if previous == nil {
			return source.Library{}, source.ErrNotFound
		}
		status, err := d.Player.Status(ctx)
		if err != nil {
			return source.Library{}, err
		}
		if status.State != player.StateStopped && (status.PlaysFrom == id || status.Track != nil && status.Track.Library == id) {
			return source.Library{}, errors.New("stop playback from this source before signing in again")
		}
	} else {
		id = source.NewID()
	}
	lib := source.Library{ID: id, Kind: kind, Name: name, Config: map[string]any{source.ConfigPlaybackProfile: source.NewID()}}
	dir := lib.PlaybackProfile(d.StateDir)
	if dir == "" {
		return source.Library{}, errors.New("missing state directory for playback")
	}
	connected := false
	defer func() {
		if !connected {
			_ = os.RemoveAll(dir)
			if !renew {
				_ = os.Remove(source.PlaybackDir(d.StateDir, id))
			}
		}
	}()
	key, err := subscription.Connect(ctx, kind, dir, ipc.Str(params, "clientId"), ipc.Str(params, "password"))
	if err != nil {
		return source.Library{}, err
	}
	if err = ctx.Err(); err != nil {
		return source.Library{}, err
	}
	dropKey := func(k string) {
		if err := d.Secrets.DeleteKey(id, k); err != nil {
			log.Warnf("library %s: could not remove old account key: %v", id, err)
		}
	}
	secrets := map[string]string{lib.PlaybackKey(): key}
	if renew {
		nextKey := lib.PlaybackKey()
		lib, err = d.Libraries.Update(ctx, id, "", lib.Config, secrets)
		if err != nil {
			dropKey(nextKey)
		}
	} else {
		lib, err = d.Libraries.AddWithID(ctx, id, kind, name, lib.Config, secrets)
	}
	if err != nil {
		return source.Library{}, err
	}
	connected = true
	if previous != nil {
		if old := previous.PlaybackProfile(d.StateDir); old != "" {
			dropKey(previous.PlaybackKey())
			_ = os.RemoveAll(old)
		}
	}
	d.Bus.Publish(library.TopicLibraries, map[string]any{"type": "changed"})
	return lib, nil
}
