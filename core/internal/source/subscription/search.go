package subscription

import (
	"context"
	"encoding/json"
	"fmt"
	"net/url"
	"regexp"
	"strconv"

	"github.com/Conava/dux-music/core/internal/source"
)

var storefrontID = regexp.MustCompile("^[a-z]{2}$")

func (c *client) storefront(ctx context.Context) (string, error) {
	return requestOnce(ctx, &c.requests, "storefront", c.loadStorefront)
}

func (c *client) loadStorefront(ctx context.Context) (string, error) {
	if c.store != "" {
		return c.store, nil
	}
	var result struct{ Data []struct{ ID string } }
	if err := c.get(ctx, "/v1/me/storefront", &result); err != nil {
		return "", err
	}
	if len(result.Data) != 1 || !storefrontID.MatchString(result.Data[0].ID) {
		return "", source.ErrNotFound
	}
	c.store = "/v1/catalog/" + result.Data[0].ID
	return c.store, nil
}

type catalogItem struct {
	ID, Name   string
	Artists    []artist
	Images     []image
	Release    string `json:"release_date"`
	Count      int    `json:"total_tracks"`
	Tracks     page
	Attributes struct {
		Name, ArtistName, ReleaseDate string
		TrackCount                    int
		Artwork                       image
	}
	Relationships struct {
		Tracks, Albums page
		Artists        struct{ Data []artist }
	}
}

func (x catalogItem) cover() string {
	if len(x.Images) > 0 {
		return x.Images[0].URL
	}
	return x.Attributes.Artwork.URL
}

func (x catalogItem) artist(lib string) source.Artist {
	name := x.Name
	if name == "" {
		name = x.Attributes.Name
	}
	return source.Artist{Library: lib, ID: x.ID, Name: source.Clean(name), CoverID: x.cover()}
}

func (x catalogItem) album(lib string) source.Album {
	a := source.Album{Library: lib, ID: x.ID, Name: source.Clean(x.Name), Year: year(x.Release), CoverID: x.cover(), TrackCount: x.Count}
	if len(x.Artists) > 0 {
		a.Artist = source.Clean(x.Artists[0].Name)
		a.ArtistID = x.Artists[0].ID
	}
	if x.Attributes.Name != "" {
		a.Name = source.Clean(x.Attributes.Name)
		a.TrackCount = x.Attributes.TrackCount
		a.Artist = source.Clean(x.Attributes.ArtistName)
		a.Year = year(x.Attributes.ReleaseDate)
		if len(x.Relationships.Artists.Data) > 0 {
			a.ArtistID = x.Relationships.Artists.Data[0].ID
		}
	}
	return a
}

func (s *Source) remember(tracks []source.Track) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.extra)+len(tracks) > maxSongs {
		clear(s.extra)
	}
	for _, t := range tracks {
		s.extra[t.ID] = t
	}
}

func (s *Source) CatalogSearch(ctx context.Context, query string, limit int) (source.CatalogResult, error) {
	var out source.CatalogResult
	q := url.QueryEscape(source.Clean(query))
	if q == "" {
		return out, nil
	}
	limit = min(10, max(1, limit))
	var songs []song
	var albums, artists []catalogItem
	if s.lib.Kind == Spotify {
		var reply struct {
			Tracks          struct{ Items []song }
			Albums, Artists struct{ Items []catalogItem }
		}
		path := fmt.Sprintf("/v1/search?type=track,album,artist&limit=%d&q=%s", limit, q)
		if err := s.api.get(ctx, path, &reply); err != nil {
			return out, err
		}
		songs, albums, artists = reply.Tracks.Items, reply.Albums.Items, reply.Artists.Items
	} else {
		base, err := s.api.storefront(ctx)
		if err != nil {
			return out, err
		}
		var reply struct {
			Results struct {
				Songs           struct{ Data []song }
				Albums, Artists struct{ Data []catalogItem }
			}
		}
		path := fmt.Sprintf("%s/search?types=songs,albums,artists&limit=%d&term=%s", base, limit, q)
		if err := s.api.get(ctx, path, &reply); err != nil {
			return out, err
		}
		songs, albums, artists = reply.Results.Songs.Data, reply.Results.Albums.Data, reply.Results.Artists.Data
	}
	for _, x := range songs {
		t := s.api.track(x)
		if t.ID == "" {
			continue
		}
		if s.lib.Kind == Apple {
			for _, a := range albums {
				if t.AlbumID == "" && a.Attributes.Name == t.Album && a.Attributes.ArtistName == t.Artist {
					t.AlbumID = a.ID
					break
				}
			}
			for _, a := range artists {
				if t.ArtistID == "" && a.Attributes.Name == t.Artist {
					t.ArtistID = a.ID
					break
				}
			}
		}
		out.Tracks = append(out.Tracks, t)
	}
	for _, a := range albums {
		if validID.MatchString(a.ID) {
			out.Albums = append(out.Albums, a.album(s.lib.ID))
		}
	}
	for _, a := range artists {
		if validID.MatchString(a.ID) {
			out.Artists = append(out.Artists, a.artist(s.lib.ID))
		}
	}
	s.remember(out.Tracks)
	return out, nil
}

