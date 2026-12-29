package main

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"
	"unicode"

	"github.com/godbus/dbus/v5"

	"github.com/Conava/dux-music/core/internal/ipc"
	"github.com/Conava/dux-music/core/internal/settings"
)

func init() {
	addFeature(feature{register: func(r *ipc.Registry, d *daemon) {
		service := ipc.Req("service", "spotify or apple")
		r.Group("webPlayer", func(ctx context.Context, w *ipc.ConnWriter, req ipc.Request) {
			if req.Method == "webPlayer.open" && !d.Settings.Get().Allows(settings.Search) {
				w.RespondError(req.ID, "turn on online search first")
				return
			}
			handleWebPlayer(ctx, w, req)
		},
			ipc.MethodSpec{Name: "webPlayer.open", Desc: "Open Spotify or Apple Music in a dedicated browser window", Params: []ipc.ParamSpec{service, ipc.Opt("query", "search text or a link from that service")}},
			ipc.MethodSpec{Name: "webPlayer.status", Desc: "Available web player and active sessions", Read: true},
			ipc.MethodSpec{Name: "webPlayer.control", Desc: "Control a dedicated browser player", Params: []ipc.ParamSpec{service, ipc.Req("action", "playPause, previous or next")}})
	}})
}

func handleWebPlayer(ctx context.Context, w *ipc.ConnWriter, req ipc.Request) {
	dir, err := appPaths.DataDir()
	if err != nil {
		w.RespondError(req.ID, err.Error())
		return
	}
	dir = filepath.Join(dir, "web-players")
	ctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	if req.Method == "webPlayer.status" {
		result := map[string]any{"available": playerBrowser() != ""}
		for _, name := range []string{"spotify", "apple"} {
			if info, err := browserMedia(ctx, filepath.Join(dir, name), ""); err == nil {
				result[name] = info
			}
		}
		w.Respond(req.ID, result)
		return
	}
	name := ipc.Str(req.Params, "service")
	if name != "spotify" && name != "apple" {
		w.RespondError(req.ID, "choose spotify or apple")
		return
	}
	profile := filepath.Join(dir, name)
	if req.Method == "webPlayer.control" {
		action := ipc.Str(req.Params, "action")
		if action == "" {
			w.RespondError(req.ID, "choose a playback action")
			return
		}
		_, err = browserMedia(ctx, profile, action)
	} else {
		var target string
		target, err = playerURL(name, ipc.Str(req.Params, "query"))
		if err == nil {
			err = launchPlayer(ctx, profile, target)
		}
	}
	ipc.ReplyOK(w, req.ID, err)
}

func playerBrowser() string {
	for _, name := range []string{"google-chrome-stable", "google-chrome", "brave-browser", "chromium", "chromium-browser", "microsoft-edge-stable", "vivaldi-stable"} {
		if path, err := exec.LookPath(name); err == nil {
			return path
		}
	}
	return ""
}

func launchPlayer(ctx context.Context, profile, target string) error {
	browser := playerBrowser()
	if browser == "" {
		return errors.New("install Chrome or a Chromium browser with protected playback")
	}
	if err := os.MkdirAll(profile, 0700); err != nil {
		return err
	}
	cmd := exec.Command(browser, "--user-data-dir="+profile, "--no-first-run", "--no-default-browser-check",
		"--disk-cache-size=134217728", "--app="+target)
	cmd.Dir = "/"
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	if err := cmd.Start(); err != nil {
		return err
	}
	ended := make(chan error, 1)
	go func() { ended <- cmd.Wait() }()
	select {
	case err := <-ended:
		if err != nil {
			return errors.New("couldn't start the browser")
		}
	case <-time.After(500 * time.Millisecond):
	case <-ctx.Done():
		return ctx.Err()
	}
	return nil
}

