package subscription

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Conava/dux-music/core/internal/library"
	"github.com/Conava/dux-music/core/internal/source"
	"github.com/Conava/dux-music/core/internal/testenv"
	"github.com/stretchr/testify/require"
)

func TestMain(m *testing.M) { testenv.Main(m) }

type transport func(*http.Request) (*http.Response, error)

func (f transport) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func response(status int, text string) *http.Response {
	return &http.Response{StatusCode: status, Body: io.NopCloser(strings.NewReader(text)), Header: make(http.Header)}
}

type memory struct{ value string }

func (m *memory) Get(string, string) (string, error) { return m.value, nil }
func (m *memory) Set(_, _, v string) error           { m.value = v; return nil }
func (m *memory) Delete(string) error                { m.value = ""; return nil }

func catalogTransport(kind string) transport {
	return transport(func(r *http.Request) (*http.Response, error) {
		if kind == Apple && (r.Header.Get("Authorization") != "Bearer developer" ||
			r.Header.Get("Music-User-Token") != "user" || r.Header.Get("Origin") != "http://127.0.0.1:43829") {
			return response(403, ""), nil
		}
		if kind == Spotify && (r.Header.Get("Authorization") != "Bearer access" ||
			r.Header.Get("Music-User-Token") != "" || r.Header.Get("Origin") != "") {
			return response(403, ""), nil
		}
		v, ok := fixture[r.URL.RequestURI()]
		if !ok {
			return response(404, ""), nil
		}
		return response(200, v), nil
	})
}

func TestAccountSync(t *testing.T) {
	for _, kind := range []string{Apple, Spotify} {
		t.Run(kind, func(t *testing.T) {
			ctx := t.Context()
			steps := testenv.NewSteps(t)
			steps.Step("a subscription requires authorization")
			store, err := library.Open(ctx, filepath.Join(t.TempDir(), "index.db"))
			require.NoError(steps, err)
			defer store.Close()
			data, _ := json.Marshal(account{Access: "access", Expires: time.Now().Add(time.Hour), Developer: "developer", User: "user"})
			secrets := &memory{}
			env := source.Env{Secrets: secrets, CacheDir: t.TempDir(), StateDir: t.TempDir()}
			var catalog *Source
			factory := func(lib source.Library, env source.Env) (source.Source, error) {
				src, err := Factory(lib, env)
				if err != nil {
					return nil, err
				}
				catalog = src.(*Source)
				catalog.api.http.Transport = catalogTransport(kind)
				return catalog, nil
			}
			m := library.NewManager(store, source.Registry{kind: factory}, env)
			defer m.Close()
			cfg := map[string]any{source.ConfigPlaybackProfile: "first"}
			_, err = m.Add(ctx, kind, "Music", cfg, nil)
			require.ErrorContains(steps, err, "subscription.connect")

			steps.Step("sync distinct tracks for playback without a stream URL")
			lib, err := m.Add(ctx, kind, "Music", cfg, map[string]string{"playback:first": string(data)})
			require.NoError(steps, err)
			_, err = m.Sync(ctx, lib.ID, nil)
			require.NoError(steps, err)
			page, err := store.TrackPage(ctx, lib.ID, source.TrackQuery{Limit: 20})
			require.NoError(steps, err)
			require.Len(steps, page.Tracks, 2)
			st, err := m.Stream(ctx, page.Tracks[0].Ref())
			require.NoError(steps, err)
			require.NotNil(steps, st.Playback)
			require.Empty(steps, st.URL)
			steps.Step("playlist duplicates and artist credits survive")
			playlist, err := catalog.Playlist(ctx, "p")
			require.NoError(steps, err)
			require.Len(steps, playlist.Tracks, 2)
			require.Equal(steps, playlist.Tracks[0].ID, playlist.Tracks[1].ID)
			if kind == Apple {
				id, err := catalog.applePlaybackID(ctx, "i.1")
				require.NoError(steps, err)
				require.Equal(steps, "345", id)
				row, err := catalog.Track(ctx, "i.1")
				require.NoError(steps, err)
				require.Equal(steps, "l.1", row.AlbumID)
				require.Equal(steps, "r.1", row.ArtistID)
				require.Equal(steps, "Various", row.AlbumArtist)
			} else {
				row, err := catalog.Track(ctx, "two")
				require.NoError(steps, err)
				require.Len(steps, row.Artists, 2)
				require.Equal(steps, "Guest", row.Artists[1].Name)
				require.Equal(steps, "Artist, Guest", row.Artist)
			}
			steps.Step("an unchanged catalog skips reindexing")
			stamp := catalog.current.stamp
			changed, next, err := catalog.CatalogChanged(ctx, stamp)
			require.NoError(steps, err)
			require.False(steps, changed)
			require.Equal(steps, stamp, next)

			steps.Step("a failed page preserves the last sync until the next complete one")
			last, kept, gone, added := "/v1/me/albums?limit=50", "one", "two", "three"
			if kind == Apple {
				last, kept, gone, added = "/v1/me/library/songs?offset=1", "i.1", "i.2", "i.3"
			}
			index := func() []string {
				rows, err := store.TrackPage(ctx, lib.ID, source.TrackQuery{Limit: 20})
				require.NoError(steps, err)
				var ids []string
				for _, row := range rows.Tracks {
					ids = append(ids, row.ID)
				}
				return ids
			}
			serve := func(status int) transport {
				return func(r *http.Request) (*http.Response, error) {
					if r.URL.RequestURI() == last {
						return response(status, strings.ReplaceAll(fixture[last], gone, added)), nil
					}
					return catalogTransport(kind)(r)
				}
			}
			catalog.api.http.Transport = serve(429)
			_, err = m.Sync(ctx, lib.ID, nil)
			require.Error(steps, err)
			require.ElementsMatch(steps, []string{kept, gone}, index())
			catalog.api.http.Transport = serve(200)
			_, err = m.Sync(ctx, lib.ID, nil)
			require.NoError(steps, err)
			require.ElementsMatch(steps, []string{kept, added}, index())

			steps.Step("disabled sources retain their playback profile until removed")
			profile := lib.PlaybackProfile(env.StateDir)
			require.Equal(steps, filepath.Join(env.StateDir, "playback", lib.ID, "first"), profile)
			require.NoError(steps, m.SetEnabled(ctx, lib.ID, false))
			libs, err := m.List(ctx)
			require.NoError(steps, err)
			require.Len(steps, libs, 1)
			require.Contains(steps, libs[0].Capabilities, source.CapPlayback)
			require.NoError(steps, os.MkdirAll(profile, 0700))
			require.NoError(steps, m.Remove(ctx, lib.ID))
			require.NoDirExists(steps, filepath.Dir(profile))
			require.Empty(steps, secrets.value)
		})
	}
}

