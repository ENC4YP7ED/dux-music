# Spotify and Apple Music

Choose **Add source** and select a service. Each service can have one account. Its songs appear alongside local music in Library and Search. Click a result to play it, add it to the queue or save it in a local playlist. Dux owns the queue and the playback controls, including when its window is closed.

These sources are experimental. They need a Secret Service keyring and a native Linux installation with the playback helpers described below. The helpers are optional and installed separately. A sandboxed package needs to provide them inside its sandbox.

## Spotify

1. Install a current [Spotify Soloist](https://developer.spotify.com/personal/documentation/soloist/reference/downloads-and-updates) and put the `soloist` executable on the daemon's `PATH`. Playback requires Premium.
2. Create a [Spotify Web API app](https://developer.spotify.com/dashboard) with the exact redirect URI `http://127.0.0.1:43828/callback`. Dux uses [authorization code with PKCE](https://developer.spotify.com/personal/documentation/web-api/tutorials/code-pkce-flow). Keep the client secret out of Dux.
3. Enter the app's client ID and a personal [Soloist API key](https://developer.spotify.com/dashboard/soloist) on the Spotify card. Allow library and playlist access when the browser opens.
4. In Spotify, choose **Dux Music** under **Connect to a device** to pair the same account. This saves the playback session. Dux can then play a track through Soloist without keeping the Spotify app open.

Liked tracks and tracks on saved albums sync into the index. A track in both appears once. Spotify controls which playlists and items the Web API can read. Local files in Spotify and podcast episodes are skipped.

## Apple Music

1. Install PyQt6 with Qt WebEngine for `/usr/bin/python3` (on Debian and Ubuntu, `python3-pyqt6.qtwebengine`). Full playback needs an Apple Music subscription and a Qt WebEngine installation with the required media codecs and Widevine support.
2. Use a signed [MusicKit developer token](https://developer.apple.com/documentation/applemusicapi/generating-developer-tokens). If its origins are restricted, include `http://127.0.0.1:43829`. Keep the signing key outside Dux.
3. Enter the developer token on the Apple Music card. Authorize the app in the Apple sign-in window.

Dux indexes library songs and uses the account's storefront for catalog search. Playback needs a matching Apple Music catalog song. A personal upload can appear in the library without having a playable match. The [MusicKit](https://developer.apple.com/musickit/) SDK runs in a background Qt WebEngine page with no player UI.

## Sync and playback

Use **Sync now** on the source page to refresh the library. Sync is one way. Playlists are read from the service when opened. Editing a local playlist leaves the service account unchanged. The index is limited to 100,000 distinct songs per account. A failed page fetch leaves the last completed sync intact.

Settings → Privacy → Search online catalogs lists the services that receive searches. Turn it off to search only the local index. Improved discovery is a separate setting for finding music from artists and tracks in other sources.

The service plays each track on the default output. Pause, resume, seek, volume, repeat, previous and next use the normal Dux controls. Downloading, casting, speed changes, gapless transitions, audio filters and crossfade are unavailable for these streams. Skipping to another source can take a moment while its renderer starts.

Dux stores API tokens in the desktop keyring. Soloist saves its own key and device pairing. MusicKit keeps its own sign-in profile. The profiles live under `$XDG_STATE_HOME/dmusic/playback/<library id>` (default `~/.local/state/dmusic/playback`). Soloist's playback cache is limited to 256 MB. Removing a source deletes its local profile and keyring entry. Backups exclude credentials and playback profiles. Restoring a library on another device requires signing in again. Revoking the grant at the provider is separate.

If a grant expires or a developer token changes, stop playback from that source and choose **Account → Sign in again** on the source page. Sign in with the same account to keep saved references valid. Canceling keeps the existing profile. To switch accounts, remove the source first.

The same setup is available from the terminal. The secret is read from standard input. Add `library=ID` to renew a source from `dmusic ipc libraries.list` in place.

```sh
dmusic ipc subscription.connect kind=spotify clientId=CLIENT_ID password=-
dmusic ipc subscription.connect kind=applemusic password=-
dmusic ipc subscription.cancel
```
