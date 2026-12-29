#!/usr/bin/env bash
# Run after make dev. Exercise Chromium MPRIS on a private display and bus.
set -euo pipefail
cd "$(dirname "$0")/.."
if [[ ${1:-} != --private ]]; then
    root=$(mktemp -d /tmp/dmusic-web.XXXXXX)
    trap 'rm -rf -- "$root"' EXIT
    sed '/<standard_session_servicedirs/d' /usr/share/dbus-1/session.conf >"$root/bus.conf"
    env -i HOME="$root" PATH="$PATH" USER="$USER" LANG=C.UTF-8 \
        xvfb-run -a dbus-run-session --config-file="$root/bus.conf" -- bash scripts/test-web-players.sh --private
    exit
fi
[[ $HOME == /tmp/dmusic-web.?????? && -e $HOME/bus.conf ]] || exit 1
export XDG_RUNTIME_DIR="$HOME/rt" DMUSIC_MPV_ARGS=--ao=null
mkdir -m 700 "$XDG_RUNTIME_DIR" "$HOME/bin"
browser=$(command -v google-chrome || command -v chromium)
export browser
# Record the launch before substituting a local media session for the site.
cat >"$HOME/bin/google-chrome-stable" <<'SH'
#!/usr/bin/env bash
echo "$5" >>"$HOME/requests"
echo $$ >>"$HOME/pids"
exec "$browser" --alsa-output-device=null --ozone-platform=x11 --disable-background-networking --disable-gpu --disable-backgrounding-occluded-windows \
    --autoplay-policy=no-user-gesture-required "$1" "$2" "$3" "$4" "--app=file://$HOME/index.html" >"$HOME/browser-$$.log" 2>&1
SH
chmod +x "$HOME/bin/google-chrome-stable"
export PATH="$HOME/bin:$PATH"
ffmpeg -loglevel error -f lavfi -i sine -t 8 "$HOME/test.wav"
cat >"$HOME/index.html" <<'HTML'
<audio autoplay loop src="test.wav"></audio>
<script>
const session = navigator.mediaSession;
const nameTrack = title => session.metadata = new MediaMetadata({title, artist: "Fixture"});
nameTrack("Start");
session.setActionHandler("nexttrack", () => nameTrack("Forward"));
session.setActionHandler("previoustrack", () => nameTrack("Back"));
</script>
HTML
dux=$PWD/core/bin/dmusic-dev
touch "$HOME/pids"
"$dux" daemon >"$HOME/daemon.log" 2>&1 &
daemon=$!
cleanup() {
    kill "$daemon" 2>/dev/null || true
    while read -r pid; do kill "$pid" 2>/dev/null || true; done <"$HOME/pids"
    wait "$daemon" || true
    for _ in {1..100}; do
        compgen -G "$HOME/.local/share/dmusic/web-players/*/SingletonLock" >/dev/null || break
        sleep 0.1
    done
}
trap cleanup EXIT
ipc() { "$dux" ipc "webPlayer.$1" "service=$2" "$3"; }
await_state() {
    for _ in {1..100}; do
        "$dux" ipc webPlayer.status >"$HOME/status"
        if python3 -I - "$HOME/status" "$@" <<'PY'
import json, sys
_, path, key, spotify, apple = sys.argv
sessions = json.load(open(path))
values = [str(sessions.get(name, {}).get(key)) for name in ("spotify", "apple")]
sys.exit(values != [spotify, apple])
PY
        then return; fi
        sleep 0.1
    done
    cat "$HOME/status" "$HOME"/browser-*.log
    ls -l "$HOME"/.local/share/dmusic/web-players/*/SingletonLock
    busctl --address="$DBUS_SESSION_BUS_ADDRESS" list | grep mpris
    exit 1
}
for _ in {1..100}; do
    [[ -S "$XDG_RUNTIME_DIR/dmusic-$daemon.sock" ]] && break
    sleep 0.1
done
[[ -S "$XDG_RUNTIME_DIR/dmusic-$daemon.sock" ]] || { cat "$HOME/daemon.log"; exit 1; }
"$dux" ipc services.confirm
"$dux" ipc settings.set onlineSearch=false >/dev/null
if ipc open spotify query=test; then exit 1; fi
[[ ! -s "$HOME/pids" ]]
"$dux" ipc settings.set onlineSearch=true >/dev/null
if ipc open spotify query=https://music.apple.com/; then exit 1; fi
ipc open spotify query=AC/DC
await_state playing True None
ipc open apple 'query=Billie & Ella'
grep -Fx -- '--app=https://open.spotify.com/search/AC%2FDC' "$HOME/requests"
grep -Fx -- '--app=https://music.apple.com/search?term=Billie+%26+Ella' "$HOME/requests"
await_state title Start Start
await_state playing True True
ipc control spotify action=playPause
await_state playing False True
ipc control apple action=next
await_state title Start Forward
ipc control apple action=previous
await_state title Start Back
ipc control spotify action=playPause
await_state playing True True
echo 'Both web players passed'
