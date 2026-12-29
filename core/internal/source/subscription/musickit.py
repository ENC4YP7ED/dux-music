"""Run the MusicKit SDK in Dux's Qt helper. Only login has a window."""
import json
import os
import secrets
import sys
import threading
from http.server import BaseHTTPRequestHandler, HTTPServer

try:
    from PyQt6 import sip
    from PyQt6.QtCore import QSocketNotifier, QTimer, QUrl
    from PyQt6.QtWidgets import QApplication
    from PyQt6.QtWebEngineCore import QWebEnginePage, QWebEngineProfile, QWebEngineSettings
    from PyQt6.QtWebEngineWidgets import QWebEngineView
except ImportError:
    print(json.dumps({"unavailable": True}), flush=True)
    sys.exit(1)

# Keep the initial line and all later controls on the same unbuffered
# descriptor. A buffered readline can hide another command from Qt.
incoming = bytearray()


def read_input():
    chunk = os.read(sys.stdin.fileno(), 65536)
    if not chunk or len(incoming) + len(chunk) > 131072:
        raise EOFError
    incoming.extend(chunk)


def take_line():
    line, _, rest = incoming.partition(b"\n")
    incoming[:] = rest
    return json.loads(line)


while b"\n" not in incoming:
    read_input()
config = take_line()
path = "/" + secrets.token_urlsafe(24)
origin = "http://127.0.0.1:43829"
document = b"""<!doctype html><meta charset="utf-8"><title>Dux Music</title>
<meta name="referrer" content="no-referrer">
<script src="https://js-cdn.music.apple.com/musickit/v3/musickit.js"></script>"""


class Handler(BaseHTTPRequestHandler):
    def log_message(self, *args):
        pass

    def do_GET(self):
        if self.path != path or "http://" + self.headers.get("Host", "") != origin:
            self.send_error(404)
            return
        self.send_response(200)
        self.send_header("Content-Type", "text/html")
        self.send_header("Cache-Control", "no-store")
        self.send_header("X-Frame-Options", "DENY")
        self.end_headers()
        self.wfile.write(document)


class PlayerPage(QWebEnginePage):
    def javaScriptConsoleMessage(self, *args):
        pass

    def acceptNavigationRequest(self, url, kind, main):
        return not main or url.toString() == origin + path

    def createWindow(self, kind):
        if config["id"]:
            return None
        popup = QWebEngineView(profile)
        self.login = popup
        popup.setWindowTitle("Apple Music")
        popup.resize(560, 720)
        popup.page().windowCloseRequested.connect(popup.close)
        popup.show()
        return popup.page()


bootstrap = """
async function start(opts) {
    const kit = await MusicKit.configure({
        developerToken: opts.developer,
        app: {name: "Dux Music", build: "1"}
    });
    if (!opts.id) {
        const token = await kit.authorize();
        window.eventForDux = token ? {token} : {error: true};
        return;
    }
    if (!kit.isAuthorized || kit.musicUserToken !== opts.user) {
        window.eventForDux = {expired: true};
        return;
    }
    const states = MusicKit.PlaybackStates;
    let started = false;
    kit.addEventListener(MusicKit.Events.playbackStateDidChange, e => {
        if (started && (e.state === states.ended || e.state === states.completed))
            window.eventForDux = {ended: true};
    });
    kit.addEventListener(MusicKit.Events.mediaPlaybackError, () => {
        window.eventForDux = {error: true};
    });
    let sending = Promise.resolve();
    window.control = cmd => sending = sending.then(async () => {
        if (cmd.Volume != null) kit.volume = Math.min(1, Math.max(0, cmd.Volume / 100));
        if (cmd.Position != null) await kit.seekToTime(cmd.Position);
        if (cmd.Paused != null) await (cmd.Paused ? kit.pause() : kit.play());
    });
    await kit.setQueue({song: opts.id});
    kit.volume = Math.min(1, opts.initial.Volume / 100);
    await kit.play();
    if (opts.initial.Position > 0) await kit.seekToTime(opts.initial.Position);
    started = true;
    if (kit.playbackState === states.stopped) throw Error();
    window.progress = () => kit.playbackState === states.stopped ? {error: true} : ({
        position: kit.currentPlaybackTime || 0,
        paused: kit.playbackState === states.paused
    });
}
start(OPTIONS).catch(() => window.eventForDux = {error: true});
"""

app = QApplication(["dmusic-musickit"])
app.setQuitOnLastWindowClosed(False)
server = HTTPServer(("127.0.0.1", 43829), Handler)
threading.Thread(target=server.serve_forever, daemon=True).start()
profile = QWebEngineProfile("DuxMusic", app)
profile.setPersistentStoragePath(config.pop("profile"))
profile.setHttpCacheType(QWebEngineProfile.HttpCacheType.MemoryHttpCache)
profile.setHttpCacheMaximumSize(32 << 20)
page = PlayerPage(profile, app)
page.settings().setAttribute(QWebEngineSettings.WebAttribute.PlaybackRequiresUserGesture, False)
page.settings().setAttribute(QWebEngineSettings.WebAttribute.JavascriptCanOpenWindows, True)
pending = []
timer = QTimer()
timeout = QTimer()
timeout.setSingleShot(True)
timeout.timeout.connect(lambda: app.exit(1))
timeout.start(45000 if config["id"] else 175000)


def receive(value):
    if not isinstance(value, dict):
        return
    if value.get("error"):
        app.exit(1)
        return
    if value.get("ended") or value.get("token") or value.get("expired"):
        print(json.dumps(value), flush=True)
        app.quit()
        return
    if "position" in value:
        timeout.start(15000)
        print(json.dumps(value), flush=True)
        while pending:
            page.runJavaScript("control(" + json.dumps(pending.pop(0)) +
                               ").catch(() => window.eventForDux = {error: true})")


def loaded(ok):
    if not ok or page.url().toString() != origin + path:
        app.exit(1)
        return
    page.runJavaScript(bootstrap.replace("OPTIONS", json.dumps(config)))
    timer.start(400)


def queue_commands():
    while b"\n" in incoming:
        if len(pending) >= 128:
            app.exit(1)
            return
        pending.append(take_line())


def command(*args):
    try:
        read_input()
        queue_commands()
    except (ValueError, EOFError):
        app.exit(1)


queue_commands()


notifier = QSocketNotifier(sys.stdin.fileno(), QSocketNotifier.Type.Read)
notifier.activated.connect(command)
timer.timeout.connect(lambda: page.runJavaScript(
    "window.eventForDux || (window.progress && window.progress())", receive))
page.loadFinished.connect(loaded)
page.load(QUrl(origin + path))
result = app.exec()
server.server_close()
if hasattr(page, "login"):
    sip.delete(page.login)
sip.delete(page)
sip.delete(profile)
sys.exit(result)
