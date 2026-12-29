package main

import (
	"testing"

	"github.com/godbus/dbus/v5"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestPlayerURL(t *testing.T) {
	for _, tc := range []struct{ service, query, want string }{
		{"spotify", " ", "https://open.spotify.com/"},
		{"apple", "", "https://music.apple.com/"},
		{"apple", " A&B + É ", "https://music.apple.com/search?term=A%26B+%2B+%C3%89"},
		{"spotify", "AC/DC #1", "https://open.spotify.com/search/AC%2FDC%20%231"},
		{"apple", "https://music.apple.com/de/album/test/123?i=34", "https://music.apple.com/de/album/test/123?i=34"},
		{"spotify", "https://open.spotify.com/track/1", "https://open.spotify.com/track/1"},
		{"apple", "https://open.spotify.com/track/1", ""},
		{"spotify", "https://open.spotify.com.evil.example/", ""},
		{"apple", "https://other@music.apple.com/", ""},
		{"spotify", "http://open.spotify.com/", ""},
		{"spotify", "//example.org", ""},
		{"apple", "artist\x00track", ""},
		{"../apple", "test", ""},
	} {
		t.Run(tc.service+" "+tc.query, func(t *testing.T) {
			got, err := playerURL(tc.service, tc.query)
			if tc.want == "" {
				require.Error(t, err)
			} else {
				require.NoError(t, err)
			}
			assert.Equal(t, tc.want, got)
		})
	}
}

func TestProfilePID(t *testing.T) {
	for _, lock := range []string{"my-pc-42", "pc-42", "my-pc-0", "my-pc-4294967296", "my-pc-x"} {
		t.Run(lock, func(t *testing.T) {
			pid, err := profilePID(lock, "my-pc")
			if lock == "my-pc-42" {
				require.NoError(t, err)
				assert.Equal(t, uint32(42), pid)
			} else {
				require.Error(t, err)
			}
		})
	}
}

func TestWebPlayerMetadata(t *testing.T) {
	info := mediaInfo(map[string]dbus.Variant{
		"Metadata":       dbus.MakeVariant(map[string]dbus.Variant{"xesam:artist": dbus.MakeVariant([]string{"One", "Two"}), "xesam:title": dbus.MakeVariant("Song\nTitle")}),
		"CanPlay":        dbus.MakeVariant(true),
		"PlaybackStatus": dbus.MakeVariant("Playing"), "CanGoNext": dbus.MakeVariant(true),
	})
	assert.Equal(t, "One, Two", info["artist"])
	assert.Equal(t, "Song Title", info["title"])
	assert.Equal(t, true, info["next"])
	assert.Equal(t, false, info["previous"])
	assert.Equal(t, true, info["playing"])
	assert.Equal(t, false, info["toggle"])
	assert.Equal(t, "", mediaInfo(nil)["title"])
}
