# tsubame — OAuth-first rebuild outline (Twitch + YouTube)

A combined build brief for a single lightweight Go binary that reads and controls
a streamer's own Twitch and YouTube chat. No runtime, no Docker, no database
server; one static, stripped executable.

---

## 1. Product

- **Bubble Tea TUI**: merged Twitch + YouTube feed, per-source connection
  status, send box, and a target selector (all / one platform).
- **OBS overlay**: local HTTP server serving a transparent page that receives
  messages over SSE or WebSocket. Meant for an OBS Browser Source.
- **`-plain` mode**: normalized lines on stdout, status on stderr.
- **TOML config** and an in-memory bounded message history.
- **Single streamer, own channels only.** No multi-tenant OAuth, no app review,
  no separate bot accounts unless explicitly enabled.

Out of scope: Kick support is deferred for this phase. Also out of scope: a
general automation/action engine and plugin system, and any unofficial platform
transport, session-cookie scraping, or authenticated internal web APIs.

---

## 2. Auth and platform integrations

### Twitch

- **Auth**: OAuth 2.0 device-code flow (no client secret, no browser callback).
  Also support authorization-code + loopback if needed.
- **Scopes**:
  - `user:read:chat`, `user:write:chat`, `user:bot`
  - `channel:manage:broadcast`
  - `moderator:manage:banned_users`
  - `moderator:manage:chat_messages`, `moderator:read:chat_messages`
  - `moderator:read:chat_settings`, `moderator:manage:chat_settings`
  - `moderator:manage:announcements`
  - `moderator:manage:shoutouts`
  - `moderator:manage:warnings`
  - `moderator:read:shield_mode`, `moderator:manage:shield_mode`
  - `moderator:read:automod_settings`, `moderator:manage:automod_settings`
  - `moderator:manage:blocked_terms`
  - `moderator:read:unban_requests`, `moderator:manage:unban_requests`
  - `channel:manage:moderators`, `channel:manage:vips`
  - `channel:manage:raids`
  - `channel:manage:polls`, `channel:manage:predictions`
  - `clips:edit`
- **Read chat**: EventSub WebSocket at `wss://eventsub.wss.twitch.tv/ws`.
  - Subscribe to `channel.chat.message` with `broadcaster_user_id` = own id and
    `user_id` = own id.
  - Handle `session_welcome`, `keepalive`, `reconnect`, and revocation.
  - Reconnect and re-subscribe on drop.
- **Other events** (optional but recommended): `channel.follow`,
  `channel.subscribe`, `channel.raid`,
  `channel.channel_points_custom_reward_redemption.add`, `stream.online`,
  `stream.offline`.
- **Send**: Helix `POST /helix/chat/messages` with `user:write:chat`.
- **Identity**: `GET /helix/users` to obtain the numeric broadcaster id.
- **Refresh**: `/oauth2/token` with the refresh token.
- **No public URL required.**

### YouTube

- **Auth**: Google OAuth 2.0 loopback flow on `http://127.0.0.1:<port>`,
  `access_type=offline`, `prompt=consent`.
- **Scopes**: `youtube.readonly`, `youtube.force-ssl`.
- **Discovery**: `liveBroadcasts.list?mine=true&part=snippet,contentDetails`
  → active broadcast → `snippet.liveChatId`.
- **Read**: `liveChatMessages.streamList` (preferred) with fallback to
  `liveChatMessages.list` and `pollingIntervalMillis`.
  - Works for public, unlisted, private, and members-only on your own channel.
- **Send**: `liveChatMessages.insert` with `youtube.force-ssl`.
- **Title / description / category**:
  `PUT /liveBroadcasts?part=snippet`.
  - `snippet.scheduledStartTime` is required even for title-only updates.
  - Update `snippet.title`, `snippet.description`, `snippet.categoryId`.
- **Quota**: ~5 units per chat call; default 10k/day.
- **Refresh**: Google token endpoint; store the refresh token.
- **No public URL required** (loopback OAuth only).

---

## 3. Token storage

- Store OAuth tokens in the **OS keyring**:
  - Preferred: `github.com/zalando/go-keyring`
  - Alternative: `github.com/99designs/keyring` if a multi-backend abstraction
    is useful.
- Service name: `tsubame`. Account per platform (`twitch`, `youtube`,
  optionally `platform:account_id`).
- Value: JSON `TokenSet{access_token, refresh_token, expiry}`.
- **Never** write tokens to the config file, logs, or plaintext on disk.
- Refresh in the background before expiry and write the refreshed set back to
  the keyring.
- One refresh writer per platform to avoid races.
- Linux needs Secret Service/DBus. If the keyring is unavailable, fail with a
  clear message. An explicit `--token-store=file` opt-out (mode 0600) may exist,
  but must never be a silent fallback.
- Document that a headless VPS or bare tmux session may require the file opt-out.

---

## 4. Stream control

- **Send to all**: one input fans out to Twitch and YouTube at once.
  - Continue when one platform fails.
  - Surface per-platform errors in the TUI.
  - Respect per-platform length limits and rate limits.
- **Titles**: set across both platforms at once; truncate to the shortest limit
  (YouTube 100, Twitch 140).
- **Categories**: per-platform only. Twitch `game_id` and YouTube `categoryId`
  are different taxonomies; do not pretend one maps to the other.
- **Endpoints**:
  - Twitch: `GET /helix/channels`, `PATCH /helix/channels`,
    `GET /helix/games?name=...`
  - YouTube: `PUT /liveBroadcasts?part=snippet` (include
    `snippet.scheduledStartTime`; set `snippet.categoryId`)
