package subscription

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"time"

	"github.com/Conava/dux-music/core/internal/source"
	"golang.org/x/sync/singleflight"
)

const spotifyAPI = "https://api.spotify.com"
const appleAPI = "https://api.music.apple.com"
const tokenURL = "https://accounts.spotify.com/api/token"

type account struct {
	ClientID  string
	Access    string
	Refresh   string
	Expires   time.Time
	Developer string
	User      string
}

type client struct {
	requests       singleflight.Group
	lifetime       context.Context
	stop           context.CancelFunc
	key            string
	store          string
	id, kind, base string
	http           *http.Client
	secrets        source.Secrets
	auth           account
}

func newClient(lib source.Library, secrets source.Secrets) *client {
	base := spotifyAPI
	if lib.Kind == Apple {
		base = appleAPI
	}
	lifetime, stop := context.WithCancel(context.Background())
	return &client{
		lifetime: lifetime, stop: stop, key: lib.PlaybackKey(),
		id: lib.ID, kind: lib.Kind, base: base, secrets: secrets,
		http: &http.Client{
			Timeout: source.CallTimeout,
			// A redirected request must never carry account headers off the API host.
			CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
		},
	}
}

var errSignIn = source.ErrSignInNeeded
var validID = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9._-]{0,127}$`)

func requestOnce[T any](ctx context.Context, group *singleflight.Group, key string, fetch func(context.Context) (T, error)) (T, error) {
	var zero T
	if err := ctx.Err(); err != nil {
		return zero, err
	}
	ch := group.DoChan(key, func() (any, error) { return fetch(ctx) })
	select {
	case <-ctx.Done():
		return zero, ctx.Err()
	case result := <-ch:
		if result.Err != nil {
			return zero, result.Err
		}
		return result.Val.(T), nil
	}
}

func (c *client) credentials(ctx context.Context) (account, error) {
	// A canceled search can leave the refresh token spent. Let the account
	// finish saving its replacement while callers come and go.
	return requestOnce(ctx, &c.requests, "credentials", func(context.Context) (account, error) {
		if c.lifetime.Err() != nil {
			return account{}, errSignIn
		}
		return c.loadCredentials(c.lifetime)
	})
}

func (c *client) loadCredentials(ctx context.Context) (account, error) {
	if c.auth == (account{}) {
		if c.secrets == nil {
			return account{}, errSignIn
		}
		raw, err := c.secrets.Get(c.id, c.key)
		var a account
		if err != nil || json.Unmarshal([]byte(raw), &a) != nil {
			return account{}, errSignIn
		}
		c.auth = a
	}
	a := c.auth
	if c.kind == Apple {
		if a.Developer == "" || a.User == "" {
			return account{}, errSignIn
		}
		return a, nil
	}
	if a.Access != "" && time.Until(a.Expires) > time.Minute {
		return a, nil
	}
	if a.Refresh == "" || a.ClientID == "" {
		return account{}, errSignIn
	}
	next, err := exchange(ctx, c.http, a, url.Values{"grant_type": {"refresh_token"}, "refresh_token": {a.Refresh}})
	if err != nil {
		return account{}, err
	}
	raw, err := json.Marshal(next)
	if err != nil {
		return account{}, err
	}
	if ctx.Err() != nil {
		return account{}, ctx.Err()
	}
	if c.secrets != nil {
		if err = c.secrets.Set(c.id, c.key, string(raw)); err != nil {
			return account{}, err
		}
	}
	c.auth = next
	return next, nil
}

func exchange(ctx context.Context, h *http.Client, a account, v url.Values) (account, error) {
	v.Set("client_id", a.ClientID)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, tokenURL, strings.NewReader(v.Encode()))
	if err != nil {
		return account{}, err
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	res, err := h.Do(req)
	if err != nil {
		return account{}, source.ErrNoConnection
	}
	defer res.Body.Close()
	if res.StatusCode != 200 {
		return account{}, errSignIn
	}
	data, err := source.ReadCapped(res.Body, 64<<10)
	if err != nil {
		return account{}, err
	}
	var t struct {
		Access  string `json:"access_token"`
		Refresh string `json:"refresh_token"`
		Seconds int    `json:"expires_in"`
	}
	if json.Unmarshal(data, &t) != nil || t.Access == "" || t.Seconds < 1 || t.Seconds > 86400 {
		return account{}, errSignIn
	}
	a.Access = t.Access
	if t.Refresh != "" {
		a.Refresh = t.Refresh
	}
	if a.Refresh == "" {
		return account{}, errSignIn
	}
	a.Expires = time.Now().Add(time.Duration(t.Seconds) * time.Second)
	return a, nil
}

func (c *client) get(ctx context.Context, path string, out any) error {
	if strings.HasPrefix(path, "/v1/") {
		path = c.base + path
	}
	if !strings.HasPrefix(path, c.base+"/v1/") {
		return errors.New("invalid music service page")
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, path, nil)
	if err != nil {
		return errors.New("invalid music service request")
	}
	a, err := c.credentials(ctx)
	if err != nil {
		return err
	}
	if c.kind == Spotify {
		req.Header.Set("Authorization", "Bearer "+a.Access)
	} else {
		// A developer token can be scoped to the origin that hosts musickit.py's page.
		req.Header.Set("Origin", "http://127.0.0.1:43829")
		req.Header.Set("Authorization", "Bearer "+a.Developer)
		req.Header.Set("Music-User-Token", a.User)
	}
	res, err := c.http.Do(req)
	if err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		return source.ErrNoConnection
	}
	defer res.Body.Close()
	switch res.StatusCode {
	case 200:
	case 401, 403:
		return errSignIn
	case 404:
		return source.ErrNotFound
	case 429:
		return source.ErrBusy
	default:
		return fmt.Errorf("music service returned HTTP %d", res.StatusCode)
	}
	data, err := source.ReadCapped(res.Body, source.MaxBody)
	if err != nil {
		return err
	}
	if json.Unmarshal(data, out) != nil {
		return errors.New("invalid music service reply")
	}
	return nil
}

type page struct {
	Items []json.RawMessage `json:"items"`
	Data  []json.RawMessage `json:"data"`
	Next  string            `json:"next"`
}

func (c *client) pages(ctx context.Context, path string, visit func(json.RawMessage) error) error {
	seen := map[string]bool{}
	for path != "" {
		if seen[path] || len(seen) >= 4000 {
			return errors.New("invalid music library pagination")
		}
		seen[path] = true
		var p page
		if err := c.get(ctx, path, &p); err != nil {
			return err
		}
		rows := p.Items
		if c.kind == Apple {
			rows = p.Data
		}
		if rows == nil {
			return errors.New("missing music library page")
		}
		for _, row := range rows {
			if err := visit(row); err != nil {
				return err
			}
		}
		path = p.Next
	}
	return nil
}

func (s *Source) Ping(ctx context.Context) (source.ServerInfo, error) {
	path := "/v1/me/tracks?limit=1"
	if s.lib.Kind == Apple {
		path = "/v1/me/library/songs?limit=1"
	}
	var p page
	return source.ServerInfo{Type: s.lib.Kind}, s.api.get(ctx, path, &p)
}

func (s *Source) Cover(ctx context.Context, id string, size int) (string, error) {
	addr, err := s.imageURL(id, size)
	if err != nil {
		return "", err
	}
	return source.CachedCover(s.covers, id, size, func() ([]byte, string, error) {
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, addr, nil)
		if err != nil {
			return nil, "", source.ErrNoCover
		}
		res, err := s.api.http.Do(req)
		if err != nil {
			return nil, "", source.ErrNoConnection
		}
		defer res.Body.Close()
		if res.StatusCode != 200 {
			return nil, "", source.ErrNoCover
		}
		b, err := source.ReadCapped(res.Body, source.MaxCover)
		return b, http.DetectContentType(b), err
	})
}
