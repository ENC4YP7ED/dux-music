package subscription

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/Conava/dux-music/core/internal/source"
)

type artist struct{ ID, Name string }

type image struct{ URL string }

type record struct {
	ID, Name string
	Artists  []artist
	Images   []image
	Release  string `json:"release_date"`
	Tracks   page
}

type song struct {
	ID, Name, Type string
	Artists        []artist
	Album          record
	Duration       int  `json:"duration_ms"`
	Number         int  `json:"track_number"`
	Disc           int  `json:"disc_number"`
	Local          bool `json:"is_local"`
	Attributes     struct {
		Name, ArtistName, AlbumName, ReleaseDate, DateAdded string
		TrackNumber, DiscNumber, DurationInMillis           int
		Artwork                                             image
		PlayParams                                          struct{ CatalogID string }
	}
	Relationships struct {
		Catalog, Artists, Albums struct {
			Data []struct {
				ID         string
				Attributes struct{ Name, ArtistName string }
			}
		}
	}
}

func (x song) catalogID() string {
	id := x.Attributes.PlayParams.CatalogID
	if data := x.Relationships.Catalog.Data; len(data) > 0 {
		id = data[0].ID
	}
	if _, err := strconv.ParseUint(id, 10, 64); err != nil {
		return ""
	}
	return id
}

func year(date string) int { n, _ := strconv.Atoi(date[:min(4, len(date))]); return n }

func key(s string) string {
	if s == "" {
		return ""
	}
	sum := sha256.Sum256([]byte(s))
	return fmt.Sprintf("%x", sum[:12])
}

func (c *client) track(x song) source.Track {
	t := source.Track{ID: x.ID, Library: c.id}
	if !validID.MatchString(x.ID) || x.Local {
		return source.Track{}
	}
	if c.kind == Apple {
		if x.Type != "" && x.Type != "library-songs" && x.Type != "songs" {
			return source.Track{}
		}
		a := x.Attributes
		t.Title = source.Clean(a.Name)
		t.Artist = source.Clean(a.ArtistName)
		t.Album = source.Clean(a.AlbumName)
		t.AlbumArtist = t.Artist
		if data := x.Relationships.Artists.Data; len(data) > 0 && validID.MatchString(data[0].ID) {
			t.ArtistID = data[0].ID
		} else if x.Type == "library-songs" {
			t.ArtistID = key(t.Artist)
		}
		for _, artist := range x.Relationships.Artists.Data {
			name := source.Clean(artist.Attributes.Name)
			if name != "" && validID.MatchString(artist.ID) {
				t.Artists = append(t.Artists, source.ArtistRef{ID: artist.ID, Name: name})
			}
		}
		if data := x.Relationships.Albums.Data; len(data) > 0 && validID.MatchString(data[0].ID) {
			t.AlbumID = data[0].ID
			t.AlbumArtist = cmp.Or(source.Clean(data[0].Attributes.ArtistName), t.Artist)
		} else if x.Type == "library-songs" && t.Album != "" {
			t.AlbumID = key(t.Artist + "\x00" + t.Album)
		}
		t.TrackNo, t.DiscNo = a.TrackNumber, a.DiscNumber
		t.Duration = float64(a.DurationInMillis) / 1000
		t.Year = year(a.ReleaseDate)
		t.CoverID = a.Artwork.URL
		if d, err := time.Parse(time.RFC3339, a.DateAdded); err == nil {
			t.Added = d.Unix()
		}
	} else {
		if x.Type != "" && x.Type != "track" {
			return source.Track{}
		}
		t.Title = source.Clean(x.Name)
		var names []string
		for _, a := range x.Artists {
			name := source.Clean(a.Name)
			if name == "" {
				continue
			}
			if !validID.MatchString(a.ID) {
				a.ID = ""
			}
			t.Artists = append(t.Artists, source.ArtistRef{ID: a.ID, Name: name})
			names = append(names, name)
		}
		if len(t.Artists) > 0 {
			t.ArtistID = t.Artists[0].ID
			t.Artist = source.Clean(strings.Join(names, ", "))
		}
		if validID.MatchString(x.Album.ID) {
			t.AlbumID = x.Album.ID
		}
		t.Album = source.Clean(x.Album.Name)
		t.AlbumArtist = t.Artist
		if len(x.Album.Artists) > 0 {
			t.AlbumArtist = source.Clean(x.Album.Artists[0].Name)
		}
		t.TrackNo, t.DiscNo = x.Number, x.Disc
		t.Duration = float64(x.Duration) / 1000
		t.Year = year(x.Album.Release)
		if len(x.Album.Images) > 0 {
			t.CoverID = x.Album.Images[0].URL
		}
	}
	if len(t.Artists) == 0 {
		t.Artists = source.SingleArtist(t.Artist, t.ArtistID)
	}
	return t
}