- **TUI**: commands/keys for `send to all`, `set title`, and per-platform
  `set category`, with a confirmation/result line.

---

## 5. Moderation and chat controls

All writes act as the authenticated streamer, not a bot.

### Core, official on both

- Send message (one chat or all chats).
- Delete a single message.
- Timeout, ban, and unban a user.
- Read/update stream title and category.

### Twitch-only advanced controls (official Helix)

- Clear chat.
- Slow mode, followers-only, subs-only, emote-only, unique chat.
- Add/remove moderators and VIPs.
- Announce, shoutout, pin/unpin.
- Warn user, shield mode, AutoMod settings, blocked terms.
- Resolve unban requests.
- Raids, polls, predictions, clips, channel rewards.

### YouTube (official Live Chat API only)

- Delete message.
- Ban/timeout (`liveChatBans`, temporary max 86400s) and unban.
- Add/remove moderators.
- Do **not** promise chat modes, clear chat, polls, or clips; those are
  Studio-only.

### Requirements

- Extend the normalized message with:
  - platform message ID
  - platform user ID
  - badges
  - mod / broadcaster flags
- Gate every action on a per-platform capability set. Never expose an action the
  platform API does not support.
- For unsupported actions, hide/disable them or offer an “Open dashboard” link.
- TUI: per-message actions (delete, timeout, ban) and per-user actions
  (unban, mod, VIP where supported), with a result/error line.
- Optional future bridge: a companion browser extension over localhost WebSocket
  for the gaps (YouTube Studio settings, polls, clips). Off by default; never
  store web session cookies in the app.

---

## 6. Architecture

```
cmd/tsubame/                 TUI entry point, auth subcommands
internal/chat/               Message, Source, Sink, Supervise
internal/platform/twitch/    EventSub WebSocket + Helix
internal/platform/youtube/   OAuth + liveBroadcasts + liveChatMessages
internal/auth/               OAuth clients, keyring store, refresh
internal/hub/                fan-in/fan-out, statuses, senders
internal/control/            Controller interface + capability sets
internal/overlay/            HTML + SSE/WS for OBS
internal/tui/                Bubble Tea
internal/config/             TOML
```

- One supervisor goroutine per source with exponential backoff + jitter.
- Normalized `chat.Message` shared by TUI, overlay, and controllers.
- `Controller` interface for moderation/stream control:

```go
type Controller interface {
    Capabilities() Caps
    DeleteMessage(ctx context.Context, id string) error
    Ban(ctx context.Context, userID string, d time.Duration) error
    SetChatMode(ctx context.Context, mode ChatMode, on bool) error
    SetTitle(ctx context.Context, title string) error
    SetCategory(ctx context.Context, id string) error
    // ...
}
```

- Capability flags drive the TUI; unsupported actions are hidden or linked out.
- Overlay is served locally on `127.0.0.1:8099` by default.

---

## 7. Config sketch

```toml
[overlay]
addr = "127.0.0.1:8099"

[twitch]
client_id = "..."
# token lives in the OS keyring

[youtube]
client_id = "..."
client_secret = "..."
# token lives in the OS keyring

[ui]
scrollback = 2000

[control]
allow_unofficial_bridge = false
```

Startup flow:

1. `tsubame auth twitch|youtube` once per platform.
2. App reads tokens from the keyring, refreshes if needed.
3. Twitch discovers the broadcaster id; YouTube discovers the active broadcast.
4. Sources start, TUI/overlay come up.

---

## 8. Known constraints

- **YouTube** chat reads cost ~5 quota units per call.
- **Google OAuth testing mode** expires refresh tokens after 7 days unless the
  app is published; unverified is fine for personal use.
- **Twitch** has a much broader official moderation surface than YouTube.
- Twitch scope re-consent is annoying; request the full set up front.
- Message length limits and rate limits differ per platform; enforce locally.

---

## 9. Engineering constraints

- Go, static build:
  `CGO_ENABLED=0 go build -trimpath -ldflags "-s -w"`.
- Permissive licensing only. MIT Chatmux patterns may be adapted; Ghost Chat may
  be used as a reference. Do not copy AGPL code.
- Never log tokens or secrets.
- Token store mode 0600 if the file opt-out is used.
- Unit tests:
  - fake EventSub handshake
  - fake YouTube live-chat responses
  - OAuth loopback callback
  - capability gating
- Live smoke test on the streamer's own channels.

---

## 10. Deliverables

- Working repo that builds one static binary.
- README covering:
  - Twitch application + device flow
  - Google Cloud project + OAuth consent + loopback
  - keyring behavior and Linux Secret Service caveat
- Live smoke test instructions.
- Clear capability matrix in the UI/docs showing what each platform supports.

---

## 11. Open decisions

1. Whether to add the optional browser-extension bridge for the missing
   YouTube Studio controls (chat modes, polls, clips).
2. Chat-only first, or chat + Twitch events (subs/raids/redeems) from day one.
3. Whether to support optional bot accounts for sending in addition to the
   streamer account.
4. Publish the Google OAuth app now so refresh tokens do not expire after 7 days.

---

## 12. Futureproofing
The plan is for later to add the functionality of an app like bouyomichan so I can directly integrate with voicevox for tts with no other app in between so when architecting the app make sure any decisions won't impact the ability to do this in the future

---

## 13. UI look
- The chat in both the TUI and overlay should look like the example image I posted in the .references dir a platform colored vertical bar with rounded outer edge followed by the username in the same color then a colon and then the message
- highlighted messaged should have the username as a horizontal bar with the text being cutout from it 
- '?' should open the settings page for the app. For now just have the two platforms listed there with a login button that takes you to the browser authentication pages and all that workflow
