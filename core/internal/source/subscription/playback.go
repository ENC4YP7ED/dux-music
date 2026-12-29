package subscription

import (
	"context"
	"os"

	"github.com/Conava/dux-music/core/internal/source"
)

func (s *Source) Play(ctx context.Context, id string, initial source.Transport, changes <-chan source.Transport, report func(source.Progress)) error {
	if !validID.MatchString(id) {
		return source.ErrNotFound
	}
	// A restored paused queue must not start a subscription stream.
	for *initial.Paused {
		report(source.Progress{Paused: true, Position: *initial.Position})
		select {
		case <-ctx.Done():
			return ctx.Err()
		case cmd := <-changes:
			if cmd.Position != nil {
				initial.Position = cmd.Position
			}
			if cmd.Volume != nil {
				initial.Volume = cmd.Volume
			}
			if cmd.Paused != nil {
				initial.Paused = cmd.Paused
			}
		}
	}
	// A resolved queue entry can outlive a removed or renewed account.
	if dir, err := os.Stat(s.profile); err != nil || !dir.IsDir() {
		return errSignIn
	}
	if s.lib.Kind == Spotify {
		return s.soloist(ctx, id, initial, changes, report)
	}
	catalog, err := s.applePlaybackID(ctx, id)
	if err != nil {
		return err
	}
	a, err := s.api.credentials(ctx)
	if err != nil {
		return err
	}
	_, err = musicKit(ctx, s.profile, a, catalog, initial, changes, report)
	return err
}
