package subscription

import (
	"encoding/json"
	"net/http"
	"testing"
	"time"

	"github.com/Conava/dux-music/core/internal/source"
	"github.com/Conava/dux-music/core/internal/testenv"
	"github.com/stretchr/testify/require"
)

func TestCatalogBrowse(t *testing.T) {
	const appleTrack = `{"id":"345","type":"songs","attributes":{"name":"First","artistName":"Artist","albumName":"Album"}}`
	const appleAlbum = `{"id":"a","attributes":{"name":"Album","artistName":"Artist"},"relationships":{"artists":{"data":[{"id":"artist"}]},"tracks":{"data":[` + appleTrack + `]}}}`
	const appleArtist = `{"id":"artist","attributes":{"name":"Artist"}}`
	const spotifyAlbum = `{"id":"a","name":"Album","artists":[{"id":"artist","name":"Artist"}],"tracks":{"items":[` + first + `]}}`
	const spotifyArtist = `{"id":"artist","name":"Artist"}`
	for _, tc := range []struct {
		kind, song string
		replies    map[string]string
	}{
		{Apple, "345", map[string]string{
			"/v1/me/storefront": `{"data":[{"id":"gb"}]}`,
			"/v1/catalog/gb/search?types=songs,albums,artists&limit=10&term=a+%26+b": `{"results":{"songs":{"data":[` + appleTrack + `]},"albums":{"data":[` + appleAlbum + `]},"artists":{"data":[` + appleArtist + `]}}}`,
			"/v1/catalog/gb/albums/a?include=tracks,artists":                         `{"data":[` + appleAlbum + `]}`,
			"/v1/catalog/gb/artists/artist?include=albums":                           `{"data":[` + appleArtist + `]}`,
			"/v1/catalog/gb/artists/artist/albums":                                   `{"data":[` + appleAlbum + `]}`,
		}},
		{Spotify, "one", map[string]string{
			"/v1/search?type=track,album,artist&limit=10&q=a+%26+b": `{"tracks":{"items":[` + first + `]},"albums":{"items":[` + spotifyAlbum + `]},"artists":{"items":[` + spotifyArtist + `]}}`,
			"/v1/albums/a":                       spotifyAlbum,
			"/v1/artists/artist":                 spotifyArtist,
			"/v1/artists/artist/albums?limit=50": `{"items":[` + spotifyAlbum + `]}`,
		}},
	} {
		t.Run(tc.kind, func(t *testing.T) {
			ctx := t.Context()
			steps := testenv.NewSteps(t)
			lib := source.Library{ID: "test", Kind: tc.kind}
			src, err := Factory(lib, source.Env{})
			require.NoError(steps, err)
			s := src.(*Source)
			s.api.auth = account{Access: "access", Expires: time.Now().Add(time.Hour), Developer: "developer", User: "user"}
			s.api.http.Transport = transport(func(r *http.Request) (*http.Response, error) {
				body, ok := tc.replies[r.URL.RequestURI()]
				require.True(steps, ok, r.URL.RequestURI())
				return response(200, body), nil
			})
			steps.Step("search outside the saved library")
			got, err := s.CatalogSearch(ctx, "a & b", 20)
			require.NoError(steps, err)
			require.Len(steps, got.Tracks, 1)
			require.Len(steps, got.Albums, 1)
			require.Len(steps, got.Artists, 1)
			require.Equal(steps, source.Ref{Library: "test", ID: tc.song}, got.Tracks[0].Ref())
			steps.Step("open an artist's release and queue the song")
			artist, err := s.CatalogArtist(ctx, got.Artists[0].ID)
			require.NoError(steps, err)
			require.Len(steps, artist.Sections, 1)
			require.Len(steps, artist.Sections[0].Albums, 1)
			album, err := s.CatalogAlbum(ctx, artist.Sections[0].Albums[0].ID)
			require.NoError(steps, err)
			require.Len(steps, album.Tracks, 1)
			item, err := s.Track(ctx, tc.song)
			require.NoError(steps, err)
			require.Equal(steps, album.Tracks[0], item)
			require.Equal(steps, "Album", item.Album)
		})
	}
}

func TestRefreshTokenRotation(t *testing.T) {
	for _, tc := range []struct{ reply, want string }{
		{`{"access_token":"new","expires_in":3600}`, "old"},
		{`{"access_token":"new","refresh_token":"rotated","expires_in":3600}`, "rotated"},
	} {
		t.Run(tc.want, func(t *testing.T) {
			saved := &memory{value: `{"ClientID":"app","Refresh":"old"}`}
			c := newClient(source.Library{ID: "test", Kind: Spotify}, saved)
			c.http.Transport = transport(func(r *http.Request) (*http.Response, error) {
				require.Equal(t, tokenURL, r.URL.String())
				require.Equal(t, "app", r.FormValue("client_id"))
				require.Equal(t, "old", r.FormValue("refresh_token"))
				require.Equal(t, "refresh_token", r.FormValue("grant_type"))
				return response(200, tc.reply), nil
			})
			_, err := c.credentials(t.Context())
			require.NoError(t, err)
			var a account
			require.NoError(t, json.Unmarshal([]byte(saved.value), &a))
			require.Equal(t, tc.want, a.Refresh)
			require.Equal(t, "new", a.Access)
		})
	}
}
