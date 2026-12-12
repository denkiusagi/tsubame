package youtube

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"

	"tsubame/internal/chat"
)

const innerTubeUserAgent = "Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/131.0.0.0 Safari/537.36"

var errNoPublicBroadcast = errors.New("no active public YouTube broadcast was found")

var (
	innerTubeAPIKeyPattern        = regexp.MustCompile(`"INNERTUBE_API_KEY"\s*:\s*"([^"]+)"`)
	innerTubeClientVersionPattern = regexp.MustCompile(`"INNERTUBE_CLIENT_VERSION"\s*:\s*"([^"]+)"`)
	innerTubeVisitorPattern       = regexp.MustCompile(`"VISITOR_DATA"\s*:\s*"([^"]+)"`)
	innerTubeContinuationPattern  = regexp.MustCompile(`"continuation"\s*:\s*"([^"]+)"`)
	youTubeCanonicalPattern       = regexp.MustCompile(`<link rel="canonical" href="https://www\.youtube\.com/watch\?v=([^"&]+)`)
)

type innerTubeSession struct {
	APIKey        string
	ClientVersion string
	VisitorData   string
	Continuation  string
}

type innerTubeResponse struct {
	ContinuationContents struct {
		LiveChatContinuation struct {
			Actions       []json.RawMessage       `json:"actions"`
			Continuations []innerTubeContinuation `json:"continuations"`
		} `json:"liveChatContinuation"`
	} `json:"continuationContents"`
	Error struct {
		Code    int    `json:"code"`
		Message string `json:"message"`
		Status  string `json:"status"`
	} `json:"error"`
}

type innerTubeContinuation struct {
	Timed        *innerTubeContinuationData `json:"timedContinuationData"`
	Invalidation *innerTubeContinuationData `json:"invalidationContinuationData"`
	Reload       *innerTubeContinuationData `json:"reloadContinuationData"`
}

type innerTubeContinuationData struct {
	Continuation string `json:"continuation"`
	TimeoutMS    int    `json:"timeoutMs"`
}

type innerTubeText struct {
	SimpleText string `json:"simpleText"`
	Runs       []struct {
		Text  string `json:"text"`
		Emoji struct {
			EmojiID   string   `json:"emojiId"`
			Shortcuts []string `json:"shortcuts"`
		} `json:"emoji"`
	} `json:"runs"`
}

func (t innerTubeText) String() string {
	if t.SimpleText != "" {
		return t.SimpleText
	}
	var text strings.Builder
	for _, run := range t.Runs {
		if run.Text != "" {
			text.WriteString(run.Text)
		} else if len(run.Emoji.Shortcuts) > 0 {
			text.WriteString(run.Emoji.Shortcuts[0])
		} else if run.Emoji.EmojiID != "" {
			text.WriteString(run.Emoji.EmojiID)
		}
	}
	return text.String()
}

type innerTubeMessageRenderer struct {
	ID                      string        `json:"id"`
	Message                 innerTubeText `json:"message"`
	AuthorName              innerTubeText `json:"authorName"`
	AuthorExternalChannelID string        `json:"authorExternalChannelId"`
	TimestampUsec           string        `json:"timestampUsec"`
	PurchaseAmountText      innerTubeText `json:"purchaseAmountText"`
	HeaderSubtext           innerTubeText `json:"headerSubtext"`
	AuthorBadges            []struct {
		Renderer struct {
			Tooltip string `json:"tooltip"`
			Icon    struct {
				IconType string `json:"iconType"`
			} `json:"icon"`
		} `json:"liveChatAuthorBadgeRenderer"`
	} `json:"authorBadges"`
}