func (c *client) library(ctx context.Context, b *snapshot) error {
	if c.kind == Apple {
		return c.pages(ctx, "/v1/me/library/songs?limit=100&include=albums,artists,catalog", func(row json.RawMessage) error {
			var x song
			if err := json.Unmarshal(row, &x); err != nil {
				return err
			}
			if id := x.catalogID(); id != "" {
				b.matches[x.ID] = id
			}
			return b.add(c.track(x))
		})
	}
	err := c.pages(ctx, "/v1/me/tracks?limit=50", func(row json.RawMessage) error {
		var item struct {
			Track song
			Added string `json:"added_at"`
		}
		if err := json.Unmarshal(row, &item); err != nil {
			return err
		}
		if item.Track.Local || item.Track.ID == "" {
			return nil
		}
		t := c.track(item.Track)
		t.Favorite = true
		if d, err := time.Parse(time.RFC3339, item.Added); err == nil {
			t.Added = d.Unix()
			t.FavoritedAt = t.Added
		}
		return b.add(t)
	})
	if err != nil {
		return err
	}
	return c.pages(ctx, "/v1/me/albums?limit=50", func(row json.RawMessage) error {
		var item struct{ Album record }
		if err := json.Unmarshal(row, &item); err != nil {
			return err
		}
		a := item.Album
		if !validID.MatchString(a.ID) {
			return source.ErrNotFound
		}
		tracks := a.Tracks
		a.Tracks = page{}
		add := func(raw json.RawMessage) error {
			var x song
			if err := json.Unmarshal(raw, &x); err != nil {
				return err
			}
			x.Album = a
			return b.add(c.track(x))
		}
		for _, raw := range tracks.Items {
			if err := add(raw); err != nil {
				return err
			}
		}
		if tracks.Items == nil {
			tracks.Next = "/v1/albums/" + a.ID + "/tracks?limit=50"
		}
		return c.pages(ctx, tracks.Next, add)
	})
}

func (c *client) appleSong(ctx context.Context, id string) (song, error) {
	var p struct{ Data []song }
	if !validID.MatchString(id) {
		return song{}, source.ErrNotFound
	}
	if err := c.get(ctx, "/v1/me/library/songs/"+id+"?include=catalog", &p); err != nil {
		return song{}, err
	}
	if len(p.Data) != 1 {
		return song{}, source.ErrNotFound
	}
	return p.Data[0], nil
}

func (c *client) song(ctx context.Context, id string) (source.Track, error) {
	if !validID.MatchString(id) {
		return source.Track{}, source.ErrNotFound
	}
	var x song
	var err error
	if c.kind == Apple {
		if _, e := strconv.ParseUint(id, 10, 64); e == nil {
			x, err = c.catalogSong(ctx, id)
		} else {
			x, err = c.appleSong(ctx, id)
		}
	} else {
		err = c.get(ctx, "/v1/tracks/"+id, &x)
	}
	if err != nil {
		return source.Track{}, err
	}
	t := c.track(x)
	if t.ID == "" {
		return t, source.ErrNotFound
	}
	return t, nil
}

type listInfo struct {
	ID, Name   string
	Attributes struct {
		Name    string
		Artwork image
	}
	Images        []image
	Tracks, Items struct{ Total int }
}

func (c *client) lists(ctx context.Context) ([]source.Playlist, error) {
	path := "/v1/me/playlists?limit=50"
	if c.kind == Apple {
		path = "/v1/me/library/playlists?limit=100"
	}
	var out []source.Playlist
	err := c.pages(ctx, path, func(row json.RawMessage) error {
		var x listInfo
		if err := json.Unmarshal(row, &x); err != nil {
			return err
		}
		if !validID.MatchString(x.ID) {
			return source.ErrNotFound
		}
		p := source.Playlist{
			ID: x.ID, Library: c.id, Name: source.Clean(cmp.Or(x.Name, x.Attributes.Name)),
			TrackCount: cmp.Or(x.Items.Total, x.Tracks.Total), ReadOnly: true, CoverID: x.Attributes.Artwork.URL,
		}
		if len(x.Images) > 0 {
			p.CoverID = x.Images[0].URL
		}
		out = append(out, p)
		return nil
	})
	return out, err
}

func (c *client) list(ctx context.Context, id string) (source.Playlist, error) {
	if !validID.MatchString(id) {
		return source.Playlist{}, source.ErrNotFound
	}
	lists, err := c.lists(ctx)
	if err != nil {
		return source.Playlist{}, err
	}
	var p source.Playlist
	for _, l := range lists {
		if l.ID == id {
			p = l
			break
		}
	}
	if p.ID == "" {
		return p, source.ErrNotFound
	}
	path := "/v1/playlists/" + id + "/items?limit=50"
	if c.kind == Apple {
		path = "/v1/me/library/playlists/" + id + "/tracks?limit=100"
	}
	err = c.pages(ctx, path, func(row json.RawMessage) error {
		var x song
		if c.kind == Spotify {
			var wrapper struct{ Item, Track *song }
			if err := json.Unmarshal(row, &wrapper); err != nil {
				return err
			}
			value := cmp.Or(wrapper.Item, wrapper.Track)
			if value == nil {
				return nil
			}
			x = *value
		} else if err := json.Unmarshal(row, &x); err != nil {
			return err
		}
		t := c.track(x)
		if t.ID == "" {
			return nil
		}
		if len(p.Tracks) >= maxSongs {
			return fmt.Errorf("playlist exceeds %d songs", maxSongs)
		}
		p.Tracks = append(p.Tracks, t)
		p.Duration += t.Duration
		return nil
	})
	p.TrackCount = len(p.Tracks)
	return p, err
}

func (s *Source) applePlaybackID(ctx context.Context, id string) (string, error) {
	if _, err := strconv.ParseUint(id, 10, 64); err == nil {
		return id, nil
	}
	s.mu.RLock()
	var match string
	if s.current != nil {
		match = s.current.matches[id]
	}
	s.mu.RUnlock()
	if match != "" {
		return match, nil
	}
	// Playlists and queues restored before the first sync can name an item
	// whose catalog counterpart is not in this snapshot.
	x, err := s.api.appleSong(ctx, id)
	if err != nil {
		return "", err
	}
	if cat := x.catalogID(); cat != "" {
		return cat, nil
	}
	return "", fmt.Errorf("song has no Apple Music catalog match")
}
