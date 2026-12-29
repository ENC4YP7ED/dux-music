// Package subscription indexes account libraries whose audio stays in a
// provider playback engine. Catalog IDs and library IDs are kept distinct.
package subscription

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/Conava/dux-music/core/internal/source"
)

const (
	Spotify  = "spotify"
	Apple    = "applemusic"
	maxSongs = 100000
)

type Source struct {
	lib     source.Library
	covers  string
	profile string
	api     *client
	mu      sync.RWMutex
	current *snapshot
	extra   map[string]source.Track
}

func Factory(lib source.Library, env source.Env) (source.Source, error) {
	if lib.Kind != Spotify && lib.Kind != Apple {
		return nil, source.ErrUnsupported
	}
	return &Source{
		lib: lib, api: newClient(lib, env.Secrets),
		profile: lib.PlaybackProfile(env.StateDir),
		covers:  filepath.Join(env.CacheDir, "covers", lib.ID),
		extra:   make(map[string]source.Track),
	}, nil
}

func (s *Source) Library() source.Library { return s.lib }

func (s *Source) Close() error {
	s.api.stop()
	// Finish any keyring write before the manager deletes this grant.
	_, _, _ = s.api.requests.Do("credentials", func() (any, error) { return nil, errSignIn })
	return nil
}

func (s *Source) StreamURL(context.Context, string) (string, error) { return "", source.ErrUnsupported }

func (s *Source) CatalogBusy(context.Context) bool { return false }

type snapshot struct {
	at      time.Time
	stamp   string
	songs   []source.Track
	byID    map[string]int
	matches map[string]string
	albums  []source.Album
	artists []source.Artist
}

func newSnapshot() *snapshot {
	return &snapshot{byID: make(map[string]int), matches: make(map[string]string)}
}

func (b *snapshot) add(t source.Track) error {
	if t.ID == "" || t.Title == "" {
		return errors.New("incomplete library song")
	}
	if _, ok := b.byID[t.ID]; ok {
		return nil
	}
	if len(b.songs) >= maxSongs {
		return errors.New("library exceeds the 100000 song limit")
	}
	b.byID[t.ID] = len(b.songs)
	b.songs = append(b.songs, t)
	return nil
}

func (b *snapshot) group() {
	albums := map[string]int{}
	artists := map[string]int{}
	for _, t := range b.songs {
		for _, credit := range t.Artists {
			if _, ok := artists[credit.ID]; ok || credit.ID == "" {
				continue
			}
			artists[credit.ID] = len(b.artists)
			b.artists = append(b.artists, source.Artist{Library: t.Library, ID: credit.ID, Name: credit.Name, CoverID: t.CoverID})
		}
		if t.AlbumID == "" {
			continue
		}
		n, ok := albums[t.AlbumID]
		if !ok {
			n = len(b.albums)
			albums[t.AlbumID] = n
			b.albums = append(b.albums, source.Album{
				Library: t.Library, ID: t.AlbumID, Name: t.Album,
				Artist: t.AlbumArtist, ArtistID: t.ArtistID, Year: t.Year, CoverID: t.CoverID,
			})
			if a, ok := artists[t.ArtistID]; ok {
				b.artists[a].AlbumCount++
			}
		}
		b.albums[n].TrackCount++
		b.albums[n].Duration += t.Duration
	}
}

func (s *Source) read(ctx context.Context, stamp *string) (*snapshot, error) {
	s.mu.RLock()
	held := s.current
	s.mu.RUnlock()
	// An automatic check and the walk it starts pass the same old stamp.
	// A manual sync of the current stamp must still ask the service.
	if held != nil && (stamp == nil || *stamp != held.stamp && time.Since(held.at) < 10*time.Second) {
		return held, nil
	}
	return requestOnce(ctx, &s.api.requests, "library", s.refresh)
}

func (s *Source) refresh(ctx context.Context) (*snapshot, error) {
	b := newSnapshot()
	if err := s.api.library(ctx, b); err != nil {
		return nil, err
	}
	// Timestamps change on every check. Only start another index walk when
	// the provider actually returned different library metadata.
	digest := sha256.New()
	enc := json.NewEncoder(digest)
	for i := range b.songs {
		if err := enc.Encode(&b.songs[i]); err != nil {
			return nil, err
		}
	}
	b.stamp = fmt.Sprintf("%x", digest.Sum(nil))
	b.group()
	b.at = time.Now()
	s.mu.Lock()
	s.current = b
	s.mu.Unlock()
	return b, nil
}

