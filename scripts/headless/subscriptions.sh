# headless-nolib
# Both sign-in forms are reachable without making an account request.
card() { [ -n "$(ask rect "$1")" ]; }
gone() { [ -z "$("$@")" ]; }
wait_until "the Spotify card" 15 card kindCard-spotify
wait_until "the Apple Music card" 15 card kindCard-applemusic
settle 1
shot account-cards
clickrect kindCard-spotify
wait_until "the Spotify client ID" 10 card spotifyClientId
wait_until "the Soloist field" 10 card subscriptionKey
settle 1
shot spotify-account
wtype -k Escape
wait_until "the account dialog to close" 10 gone ask rect subscriptionKey
settle 1
clickrect kindCard-applemusic
wait_until "the developer token" 10 card subscriptionKey
settle 1
shot apple-account
wtype -k Escape
wait_until "the Apple dialog to close" 10 gone ask rect subscriptionKey