// Chromium publishes no site URL over MPRIS. Match only the dedicated
// profile's process and address its unique bus owner, even across restarts.
func browserMedia(ctx context.Context, profile, action string) (map[string]any, error) {
	const player = "org.mpris.MediaPlayer2.Player"
	method := map[string]string{"playPause": "PlayPause", "previous": "Previous", "next": "Next"}[action]
	if action != "" && method == "" {
		return nil, errors.New("unknown playback action")
	}
	lock, err := os.Readlink(filepath.Join(profile, "SingletonLock"))
	if err != nil {
		return nil, errors.New("open the web player first")
	}
	host, err := os.Hostname()
	if err != nil {
		return nil, err
	}
	pid, err := profilePID(lock, host)
	if err != nil {
		return nil, err
	}
	conn, err := dbus.ConnectSessionBus(dbus.WithContext(ctx))
	if err != nil {
		return nil, err
	}
	defer conn.Close()
	bus := conn.BusObject()
	var owner string
	name := fmt.Sprintf("org.mpris.MediaPlayer2.chromium.instance%d", pid)
	if err := bus.CallWithContext(ctx, "org.freedesktop.DBus.GetNameOwner", 0, name).Store(&owner); err != nil {
		return nil, errors.New("start playback in the web player first")
	}
	var actual uint32
	if err := bus.CallWithContext(ctx, "org.freedesktop.DBus.GetConnectionUnixProcessID", 0, owner).Store(&actual); err != nil || actual != pid {
		return nil, errors.New("couldn't identify the web player")
	}
	obj := conn.Object(owner, "/org/mpris/MediaPlayer2")
	if method != "" {
		return nil, obj.CallWithContext(ctx, player+"."+method, 0).Err
	}
	var props map[string]dbus.Variant
	if err := obj.CallWithContext(ctx, "org.freedesktop.DBus.Properties.GetAll", 0, player).Store(&props); err != nil {
		return nil, err
	}
	return mediaInfo(props), nil
}

func profilePID(lock, host string) (uint32, error) {
	raw, ok := strings.CutPrefix(lock, host+"-")
	n, err := strconv.ParseUint(raw, 10, 32)
	if !ok || err != nil || n == 0 {
		return 0, errors.New("invalid web player profile lock")
	}
	return uint32(n), nil
}

func mediaInfo(props map[string]dbus.Variant) map[string]any {
	meta, _ := props["Metadata"].Value().(map[string]dbus.Variant)
	title, _ := meta["xesam:title"].Value().(string)
	artists, _ := meta["xesam:artist"].Value().([]string)
	playing := props["PlaybackStatus"].Value() == "Playing"
	toggle := props["CanPlay"].Value() == true
	if playing {
		toggle = props["CanPause"].Value() == true
	}
	return map[string]any{
		"title":    playerLabel(title),
		"artist":   playerLabel(strings.Join(artists[:min(len(artists), 16)], ", ")),
		"playing":  playing,
		"previous": props["CanGoPrevious"].Value() == true,
		"next":     props["CanGoNext"].Value() == true,
		"toggle":   toggle,
	}
}

func playerLabel(value string) string {
	var text strings.Builder
	for _, r := range value {
		if text.Len() >= 512 {
			break
		}
		if unicode.IsControl(r) {
			r = ' '
		}
		text.WriteRune(r)
	}
	return strings.TrimSpace(text.String())
}

func playerURL(service, query string) (string, error) {
	var host string
	switch service {
	case "spotify":
		host = "open.spotify.com"
	case "apple":
		host = "music.apple.com"
	default:
		return "", errors.New("choose spotify or apple")
	}
	base := "https://" + host + "/"
	q := strings.TrimSpace(query)
	if q == "" {
		return base, nil
	}
	if strings.IndexFunc(q, unicode.IsControl) >= 0 {
		return "", errors.New("invalid search text")
	}
	if len(q) > 2048 {
		return "", errors.New("search text is too long")
	}
	if strings.Contains(q, "://") || strings.HasPrefix(q, "//") {
		u, err := url.Parse(q)
		if err != nil || u.Scheme != "https" || !strings.EqualFold(u.Host, host) || u.User != nil || strings.Contains(u.Path, "\\") {
			return "", errors.New("choose a link from this service")
		}
		return u.String(), nil
	}
	if service == "apple" {
		return base + "search?term=" + url.QueryEscape(q), nil
	}
	if q == "." || q == ".." {
		return "", errors.New("enter a search term")
	}
	return base + "search/" + url.PathEscape(q), nil
}