type publicPlayerResponse struct {
	VideoDetails struct {
		VideoID       string `json:"videoId"`
		ChannelID     string `json:"channelId"`
		IsLiveContent bool   `json:"isLiveContent"`
	} `json:"videoDetails"`
	Microformat struct {
		Player struct {
			LiveBroadcastDetails struct {
				IsLiveNow  bool `json:"isLiveNow"`
				IsUpcoming bool `json:"isUpcoming"`
			} `json:"liveBroadcastDetails"`
		} `json:"playerMicroformatRenderer"`
	} `json:"microformat"`
}

func (c *Client) DiscoverPublic(ctx context.Context) error {
	if c.channelID == "" && c.channelHandle == "" {
		return errors.New("YouTube channel identity is not cached; connect while API quota is available to cache it")
	}
	channelPath := ""
	if c.channelID != "" {
		channelPath = "/channel/" + url.PathEscape(c.channelID) + "/live"
	} else {
		handle := strings.TrimPrefix(c.channelHandle, "@")
		channelPath = "/@" + url.PathEscape(handle) + "/live"
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.webBaseURL+channelPath, nil)
	if err != nil {
		return err
	}
	req.Header.Set("User-Agent", innerTubeUserAgent)
	req.Header.Set("Accept-Language", "en-US,en;q=0.9")
	resp, err := c.http.Do(req)
	if err != nil {
		return fmt.Errorf("load public YouTube live page: %w", err)
	}
	defer resp.Body.Close()
	page, err := io.ReadAll(io.LimitReader(resp.Body, 12<<20))
	if err != nil {
		return err
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return fmt.Errorf("load public YouTube live page (%s)", resp.Status)
	}
	player, playerErr := parsePublicPlayerResponse(page)
	videoID := player.VideoDetails.VideoID
	if videoID == "" && resp.Request != nil && resp.Request.URL != nil {
		videoID = resp.Request.URL.Query().Get("v")
		if videoID == "" {
			parts := strings.Split(strings.Trim(resp.Request.URL.Path, "/"), "/")
			if len(parts) >= 2 && parts[len(parts)-2] == "live" {
				videoID = parts[len(parts)-1]
			}
		}
	}
	if videoID == "" {
		videoID = regexpCapture(youTubeCanonicalPattern, page)
	}
	if videoID == "" {
		c.clearPublicBroadcast()
		if playerErr != nil {
			return fmt.Errorf("public live page did not expose a video ID: %w", playerErr)
		}
		return errNoPublicBroadcast
	}
	if playerErr != nil || player.VideoDetails.VideoID != videoID ||
		!player.Microformat.Player.LiveBroadcastDetails.IsLiveNow ||
		player.Microformat.Player.LiveBroadcastDetails.IsUpcoming {
		player, err = c.fetchPublicWatchPlayer(ctx, videoID)
		if err != nil {
			return err
		}
	}
	if player.VideoDetails.VideoID != "" && player.VideoDetails.VideoID != videoID {
		return fmt.Errorf("public live page resolved to mismatched video %q", player.VideoDetails.VideoID)
	}
	if c.channelID != "" && player.VideoDetails.ChannelID != "" && player.VideoDetails.ChannelID != c.channelID {
		return errors.New("public live page resolved to a different channel")
	}
	live := player.Microformat.Player.LiveBroadcastDetails.IsLiveNow
	if !live || player.Microformat.Player.LiveBroadcastDetails.IsUpcoming {
		c.clearPublicBroadcast()
		return errNoPublicBroadcast
	}
	if c.broadcast != videoID {
		c.chatID = ""
		c.pageToken = ""
		c.skipBacklog = true
		c.officialChat = false
		c.innerTube = innerTubeSession{}
	}
	c.broadcast = videoID
	return nil
}