func (c *client) item(ctx context.Context, kind, id string) (catalogItem, error) {
	var x catalogItem
	if !validID.MatchString(id) {
		return x, source.ErrNotFound
	}
	if c.kind == Spotify {
		err := c.get(ctx, "/v1/"+kind+"/"+id, &x)
		return x, err
	}
	base, err := c.storefront(ctx)
	if err != nil {
		return x, err
	}
	var reply struct{ Data []catalogItem }
	include := "tracks,artists"
	if kind == "artists" {
		include = "albums"
	}
	if err := c.get(ctx, base+"/"+kind+"/"+id+"?include="+include, &reply); err != nil {
		return x, err
	}
	if len(reply.Data) != 1 {
		return x, source.ErrNotFound
	}
	return reply.Data[0], nil
}

func (s *Source) CatalogAlbum(ctx context.Context, id string) (source.Album, error) {
	x, err := s.api.item(ctx, "albums", id)
	if err != nil {
		return source.Album{}, err
	}
	a := x.album(s.lib.ID)
	add := func(raw json.RawMessage) error {
		var row song
		if err := json.Unmarshal(raw, &row); err != nil {
			return err
		}
		t := s.api.track(row)
		if t.ID == "" {
			return nil
		}
		t.AlbumID, t.Album, t.AlbumArtist, t.CoverID, t.Year = a.ID, a.Name, a.Artist, a.CoverID, a.Year
		if s.lib.Kind == Apple {
			t.ArtistID = a.ArtistID
		}
		if len(a.Tracks) >= maxSongs {
			return source.ErrUnsupported
		}
		a.Tracks = append(a.Tracks, t)
		a.Duration += t.Duration
		return nil
	}
	p := x.Tracks
	rows := p.Items
	if s.lib.Kind == Apple {
		p = x.Relationships.Tracks
		rows = p.Data
	}
	if rows == nil && s.lib.Kind == Spotify {
		p.Next = "/v1/albums/" + id + "/tracks?limit=50"
	}
	for _, row := range rows {
		if err := add(row); err != nil {
			return a, err
		}
	}
	if err := s.api.pages(ctx, p.Next, add); err != nil {
		return a, err
	}
	a.TrackCount = len(a.Tracks)
	s.remember(a.Tracks)
	return a, nil
}

func (s *Source) CatalogArtist(ctx context.Context, id string) (source.ArtistPage, error) {
	x, err := s.api.item(ctx, "artists", id)
	if err != nil {
		return source.ArtistPage{}, err
	}
	albums, err := s.CatalogArtistAlbums(ctx, id, "albums")
	if err != nil {
		return source.ArtistPage{}, err
	}
	return source.ArtistPage{Artist: x.artist(s.lib.ID), Sections: []source.ArtistSection{{ID: "albums", Title: "Albums", Albums: albums}}}, nil
}

func (s *Source) CatalogArtistAlbums(ctx context.Context, id, section string) ([]source.Album, error) {
	if !validID.MatchString(id) || section != "albums" {
		return nil, source.ErrNotFound
	}
	path := "/v1/artists/" + id + "/albums?limit=50"
	if s.lib.Kind == Apple {
		base, err := s.api.storefront(ctx)
		if err != nil {
			return nil, err
		}
		path = base + "/artists/" + id + "/albums"
	}
	var albums []source.Album
	err := s.api.pages(ctx, path, func(raw json.RawMessage) error {
		var x catalogItem
		if err := json.Unmarshal(raw, &x); err != nil {
			return err
		}
		if validID.MatchString(x.ID) {
			albums = append(albums, x.album(s.lib.ID))
		}
		if len(albums) > 10000 {
			return source.ErrUnsupported
		}
		return nil
	})
	return albums, err
}

func (s *Source) CatalogPlaylist(ctx context.Context, id string) (source.Playlist, error) {
	return s.Playlist(ctx, id)
}

func (c *client) catalogSong(ctx context.Context, id string) (song, error) {
	if _, err := strconv.ParseUint(id, 10, 64); err != nil {
		return song{}, source.ErrNotFound
	}
	base, err := c.storefront(ctx)
	if err != nil {
		return song{}, err
	}
	var page struct{ Data []song }
	if err := c.get(ctx, base+"/songs/"+id, &page); err != nil {
		return song{}, err
	}
	if len(page.Data) != 1 {
		return song{}, source.ErrNotFound
	}
	return page.Data[0], nil
}
