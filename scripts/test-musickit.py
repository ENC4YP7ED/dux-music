"""Run under xvfb-run with python3-pyqt6.qtwebengine. No Apple network calls."""
import json
import pathlib
import select
import subprocess
import tempfile
import time

root = pathlib.Path(__file__).resolve().parents[1]
script = (root / "core/internal/source/subscription/musickit.py").read_text()
vendor = '<script src="https://js-cdn.music.apple.com/musickit/v3/musickit.js"></script>'
assert vendor in script
script = script.replace(vendor, """<script>
const events = {};
window.MusicKit = {
    PlaybackStates: {playing: 1, paused: 2, ended: 3, completed: 4},
    Events: {playbackStateDidChange: 'state', mediaPlaybackError: 'error'},
    configure: async options => ({
        isAuthorized: localStorage.getItem('signed-in') === 'true', musicUserToken: 'fixture', playbackState: 1,
        authorize: async () => {
            const popup = window.open("about:blank", "authorization");
            if (!popup || popup.closed) throw Error();
            localStorage.setItem('signed-in', 'true');
            popup.close();
            return 'fixture';
        },
        addEventListener: (key, fn) => events[key] = fn,
        setQueue: async options => { if (options.song !== '123') throw Error(); },
        play() { this.playbackState = 1; },
        pause() { this.playbackState = 2; },
        seekToTime(value) {
            if (value === 12 && this.volume !== 0.23) throw Error();
            this.currentPlaybackTime = value;
            if (value === 60) events.state({state: 3});
        }
    })
};
</script>""")


def check(profile, song, user="fixture"):
    with subprocess.Popen(["/usr/bin/python3", "-I", "-u", "-c", script],
                          stdin=subprocess.PIPE, stdout=subprocess.PIPE, text=True) as proc:
        def send(obj):
            print(json.dumps(obj), file=proc.stdin, flush=True)

        def until(predicate):
            end = time.monotonic() + 15
            while time.monotonic() < end and select.select([proc.stdout], [], [], 15)[0]:
                line = proc.stdout.readline()
                assert line, "Qt helper exited early"
                if predicate(json.loads(line)):
                    return
            raise AssertionError("no matching MusicKit event")

        try:
            send(dict(developer="test", user=user, profile=profile, id=song,
                      initial=dict(Volume=37, Position=5)))
            if user != "fixture":
                until(lambda value: value.get("expired"))
            elif song:
                until(lambda value: value.get("position") == 5)
                send(dict(Paused=True))
                send(dict(Volume=23))
                send(dict(Position=12))
                until(lambda value: value.get("paused") and value.get("position") == 12)
                send(dict(Paused=False, Position=60))
                until(lambda value: value.get("ended"))
            else:
                until(lambda value: value.get("token") == "fixture")
            assert proc.wait(timeout=5) == 0
        finally:
            if proc.poll() is None:
                proc.kill()


with tempfile.TemporaryDirectory() as profile:
    check(profile, "")
    check(profile, "123", user="old-token")
    check(profile, "123")
print("MusicKit helper passed")
