package main

import (
	"crypto/sha256"
	"encoding/base64"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/Conava/dux-music/core/internal/source"
	"github.com/Conava/dux-music/core/internal/testenv"
)

func serveSpotify(t *testing.T) {
	web.serve(t, "accounts.spotify.com", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		proof := sha256.Sum256([]byte(r.PostFormValue("code_verifier")))
		if r.URL.Path != "/api/token" || r.PostFormValue("client_id") != "fixture" ||
			r.PostFormValue("code") != base64.RawURLEncoding.EncodeToString(proof[:]) {
			http.Error(w, "bad authorization", http.StatusBadRequest)
			return
		}
		_, _ = io.WriteString(w, `{"access_token":"access","refresh_token":"refresh","expires_in":3600}`)
	}))
	web.serve(t, "api.spotify.com", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer access" {
			http.Error(w, "sign in", http.StatusUnauthorized)
			return
		}
		switch r.URL.Path {
		case "/v1/me/tracks":
			_, _ = io.WriteString(w, `{"items":[{"track":{"id":"a","name":"First","type":"track","duration_ms":90000,"artists":[{"name":"Guest","id":"g"}]}}]}`)
		case "/v1/me/albums":
			_, _ = io.WriteString(w, `{"items":[]}`)
		default:
			http.NotFound(w, r)
		}
	}))
}

func TestJourneySpotifyAccount(t *testing.T) {
	s := testenv.NewSteps(t)
	serveSpotify(t)
	dir := t.TempDir()
	// The fake browser sends back the challenge as the authorization code.
	const browser = `#!/usr/bin/env python3
from http.client import HTTPConnection
from urllib.parse import urlparse, parse_qs, urlencode
import sys
url = urlparse(sys.argv[1])
q = parse_qs(url.query)
assert url.hostname == "accounts.spotify.com"
assert q["code_challenge_method"] == ["S256"]
assert q["redirect_uri"] == ["http://127.0.0.1:43828/callback"]
connection = HTTPConnection("127.0.0.1", 43828, timeout=5)
connection.request("GET", "/callback?" + urlencode({"state": q["state"][0], "code": q["code_challenge"][0]}))
assert connection.getresponse().status == 200
`
	const soloist = `#!/bin/sh
set -eu
if [ "$1" = setup-api-key ]; then
    read -r key
    [ "$key" = personal-key ]
else
    [ "$5" = --pair ]
    touch "$4/paired"
fi
`
	require.NoError(s, os.WriteFile(filepath.Join(dir, "xdg-open"), []byte(browser), 0700))
	require.NoError(s, os.WriteFile(filepath.Join(dir, "soloist"), []byte(soloist), 0700))
	t.Setenv("PATH", dir+":"+os.Getenv("PATH"))
	j := newJourney(t)
	s.Step("authorization and pairing add one source")
	args := params{"kind": "spotify", "clientId": "fixture", "password": "personal-key"}
	lib := request[source.Library](j, "subscription.connect", args)
	state := filepath.Join(j.home, "state", "dmusic")
	profile := lib.PlaybackProfile(state)
	require.FileExists(s, filepath.Join(profile, "paired"))
	require.Error(s, call(false, "subscription.connect", args, nil))
	s.Step("the first scan brings the liked song into the local library")
	j.until("a synced account", func() bool { return j.library(lib.ID).Synced })
	rows := j.tracks(lib.ID)
	require.Len(s, rows, 1)
	require.Equal(s, "First", rows[0].Title)
	s.Step("the keyring survives a restart")
	j.restart()
	j.do("libraries.ping", params{"library": lib.ID})
	args["library"] = lib.ID
	s.Step("canceling a pending renewal leaves the paired account in place")
	prompt := filepath.Join(dir, "pending")
	t.Setenv("BROWSER_PROMPT", prompt)
	open := filepath.Join(dir, "xdg-open")
	require.NoError(s, os.WriteFile(open, []byte(`#!/bin/sh
: > "$BROWSER_PROMPT"
`), 0700))
	done := make(chan error, 1)
	go func() { done <- call(false, "subscription.connect", args, nil) }()
	j.until("browser sign-in", func() bool {
		_, err := os.Stat(prompt)
		return err == nil
	})
	j.do("subscription.cancel", nil)
	select {
	case err := <-done:
		require.Error(s, err)
	case <-time.After(testenv.Wait):
		t.Fatal("sign-in did not stop")
	}
	require.FileExists(s, filepath.Join(profile, "paired"))
	entries, err := os.ReadDir(filepath.Dir(profile))
	require.NoError(s, err)
	require.Len(s, entries, 1)
	j.do("libraries.ping", params{"library": lib.ID})

	s.Step("renewal changes the profile and keeps the library ID")
	require.NoError(s, os.WriteFile(open, []byte(browser), 0700))
	renewed := request[source.Library](j, "subscription.connect", args)
	require.Equal(s, lib.ID, renewed.ID)
	require.NoDirExists(s, profile)
	require.FileExists(s, filepath.Join(renewed.PlaybackProfile(state), "paired"))
	after := j.tracks(lib.ID)
	require.Len(s, after, 1)
	require.Equal(s, rows[0].Ref(), after[0].Ref())
	s.Step("removal forgets the pairing")
	j.do("libraries.remove", params{"library": lib.ID})
	require.NoDirExists(s, source.PlaybackDir(state, lib.ID))
}