func (s *Source) CatalogChanged(ctx context.Context, stamp string) (bool, string, error) {
	b, err := s.read(ctx, &stamp)
	if err != nil {
		return false, "", err
	}
	return stamp != b.stamp, b.stamp, nil
}

func (s *Source) TrackPage(ctx context.Context, q source.TrackQuery) (source.TrackPage, error) {
	b, err := s.read(ctx, nil)
	if err != nil {
		return source.TrackPage{}, err
	}
	start := min(max(0, q.Offset), len(b.songs))
	end := len(b.songs)
	if q.Limit > 0 {
		end = start + min(q.Limit, end-start)
	}
	return source.TrackPage{Tracks: slices.Clone(b.songs[start:end]), Total: len(b.songs)}, nil
}

func (s *Source) Track(ctx context.Context, id string) (source.Track, error) {
	s.mu.RLock()
	if b := s.current; b != nil {
		if i, ok := b.byID[id]; ok {
			t := b.songs[i]
			s.mu.RUnlock()
			return t, nil
		}
	}
	t, ok := s.extra[id]
	s.mu.RUnlock()
	if ok {
		return t, nil
	}
	return s.api.song(ctx, id)
}

func (s *Source) Artists(ctx context.Context) ([]source.Artist, error) {
	b, err := s.read(ctx, nil)
	if err != nil {
		return nil, err
	}
	return slices.Clone(b.artists), nil
}

func (s *Source) Albums(ctx context.Context, artist string) ([]source.Album, error) {
	b, err := s.read(ctx, nil)
	if err != nil {
		return nil, err
	}
	var out []source.Album
	for _, a := range b.albums {
		if artist == "" || a.ArtistID == artist {
			out = append(out, a)
		}
	}
	return out, nil
}

func (s *Source) Album(ctx context.Context, id string) (source.Album, error) {
	b, err := s.read(ctx, nil)
	if err != nil {
		return source.Album{}, err
	}
	for _, a := range b.albums {
		if a.ID == id {
			for _, t := range b.songs {
				if t.AlbumID == id {
					a.Tracks = append(a.Tracks, t)
				}
			}
			slices.SortStableFunc(a.Tracks, func(x, y source.Track) int {
				if x.DiscNo != y.DiscNo {
					return x.DiscNo - y.DiscNo
				}
				return x.TrackNo - y.TrackNo
			})
			return a, nil
		}
	}
	return source.Album{}, source.ErrNotFound
}

func (s *Source) Search(ctx context.Context, q string, limit int) (source.SearchResult, error) {
	b, err := s.read(ctx, nil)
	if err != nil {
		return source.SearchResult{}, err
	}
	q = strings.ToLower(strings.TrimSpace(q))
	var out source.SearchResult
	for _, t := range b.songs {
		if strings.Contains(strings.ToLower(t.Title+" "+t.Artist+" "+t.Album), q) {
			out.Tracks = append(out.Tracks, t)
			if len(out.Tracks) == limit {
				break
			}
		}
	}
	return out, nil
}

func (s *Source) Playlists(ctx context.Context) ([]source.Playlist, error) { return s.api.lists(ctx) }

func (s *Source) Playlist(ctx context.Context, id string) (source.Playlist, error) {
	p, err := s.api.list(ctx, id)
	if err != nil {
		return source.Playlist{}, err
	}
	s.remember(p.Tracks)
	return p, nil
}

func (s *Source) imageURL(id string, size int) (string, error) {
	u, err := url.Parse(id)
	if err != nil || u.Scheme != "https" || u.User != nil {
		return "", source.ErrNotFound
	}
	if !strings.HasSuffix(u.Host, ".scdn.co") && !strings.HasSuffix(u.Host, ".spotifycdn.com") && !strings.HasSuffix(u.Host, ".mzstatic.com") {
		return "", source.ErrNotFound
	}
	pixels := fmt.Sprint(min(2000, max(128, size)))
	return strings.NewReplacer("{w}", pixels, "{h}", pixels, "{f}", "jpg").Replace(id), nil
}
