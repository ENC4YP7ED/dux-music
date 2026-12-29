package source

import (
	"context"
	"path/filepath"
)

// PlaybackDir belongs to one library. Its player may keep a paired device
// or a MusicKit profile there, including when that library is disabled.
func PlaybackDir(state, id string) string {
	if !filepath.IsAbs(state) || !filepath.IsLocal(id) || id == "." || filepath.Base(id) != id {
		return ""
	}
	return filepath.Join(state, "playback", id)
}

const ConfigPlaybackProfile = "playbackProfile"

// Each authorization gets a fresh profile so canceling a new sign-in
// leaves the current account and its local playlists intact.
func (l Library) PlaybackProfile(state string) string {
	dir := PlaybackDir(state, l.ID)
	slot, _ := l.Config[ConfigPlaybackProfile].(string)
	if dir == "" || !filepath.IsLocal(slot) || slot == "." || filepath.Base(slot) != slot {
		return ""
	}
	return filepath.Join(dir, slot)
}

// A refresh from a previous sign-in must never replace a new grant.
func (l Library) PlaybackKey() string {
	slot, _ := l.Config[ConfigPlaybackProfile].(string)
	return "playback:" + slot
}

// Playback is for sources that render their own audio. Play returns nil
// only at the end of the item. The source must stop when ctx is canceled.
type Playback interface {
	Play(ctx context.Context, id string, initial Transport, changes <-chan Transport, report func(Progress)) error
}

// A nil field leaves that part of the transport unchanged.
type Transport struct {
	Paused   *bool
	Position *float64
	Volume   *float64
}

type Progress struct {
	Position float64
	Paused   bool
}
