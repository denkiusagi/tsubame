# tsubame

A small Go application for reading and sending messages in your own Twitch and
YouTube live chats. It provides a merged terminal UI, a transparent local OBS
Browser Source overlay, and a plain stdout mode. Chat events use one normalized
message model and a bounded in-memory hub, so a future local TTS consumer (for
example, VOICEVOX) can subscribe without tying speech logic to either platform.

Twitch uses official EventSub/Helix APIs. Public YouTube chat is read through
the unofficial InnerTube web endpoint to avoid Data API read quota; YouTube
discovery and sending remain on the official API, and member-only chats fall
back to the official Live Streaming API. The InnerTube endpoint is undocumented
and may change. tsubame does not collect or store Google browser cookies.
Moderation/stream-control actions are not implemented yet.

## Requirements

- Go 1.24 or newer
- A Twitch developer application for Twitch chat
- A Google Cloud project with the YouTube Data API v3 enabled for YouTube chat
- An unlocked desktop OS keyring (Linux uses Secret Service over D-Bus)

## Build and run

```sh
go build -trimpath -ldflags "-s -w" -o tsubame ./cmd/tsubame
./tsubame
```

To build a static Linux executable:

```sh
CGO_ENABLED=0 go build -trimpath -ldflags "-s -w" -o tsubame ./cmd/tsubame
```

If the config file is missing, tsubame creates a starter config at
`~/.config/tsubame/config.toml` (or at the path passed to `-config`) and logs
that path. The file is created with mode `0600`; add your platform client IDs
and YouTube client secret before logging in. On the first interactive run
(without `-plain`), if neither platform is connected, tsubame opens its
Settings page. Press `?` at any time to open Settings, select Twitch or YouTube
with the arrow keys, and press Enter to log in. Press `b` to log in to both in
sequence. The interactive TUI opens before platform authentication and
discovery; those checks continue in the background with connection indicators.
The OBS overlay is served at `http://127.0.0.1:8099/`; add that URL as an OBS
Browser Source. The server refuses non-loopback bind addresses.

In the TUI, type a message and press Enter. Tab cycles the send destination
between all platforms, Twitch, and YouTube. Connected accounts appear in color;
hover over an `(error)` marker for platform error details. The Settings page
also separately controls terminal chat and OBS overlay formatting:
`Platform HH:MM DisplayName(username)`, username/display name visibility,
platform indicator, time, and terminal line spacing (one line per increment).
Platform names share one column width. The profile section sets your own chat
name and color. The platform indicator can be hidden, shown as a rail or platform
name, or both. The OBS rail can have rounded or square ends and a configurable
thickness. The OBS section also controls font size, icons, background
opacity, corner radius, background mode, whether new chat arrives at the bottom
or top, enter/exit animations, and a message timeout (enter values like `12s`,
`5m`, or `off`). The terminal chat uses the same bottom-up or top-down flow.
Settings links to the live browser overlay. Messages that leave the overlay are
discarded, so the overlay never accumulates off-screen chat. Moderator, VIP, and
member names use an inverted rectangle style. The terminal's own font size is
controlled by the terminal, not tsubame. Use `-plain` to print lines like
`twitch username: message` to stdout; connection status and diagnostics go to
stderr:

```sh
./tsubame -plain
```

Global flags go before the command.

## Twitch setup

