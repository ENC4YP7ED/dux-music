package subscription

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"net/url"
	"os/exec"
	"strings"
	"time"

	"github.com/Conava/dux-music/core/internal/source"
)

const callback = "http://127.0.0.1:43828/callback"

// Connect returns a keyring entry, never an IPC reply.
func Connect(ctx context.Context, kind, dir, clientID, password string) (string, error) {
	var a account
	var err error
	switch kind {
	case Spotify:
		if !validID.MatchString(clientID) {
			return "", errors.New("enter a Spotify client ID")
		}
		if _, err = exec.LookPath("soloist"); err != nil {
			return "", errors.New("install Spotify Soloist on PATH first")
		}
		a, err = authorizeSpotify(ctx, clientID)
	case Apple:
		if len(password) > 16384 || strings.Count(password, ".") != 2 {
			return "", errors.New("enter an Apple Music developer token")
		}
		a.Developer = password
		a.User, err = musicKit(ctx, dir, a, "", source.Transport{}, nil, nil)
	default:
		return "", source.ErrUnsupported
	}
	if err != nil {
		return "", err
	}
	lib := source.Library{Kind: kind}
	c := newClient(lib, nil)
	defer c.stop()
	c.auth = a
	check := Source{lib: lib, api: c}
	if _, err = check.Ping(ctx); err != nil {
		return "", err
	}
	if kind == Spotify {
		if err = setupSoloist(ctx, dir, password); err != nil {
			return "", err
		}
	}
	data, err := json.Marshal(c.auth)
	return string(data), err
}

func authorizeSpotify(ctx context.Context, clientID string) (account, error) {
	listener, err := net.Listen("tcp4", "127.0.0.1:43828")
	if err != nil {
		return account{}, errors.New("the Spotify sign-in port is busy")
	}
	defer listener.Close()
	state := rand.Text()
	verifier := rand.Text() + rand.Text()
	hash := sha256.Sum256([]byte(verifier))
	query := url.Values{
		"client_id": {clientID}, "response_type": {"code"}, "redirect_uri": {callback}, "state": {state},
		"code_challenge_method": {"S256"}, "code_challenge": {base64.RawURLEncoding.EncodeToString(hash[:])},
		"scope": {"user-library-read playlist-read-private playlist-read-collaborative"},
	}
	code := make(chan string, 1)
	server := &http.Server{ReadHeaderTimeout: 5 * time.Second, WriteTimeout: 5 * time.Second, MaxHeaderBytes: 8192,
		Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Method != "GET" || r.Host != "127.0.0.1:43828" || r.URL.Path != "/callback" || r.URL.Query().Get("state") != state {
				http.Error(w, "Invalid callback", http.StatusBadRequest)
				return
			}
			w.Header().Set("Cache-Control", "no-store")
			w.Header().Set("Referrer-Policy", "no-referrer")
			_, _ = w.Write([]byte("Return to Dux Music. This tab can be closed."))
			_ = http.NewResponseController(w).Flush()
			select {
			case code <- r.URL.Query().Get("code"):
			default:
			}
		})}
	defer server.Close()
	go func() { _ = server.Serve(listener) }()
	cmd := exec.CommandContext(ctx, "xdg-open", "https://accounts.spotify.com/authorize?"+query.Encode())
	if err := cmd.Start(); err != nil {
		return account{}, errors.New("could not open Spotify sign-in")
	}
	failed := make(chan struct{})
	go func() {
		if cmd.Wait() != nil {
			close(failed)
		}
	}()
	select {
	case <-ctx.Done():
		return account{}, ctx.Err()
	case <-failed:
		return account{}, errors.New("could not open Spotify sign-in")
	case value := <-code:
		if value == "" {
			return account{}, errSignIn
		}
		c := newClient(source.Library{Kind: Spotify}, nil)
		defer c.stop()
		return exchange(ctx, c.http, account{ClientID: clientID}, url.Values{
			"grant_type": {"authorization_code"}, "redirect_uri": {callback},
			"code": {value}, "code_verifier": {verifier},
		})
	}
}