const first = `{"id":"one","name":"First","type":"track","artists":[{"id":"artist","name":"Artist"}],"album":{"id":"a","name":"Album"},"duration_ms":90000}`
const appleFirst = `{"id":"i.1","type":"library-songs","attributes":{"name":"First","artistName":"Artist","albumName":"Album","durationInMillis":90000,"playParams":{"catalogId":"345"}},"relationships":{"artists":{"data":[{"id":"r.1"}]},"albums":{"data":[{"id":"l.1","attributes":{"artistName":"Various"}}]}}}`

var fixture = map[string]string{
	"/v1/me/tracks?limit=1":                                         `{"items":[]}`,
	"/v1/me/tracks?limit=50":                                        `{"items":[{"track":` + first + `}]}`,
	"/v1/me/albums?limit=50":                                        `{"items":[{"album":{"id":"a","name":"Album","tracks":{"items":[` + first + `,{"id":"two","type":"track","name":"Second","artists":[{"name":"Artist","id":"artist"},{"name":"Guest","id":"guest"}]}]}}}]}`,
	"/v1/me/playlists?limit=50":                                     `{"items":[{"id":"p","name":"List"}]}`,
	"/v1/playlists/p/items?limit=50":                                `{"items":[{"item":` + first + `},{"track":` + first + `}]}`,
	"/v1/me/library/songs?limit=1":                                  `{"data":[]}`,
	"/v1/me/library/songs?limit=100&include=albums,artists,catalog": `{"data":[` + appleFirst + `],"next":"/v1/me/library/songs?offset=1"}`,
	"/v1/me/library/songs?offset=1":                                 `{"data":[{"id":"i.2","type":"library-songs","attributes":{"name":"Second","artistName":"Artist","albumName":"Album"}}]}`,
	"/v1/me/library/songs/i.1?include=catalog":                      `{"data":[` + appleFirst + `]}`,
	"/v1/me/library/playlists?limit=100":                            `{"data":[{"id":"p","attributes":{"name":"List"}}]}`,
	"/v1/me/library/playlists/p/tracks?limit=100":                   `{"data":[` + appleFirst + `,` + appleFirst + `]}`,
}

func TestPagingBoundary(t *testing.T) {
	c := newClient(source.Library{Kind: Spotify}, nil)
	c.auth = account{Access: "fixture", Expires: time.Now().Add(time.Hour)}
	c.http.Transport = transport(func(r *http.Request) (*http.Response, error) {
		require.Equal(t, "api.spotify.com", r.URL.Host)
		return response(200, `{"items":[],"next":"https://other.invalid/v1/tracks"}`), nil
	})
	require.Error(t, c.pages(t.Context(), "/v1/tracks", nil))
}

func TestPlaybackProfile(t *testing.T) {
	state := t.TempDir()
	for _, name := range []string{"", ".", "..", "/absolute", "nested/path", "other/../profile"} {
		t.Run(name, func(t *testing.T) {
			require.Empty(t, source.PlaybackDir(state, name))
			lib := source.Library{ID: "account", Config: map[string]any{source.ConfigPlaybackProfile: name}}
			require.Empty(t, lib.PlaybackProfile(state))
		})
	}
}