1. Create a Twitch application in the [Twitch Developer Console](https://dev.twitch.tv/console/apps).
   Use a **Public** client type and register the exact redirect URI from
   `twitch.redirect_uri` (the default is `http://localhost:17563`). A client
   secret is not needed for PKCE.
2. Put its Client ID in `twitch.client_id`. If you change the redirect URI in
   the config, register that exact URL with Twitch too. Twitch requires an exact
   match, including port; if the configured port is occupied, choose another
   port and update both the config and Twitch app registration.
3. Authorize the streamer account:

   ```sh
   ./tsubame auth twitch
   ```

4. The app opens Twitch's login and consent page in your browser. After you
   approve, Twitch redirects to tsubame's local callback; PKCE exchanges the
   authorization code without a client secret. If automatic browser launch is
   unavailable, the TUI displays the URL. The app then looks up the
   authenticated account and subscribes to `channel.chat.message` using
   EventSub WebSocket. Sending uses Helix as the same authenticated account.

The requested Twitch scope set is intentionally broad to avoid repeated
consent if official moderation controls are added later. Those controls are not
exposed by this implementation yet.

## YouTube setup

1. Create a Google Cloud project, enable **YouTube Data API v3**, and configure
   an OAuth consent screen.
2. Create an OAuth client ID for a **Desktop app** and copy its client ID and
   client secret to `youtube.client_id` and `youtube.client_secret`.
3. Authorize the channel owner account:

   ```sh
   ./tsubame auth youtube
   ```

4. The app opens the Google authorization page in your browser. Sign into the
   channel owner account and approve access; the callback listens on a
   temporary `127.0.0.1` port. If automatic browser launch is unavailable, the
   app prints the URL. Tsubame caches Twitch's user ID and YouTube's channel ID
   and handle in `config.toml` after identity lookup. It uses the official API
   to send messages and normally discover broadcasts. If YouTube discovery is
   rejected for quota, the cached channel ID lets it check the public channel
   live page and read a live public stream with InnerTube. When YouTube requires
   authorization for the chat (for example, member-only chat), it uses the
   official `liveChatMessages.streamList` endpoint instead.

If the YouTube quota is already exhausted before the channel ID has ever been
cached, public discovery cannot identify which channel to check. After quota
resets, authorize/connect once to populate `youtube.channel_id`, or enter the
channel ID (and optionally its `@handle`) in the config manually.

In Google's OAuth testing mode, refresh tokens can expire after seven days.
Publishing the OAuth consent app avoids that testing-mode expiry, subject to
Google's current verification requirements. Public InnerTube reads do not use
the YouTube Data API quota. Initial channel identity lookup and broadcast
discovery use the official API (about 1 unit each); sends cost 20 units, and
member-only chat reads use `streamList` (5 units per connection).

## Credentials and privacy

OAuth tokens are stored as JSON in the OS keyring under the `tsubame` service,
with separate `twitch` and `youtube` accounts. Tokens are never written to the
TOML config or application logs. On Linux, a Secret Service implementation
(such as GNOME Keyring or KWallet with Secret Service support) must be running
and unlocked. A headless VPS or bare tmux session may not have one available.

For those environments only, an explicit plaintext opt-out is available:

```sh
./tsubame --token-store=file auth twitch
./tsubame --token-store=file auth youtube
./tsubame --token-store=file
```

The file is `tokens.json` beside the selected config and is created with mode
`0600`. This is not a silent fallback. Protect the file and its backups as
credentials. Public channel identifiers are cached in the TOML config, not in a
separate identity file; OAuth tokens remain only in the selected token store.

## Current capability matrix

| Capability | Twitch | YouTube |
| --- | --- | --- |
| Read own live chat | EventSub WebSocket | InnerTube for public chat; official `streamList` for member-only chat |
| Send as authenticated streamer | Helix chat messages | Live Chat API insert |
| Read while no broadcast is live | EventSub reconnects normally | Waits and discovers an active broadcast |
| Delete, timeout/ban, unban | Not implemented | Not implemented |
| Titles, categories, chat modes, polls, clips | Not implemented | Not implemented |
| OBS overlay and plain output | Yes | Yes |

Unsupported controls are intentionally not offered. YouTube Studio-only
features are not represented as API capabilities.

## Checks and smoke test

Run the local tests and verify the static build:

```sh
go test ./...
CGO_ENABLED=0 go build -trimpath -ldflags "-s -w" ./cmd/tsubame
```

For a live smoke test, authorize the account(s), start a private/unlisted test
broadcast, confirm incoming chat appears in both the TUI and the OBS page, then
send a short message to each platform and to `all`. Verify that a platform
without an active/authorized chat reports its own error without preventing a
send to the other platform. Do not test moderation against viewers without
their consent.