func (c *Client) fetchPublicWatchPlayer(ctx context.Context, videoID string) (publicPlayerResponse, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.webBaseURL+"/watch?v="+url.QueryEscape(videoID), nil)
	if err != nil {
		return publicPlayerResponse{}, err
	}
	req.Header.Set("User-Agent", innerTubeUserAgent)
	req.Header.Set("Accept-Language", "en-US,en;q=0.9")
	resp, err := c.http.Do(req)
	if err != nil {
		return publicPlayerResponse{}, fmt.Errorf("load public YouTube watch page: %w", err)
	}
	defer resp.Body.Close()
	page, err := io.ReadAll(io.LimitReader(resp.Body, 12<<20))
	if err != nil {
		return publicPlayerResponse{}, err
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return publicPlayerResponse{}, fmt.Errorf("load public YouTube watch page (%s)", resp.Status)
	}
	player, err := parsePublicPlayerResponse(page)
	if err != nil {
		return publicPlayerResponse{}, fmt.Errorf("parse public YouTube watch page: %w", err)
	}
	return player, nil
}

func (c *Client) clearPublicBroadcast() {
	if c.officialChat {
		return
	}
	c.broadcast = ""
	c.chatID = ""
	c.pageToken = ""
	c.skipBacklog = false
	c.innerTube = innerTubeSession{}
}

func parsePublicPlayerResponse(page []byte) (publicPlayerResponse, error) {
	for _, marker := range [][]byte{[]byte("ytInitialPlayerResponse"), []byte(`"ytInitialPlayerResponse"`)} {
		start := bytes.Index(page, marker)
		if start < 0 {
			continue
		}
		start += len(marker)
		objectStart := start + bytes.IndexByte(page[start:], '{')
		if objectStart < start {
			continue
		}
		object, ok := extractJSONObject(page, objectStart)
		if !ok {
			continue
		}
		var response publicPlayerResponse
		if err := json.Unmarshal(object, &response); err != nil {
			continue
		}
		if response.VideoDetails.VideoID != "" || response.Microformat.Player.LiveBroadcastDetails.IsLiveNow {
			return response, nil
		}
	}
	return publicPlayerResponse{}, errors.New("ytInitialPlayerResponse was not found or did not contain video details")
}

func extractJSONObject(data []byte, start int) ([]byte, bool) {
	if start < 0 || start >= len(data) || data[start] != '{' {
		return nil, false
	}
	depth := 0
	inString := false
	escaped := false
	for i := start; i < len(data); i++ {
		ch := data[i]
		if inString {
			if escaped {
				escaped = false
				continue
			}
			if ch == '\\' {
				escaped = true
			} else if ch == '"' {
				inString = false
			}
			continue
		}
		switch ch {
		case '"':
			inString = true
		case '{':
			depth++
		case '}':
			depth--
			if depth == 0 {
				return data[start : i+1], true
			}
		}
	}
	return nil, false
}

