# The browser receives a query only when its button is pressed.
cat >"$W/bin/google-chrome-stable" <<'SH'
#!/bin/sh
printf '%s\n' "$5" >>"$HOME/web-requests"
SH
chmod +x "$W/bin/google-chrome-stable"
rpc settings.set '{"onlineSearch":true}' >/dev/null
go search
ui focusSearch
wtype 'Test Artist'
wait_until "the web search term" 10 ask_is "Test Artist" searchText
wait_until "Spotify" 10 ask_is 1 mainShown Spotify
wait_until "Apple Music" 10 ask_is 1 mainShown "Apple Music"
settle 1
shot web-search
[ ! -e "$HOME/web-requests" ] || exit 1
clickrect webOpen_spotify
wait_until "the Spotify search" 10 grep -Fxq -- '--app=https://open.spotify.com/search/Test%20Artist' "$HOME/web-requests"
clickrect webOpen_apple
wait_until "the Apple Music search" 10 grep -Fxq -- '--app=https://music.apple.com/search?term=Test+Artist' "$HOME/web-requests"
ui focusSearch
wtype -M ctrl -k a -m ctrl
wtype 'https://open.spotify.com/track/123'
wait_until "a Spotify link" 10 ask_is 1 mainShown "Open in Spotify"
wtype -k Return
wait_until "the Spotify link" 10 grep -Fxq -- '--app=https://open.spotify.com/track/123' "$HOME/web-requests"
rpc settings.set '{"onlineSearch":false}' >/dev/null
wait_until "the web buttons to hide" 10 ask_is 0 mainShown Spotify
wait_until "Apple Music to hide" 10 ask_is 0 mainShown "Apple Music"