func TestCatalogCredentials(t *testing.T) {
	for _, status := range []int{401, 403} {
		t.Run(http.StatusText(status), func(t *testing.T) {
			c := newClient(source.Library{Kind: Apple}, nil)
			c.auth = account{Developer: "developer", User: "user"}
			c.http.Transport = transport(func(r *http.Request) (*http.Response, error) {
				return response(status, "private service response"), nil
			})
			err := c.get(t.Context(), "/v1/me/storefront", &page{})
			require.ErrorIs(t, err, source.ErrSignInNeeded)
			require.NotContains(t, err.Error(), "private service response")
		})
	}
}

func TestArtworkURL(t *testing.T) {
	var s Source
	for _, id := range []string{"http://i.scdn.co/image", "https://i.scdn.co.other.invalid/image", "https://user@i.scdn.co/image", "https://other.invalid/image"} {
		t.Run(id, func(t *testing.T) {
			_, err := s.imageURL(id, 10)
			require.ErrorIs(t, err, source.ErrNotFound)
		})
	}
	u, err := s.imageURL("https://is1-ssl.mzstatic.com/example/{w}x{h}.{f}", 4096)
	require.NoError(t, err)
	require.Equal(t, "https://is1-ssl.mzstatic.com/example/2000x2000.jpg", u)
}

func TestCancelStorefrontLookup(t *testing.T) {
	c := newClient(source.Library{Kind: Apple}, nil)
	c.auth = account{Developer: "developer", User: "user"}
	started, release := make(chan struct{}), make(chan struct{})
	c.http.Transport = transport(func(r *http.Request) (*http.Response, error) {
		close(started)
		<-release
		return response(200, `{"data":[{"id":"gb"}]}`), nil
	})
	done := make(chan error, 1)
	go func() { _, err := c.storefront(t.Context()); done <- err }()
	select {
	case <-started:
	case <-time.After(testenv.Wait):
		close(release)
		t.Fatal("storefront request did not start")
	}
	ctx, cancel := context.WithCancel(t.Context())
	waiting := make(chan error, 1)
	go func() { _, err := c.storefront(ctx); waiting <- err }()
	cancel()
	select {
	case err := <-waiting:
		require.ErrorIs(t, err, context.Canceled)
	case <-time.After(testenv.Wait):
		t.Error("canceled search waited for a separate storefront request")
	}
	close(release)
	require.NoError(t, <-done)
}

func TestRefreshOutlivesSearch(t *testing.T) {
	saved := &memory{value: `{"ClientID":"app","Refresh":"old"}`}
	c := newClient(source.Library{Kind: Spotify}, saved)
	started, release := make(chan struct{}), make(chan struct{})
	c.http.Transport = transport(func(r *http.Request) (*http.Response, error) {
		select {
		case <-started:
			// A rotating refresh token can only be used once.
			return response(400, ""), nil
		default:
			close(started)
		}
		select {
		case <-release:
			return response(200, `{"access_token":"new","refresh_token":"rotated","expires_in":3600}`), nil
		case <-r.Context().Done():
			return nil, r.Context().Err()
		}
	})
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	done := make(chan error, 1)
	go func() { _, err := c.credentials(ctx); done <- err }()
	select {
	case <-started:
	case <-time.After(testenv.Wait):
		t.Fatal("refresh did not start")
	}
	cancel()
	select {
	case err := <-done:
		require.ErrorIs(t, err, context.Canceled)
	case <-time.After(testenv.Wait):
		t.Fatal("search waited for the token refresh")
	}
	close(release)
	account, err := c.credentials(t.Context())
	require.NoError(t, err)
	require.Equal(t, "rotated", account.Refresh)
	require.Contains(t, saved.value, "rotated")
}

func TestCloseStopsRefresh(t *testing.T) {
	saved := &memory{value: `{"ClientID":"app","Refresh":"old"}`}
	s := &Source{api: newClient(source.Library{Kind: Spotify}, saved)}
	started := make(chan struct{})
	s.api.http.Transport = transport(func(r *http.Request) (*http.Response, error) {
		close(started)
		select {
		case <-r.Context().Done():
			return response(200, `{"access_token":"new","expires_in":3600}`), nil
		case <-time.After(testenv.Wait):
			return nil, context.DeadlineExceeded
		}
	})
	done := make(chan error, 1)
	go func() { _, err := s.api.credentials(t.Context()); done <- err }()
	select {
	case <-started:
	case <-time.After(testenv.Wait):
		t.Fatal("refresh did not start")
	}
	require.NoError(t, s.Close())
	require.NoError(t, saved.Delete("test"))
	select {
	case err := <-done:
		require.Error(t, err)
	case <-time.After(testenv.Wait):
		t.Fatal("closing did not stop the refresh")
	}
	_, err := s.api.credentials(t.Context())
	require.ErrorIs(t, err, errSignIn)
	require.Empty(t, saved.value)
}