func (c *Client) streamInnerTube(ctx context.Context, emit func(chat.Message)) error {
	if c.innerTube.APIKey == "" {
		session, err := c.loadInnerTubeSession(ctx)
		if err != nil {
			return err
		}
		c.innerTube = session
		c.pageToken = session.Continuation
	}
	for ctx.Err() == nil {
		clientContext := map[string]string{
			"clientName": "WEB", "clientVersion": c.innerTube.ClientVersion,
			"hl": "en", "gl": "US",
		}
		if c.innerTube.VisitorData != "" {
			clientContext["visitorData"] = c.innerTube.VisitorData
		}
		payload, err := json.Marshal(map[string]any{
			"context":      map[string]any{"client": clientContext},
			"continuation": c.pageToken,
		})
		if err != nil {
			return err
		}
		endpoint := c.innerTubeAPIBase + "/live_chat/get_live_chat?key=" + url.QueryEscape(c.innerTube.APIKey)
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, strings.NewReader(string(payload)))
		if err != nil {
			return err
		}
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Origin", c.webBaseURL)
		req.Header.Set("Referer", c.webBaseURL+"/live_chat?is_popout=1&v="+url.QueryEscape(c.broadcast))
		req.Header.Set("User-Agent", innerTubeUserAgent)
		req.Header.Set("X-Youtube-Client-Name", "1")
		req.Header.Set("X-Youtube-Client-Version", c.innerTube.ClientVersion)
		if c.innerTube.VisitorData != "" {
			req.Header.Set("X-Goog-Visitor-Id", c.innerTube.VisitorData)
		}
		resp, err := c.http.Do(req)
		if err != nil {
			return err
		}
		responseBody, readErr := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
		_ = resp.Body.Close()
		if readErr != nil {
			return readErr
		}
		if resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusForbidden || requiresInnerTubeAuth(responseBody) {
			return fmt.Errorf("%w: %s", errInnerTubeRequiresAPI, strings.TrimSpace(string(responseBody)))
		}
		if resp.StatusCode < 200 || resp.StatusCode >= 300 {
			return fmt.Errorf("InnerTube live chat (%s): %s", resp.Status, strings.TrimSpace(string(responseBody)))
		}
		var response innerTubeResponse
		if err := json.Unmarshal(responseBody, &response); err != nil {
			return fmt.Errorf("decode InnerTube chat response: %w", err)
		}
		if response.Error.Code != 0 {
			if requiresInnerTubeAuth([]byte(response.Error.Status + " " + response.Error.Message)) {
				return fmt.Errorf("%w: %s", errInnerTubeRequiresAPI, response.Error.Message)
			}
			return fmt.Errorf("InnerTube chat error (%d): %s", response.Error.Code, response.Error.Message)
		}
		continuation, timeout := nextInnerTubeContinuation(response.ContinuationContents.LiveChatContinuation.Continuations)
		c.pageToken = continuation
		if c.skipBacklog {
			// The initial continuation can contain recent messages. Skip it so the
			// reader starts at the live edge rather than replaying chat history.
			c.skipBacklog = false
		} else {
			c.emitInnerTubeActions(response.ContinuationContents.LiveChatContinuation.Actions, emit)
		}
		if continuation == "" {
			c.broadcast = ""
			c.chatID = ""
			c.pageToken = ""
			c.officialChat = false
			c.innerTube = innerTubeSession{}
			return errors.New("InnerTube live chat response has no continuation token")
		}
		if timeout < 250 {
			timeout = 1000
		}
		if err := wait(ctx, time.Duration(timeout)*time.Millisecond); err != nil {
			return err
		}
	}
	return ctx.Err()
}

func (c *Client) loadInnerTubeSession(ctx context.Context) (innerTubeSession, error) {
	pageURL := c.webBaseURL + "/live_chat?is_popout=1&v=" + url.QueryEscape(c.broadcast)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, pageURL, nil)
	if err != nil {
		return innerTubeSession{}, err
	}
	req.Header.Set("User-Agent", innerTubeUserAgent)
	req.Header.Set("Accept-Language", "en-US,en;q=0.9")
	resp, err := c.http.Do(req)
	if err != nil {
		return innerTubeSession{}, err
	}
	defer resp.Body.Close()
	page, err := io.ReadAll(io.LimitReader(resp.Body, 12<<20))
	if err != nil {
		return innerTubeSession{}, err
	}
	if resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusForbidden || requiresInnerTubeAuth(page) {
		return innerTubeSession{}, fmt.Errorf("%w: YouTube requires an authenticated chat session", errInnerTubeRequiresAPI)
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return innerTubeSession{}, fmt.Errorf("load YouTube live chat page (%s)", resp.Status)
	}
	apiKey := regexpCapture(innerTubeAPIKeyPattern, page)
	clientVersion := regexpCapture(innerTubeClientVersionPattern, page)
	visitorData := regexpCapture(innerTubeVisitorPattern, page)
	chatMarker := []byte(`"liveChatRenderer"`)
	marker := strings.Index(string(page), string(chatMarker))
	if marker < 0 {
		if requiresInnerTubeAuth(page) {
			return innerTubeSession{}, fmt.Errorf("%w: YouTube did not expose a public live chat", errInnerTubeRequiresAPI)
		}
		return innerTubeSession{}, fmt.Errorf("%w: InnerTube live chat renderer was not found on the video page", errInnerTubeRequiresAPI)
	}
	continuation := regexpCapture(innerTubeContinuationPattern, page[marker:])
	if continuation == "" {
		return innerTubeSession{}, fmt.Errorf("%w: YouTube did not expose a chat continuation", errInnerTubeRequiresAPI)
	}
	if apiKey == "" || clientVersion == "" {
		return innerTubeSession{}, fmt.Errorf("%w: could not find InnerTube client credentials on the video page", errInnerTubeRequiresAPI)
	}
	return innerTubeSession{APIKey: apiKey, ClientVersion: clientVersion, VisitorData: visitorData, Continuation: continuation}, nil
}

func regexpCapture(pattern *regexp.Regexp, input []byte) string {
	match := pattern.FindSubmatch(input)
	if len(match) < 2 {
		return ""
	}
	return string(match[1])
}

func requiresInnerTubeAuth(body []byte) bool {
	text := strings.ToUpper(string(body))
	for _, marker := range []string{"LOGIN_REQUIRED", "LOGINREQUIRED", "MEMBERS_ONLY", "MEMBERS-ONLY", "MEMBERS ONLY", "MEMBERSHIP REQUIRED", "AUTHENTICATION REQUIRED", "UNAUTHENTICATED", "PERMISSION_DENIED"} {
		if strings.Contains(text, marker) {
			return true
		}
	}
	return false
}

func nextInnerTubeContinuation(continuations []innerTubeContinuation) (string, int) {
	for _, item := range continuations {
		for _, data := range []*innerTubeContinuationData{item.Timed, item.Invalidation, item.Reload} {
			if data != nil && data.Continuation != "" {
				return data.Continuation, data.TimeoutMS
			}
		}
	}
	return "", 0
}

func (c *Client) emitInnerTubeActions(actions []json.RawMessage, emit func(chat.Message)) {
	for _, rawAction := range actions {
		var action struct {
			AddChatItem struct {
				Item map[string]json.RawMessage `json:"item"`
			} `json:"addChatItemAction"`
		}
		if err := json.Unmarshal(rawAction, &action); err != nil || len(action.AddChatItem.Item) == 0 {
			continue
		}
		var renderer innerTubeMessageRenderer
		found := false
		for _, name := range []string{"liveChatTextMessageRenderer", "liveChatPaidMessageRenderer", "liveChatPaidStickerRenderer", "liveChatMembershipItemRenderer"} {
			if payload, ok := action.AddChatItem.Item[name]; ok {
				if err := json.Unmarshal(payload, &renderer); err == nil {
					found = true
					break
				}
			}
		}
		if !found || renderer.ID == "" {
			continue
		}
		text := renderer.Message.String()
		if text == "" {
			text = renderer.HeaderSubtext.String()
		}
		if text == "" {
			text = renderer.PurchaseAmountText.String()
		}
		if text == "" {
			continue
		}
		badges := make([]string, 0, len(renderer.AuthorBadges))
		for _, badge := range renderer.AuthorBadges {
			value := badge.Renderer.Tooltip
			if value == "" {
				value = badge.Renderer.Icon.IconType
			}
			if value != "" {
				badges = append(badges, value)
			}
		}
		var at time.Time
		if micros, err := strconv.ParseInt(renderer.TimestampUsec, 10, 64); err == nil && micros > 0 {
			at = time.UnixMicro(micros)
		} else {
			at = time.Now()
		}
		self := renderer.AuthorExternalChannelID != "" && renderer.AuthorExternalChannelID == c.channelID
		emit(chat.Message{
			ID: renderer.ID, Platform: chat.YouTube, UserID: renderer.AuthorExternalChannelID,
			Username: renderer.AuthorName.String(), DisplayName: renderer.AuthorName.String(), Text: text, Badges: badges,
			Broadcaster: self, Self: self, At: at,
		})
	}
}
