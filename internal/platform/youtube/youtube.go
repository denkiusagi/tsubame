package youtube

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"

	"tsubame/internal/auth"
	"tsubame/internal/chat"
	"tsubame/internal/retry"
)

const apiBase = "https://www.googleapis.com/youtube/v3"
const liveAPIBase = "https://youtube.googleapis.com/youtube/v3"
const webBase = "https://www.youtube.com"

var errInnerTubeRequiresAPI = errors.New("this chat requires official API authorization")

type Client struct {
	manager          *auth.TokenManager
	http             *http.Client
	baseURL          string
	liveBaseURL      string
	webBaseURL       string
	innerTubeAPIBase string
	broadcast        string
	channelID        string
	channelHandle    string
	chatID           string
	pageToken        string
	skipBacklog      bool
	officialChat     bool
	innerTube        innerTubeSession
}

type ChannelIdentity struct {
	ChannelID string
	Handle    string
}

type liveChatListResponse struct {
	NextPageToken string         `json:"nextPageToken"`
	OfflineAt     string         `json:"offlineAt"`
	Items         []liveChatItem `json:"items"`
}

type liveChatItem struct {
	ID      string `json:"id"`
	Snippet struct {
		DisplayMessage string    `json:"displayMessage"`
		Type           string    `json:"type"`
		PublishedAt    time.Time `json:"publishedAt"`
	} `json:"snippet"`
	Author struct {
		ChannelID string `json:"channelId"`
		Name      string `json:"displayName"`
		Badges    []struct {
			Type string `json:"type"`
		} `json:"badges"`
		Moderator bool `json:"isChatModerator"`
		Owner     bool `json:"isChatOwner"`
	} `json:"authorDetails"`
}

func New(manager *auth.TokenManager) *Client {
	return &Client{
		manager: manager, http: &http.Client{Timeout: 30 * time.Second}, baseURL: apiBase, liveBaseURL: liveAPIBase,
		webBaseURL: webBase, innerTubeAPIBase: "https://www.youtube.com/youtubei/v1",
	}
}

func (c *Client) SetIdentity(channelID, handle string) {
	if channelID != "" {
		c.channelID = channelID
	}
	if handle != "" {
		c.channelHandle = handle
	}
}

func (c *Client) Identity() ChannelIdentity {
	return ChannelIdentity{ChannelID: c.channelID, Handle: c.channelHandle}
}

func (c *Client) DiscoverIdentity(ctx context.Context) (ChannelIdentity, error) {
	var response struct {
		Items []struct {
			ID      string `json:"id"`
			Snippet struct {
				CustomURL string `json:"customUrl"`
			} `json:"snippet"`
		} `json:"items"`
	}
	query := url.Values{"part": {"snippet"}, "mine": {"true"}, "maxResults": {"1"}}
	if err := c.api(ctx, http.MethodGet, c.baseURL+"/channels?"+query.Encode(), nil, &response); err != nil {
		return ChannelIdentity{}, err
	}
	if len(response.Items) == 0 || response.Items[0].ID == "" {
		return ChannelIdentity{}, errors.New("YouTube did not return the authorized channel")
	}
	identity := ChannelIdentity{ChannelID: response.Items[0].ID, Handle: response.Items[0].Snippet.CustomURL}
	c.SetIdentity(identity.ChannelID, identity.Handle)
	return identity, nil
}

func (c *Client) Discover(ctx context.Context) error {
	var response struct {
		Items []struct {
			ID      string `json:"id"`
			Snippet struct {
				LiveChatID string `json:"liveChatId"`
				ChannelID  string `json:"channelId"`
				Title      string `json:"title"`
			} `json:"snippet"`
			Status struct {
				LifeCycleStatus string `json:"lifeCycleStatus"`
			} `json:"status"`
		} `json:"items"`
	}
	query := url.Values{"part": {"snippet,status"}, "mine": {"true"}, "maxResults": {"10"}}
	if err := c.api(ctx, http.MethodGet, c.baseURL+"/liveBroadcasts?"+query.Encode(), nil, &response); err != nil {
		return err
	}
	for _, broadcast := range response.Items {
		if broadcast.Status.LifeCycleStatus == "live" && broadcast.Snippet.LiveChatID != "" {
			if c.broadcast != broadcast.ID || (c.chatID != "" && c.chatID != broadcast.Snippet.LiveChatID) {
				c.pageToken = ""
				c.skipBacklog = true
				c.officialChat = false
				c.innerTube = innerTubeSession{}
			} else if c.chatID == "" {
				c.pageToken = ""
				c.skipBacklog = true
				if !c.officialChat {
					c.innerTube = innerTubeSession{}
				}
			}
			c.broadcast = broadcast.ID
			c.channelID = broadcast.Snippet.ChannelID
			c.chatID = broadcast.Snippet.LiveChatID
			return nil
		}
	}
	return errors.New("no active YouTube live broadcast with chat was found")
}

func (c *Client) SendMessage(text string) error {
	if c.chatID == "" {
		return errors.New("YouTube live chat is not available")
	}
	if len([]rune(text)) > 200 {
		return errors.New("YouTube live chat messages are limited to 200 characters")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	query := url.Values{"part": {"snippet"}}
	body := map[string]any{"snippet": map[string]any{"liveChatId": c.chatID, "type": "textMessageEvent", "textMessageDetails": textDetails(text)}}
	return c.api(ctx, http.MethodPost, c.baseURL+"/liveChat/messages?"+query.Encode(), body, nil)
}

func textDetails(text string) map[string]string { return map[string]string{"messageText": text} }

func (c *Client) Run(ctx context.Context, emit func(chat.Message), status func(chat.Status)) {
	delay := time.Second
	for ctx.Err() == nil {
		if c.officialChat && c.chatID == "" {
			err := c.Discover(ctx)
			if ctx.Err() != nil {
				return
			}
			if err != nil {
				if chat.IsQuotaExceeded(err.Error()) || isNoBroadcastError(err) {
					previousVideo := c.broadcast
					if publicErr := c.DiscoverPublic(ctx); publicErr == nil && c.broadcast != previousVideo {
						continue
					} else if publicErr != nil && !errors.Is(publicErr, errNoPublicBroadcast) {
						err = fmt.Errorf("%w; public discovery failed: %v", err, publicErr)
					} else if isNoBroadcastError(err) && errors.Is(publicErr, errNoPublicBroadcast) {
						err = errNoPublicBroadcast
					}
				}
				c.reportDiscoveryFailure(err, status)
				if wait(ctx, discoveryRetryInterval(err)) != nil {
					return
				}
				continue
			}
			if !c.officialChat {
				continue
			}
		}
		if c.broadcast == "" {
			status(chat.Status{Platform: chat.YouTube, Text: "waiting for an active live broadcast", Online: false, StreamingKnown: true})
			if err := c.discoverWithPublicFallback(ctx); err != nil {
				if ctx.Err() != nil {
					return
				}
				c.reportDiscoveryFailure(err, status)
				if wait(ctx, discoveryRetryInterval(err)) != nil {
					return
				}
				continue
			}
		}
		reader := "InnerTube"
		if c.officialChat {
			reader = "official streamList"
		}
		status(chat.Status{Platform: chat.YouTube, Text: "connected via " + reader, Online: true, Streaming: true, StreamingKnown: true})
		var err error
		if c.officialChat {
			err = c.streamList(ctx, emit)
		} else {
			err = c.streamInnerTube(ctx, emit)
		}
		if ctx.Err() != nil {
			return
		}
		if errors.Is(err, errInnerTubeRequiresAPI) && !c.officialChat {
			c.officialChat = true
			c.pageToken = ""
			c.skipBacklog = true
			status(chat.Status{Platform: chat.YouTube, Text: "chat requires account authorization; switching to official streamList", Online: true})
			continue
		}
		if err != nil {
			quotaExceeded := chat.IsQuotaExceeded(err.Error())
			text := "YouTube chat reader reconnecting"
			if quotaExceeded {
				text = "YouTube quota exceeded"
			}
			status(chat.Status{
				Platform: chat.YouTube, Text: text, ErrorDetail: reader + ": " + err.Error(), Online: false,
				QuotaExceeded: quotaExceeded, QuotaKnown: quotaExceeded, Error: true,
			})
			if c.officialChat {
				c.chatID = ""
				c.pageToken = ""
			}
			if wait(ctx, retry.Jitter(delay)) != nil {
				return
			}
			if delay < 30*time.Second {
				delay = min(delay*2, 30*time.Second)
			}
			continue
		}
		if c.officialChat && c.chatID == "" {
			delay = time.Second
			continue
		}
		delay = time.Second
		if wait(ctx, 250*time.Millisecond) != nil {
			return
		}
	}
}

func discoveryRetryInterval(err error) time.Duration {
	if chat.IsQuotaExceeded(err.Error()) {
		return 45 * time.Second
	}
	return 30 * time.Second
}

func (c *Client) discoverWithPublicFallback(ctx context.Context) error {
	apiErr := c.Discover(ctx)
	if apiErr == nil {
		return nil
	}
	quotaExceeded := chat.IsQuotaExceeded(apiErr.Error())
	noBroadcast := isNoBroadcastError(apiErr)
	if !quotaExceeded && !noBroadcast {
		return apiErr
	}
	if c.channelID == "" && c.channelHandle == "" {
		return apiErr
	}
	if err := c.DiscoverPublic(ctx); err != nil {
		if noBroadcast && errors.Is(err, errNoPublicBroadcast) {
			return errNoPublicBroadcast
		}
		if quotaExceeded {
			return fmt.Errorf("%w; public discovery failed: %v", apiErr, err)
		}
		return err
	}
	return nil
}

func isNoBroadcastError(err error) bool {
	return errors.Is(err, errNoPublicBroadcast) || strings.Contains(err.Error(), "no active YouTube live broadcast")
}

func (c *Client) reportDiscoveryFailure(err error, status func(chat.Status)) {
	quotaExceeded := chat.IsQuotaExceeded(err.Error())
	noBroadcast := isNoBroadcastError(err)
	text := "YouTube discovery failed"
	if noBroadcast {
		text = "Waiting for an active YouTube broadcast"
	} else if quotaExceeded {
		text = "YouTube quota exceeded"
	}
	detail := err.Error()
	if noBroadcast {
		detail = ""
	}
	status(chat.Status{
		Platform: chat.YouTube, Text: text, ErrorDetail: detail, Online: false,
		Streaming: false, StreamingKnown: noBroadcast,
		QuotaExceeded: quotaExceeded, QuotaKnown: quotaExceeded, Error: !noBroadcast,
	})
}

func (c *Client) streamList(ctx context.Context, emit func(chat.Message)) error {
	query := url.Values{"part": {"snippet,authorDetails"}, "liveChatId": {c.chatID}, "maxResults": {"200"}}
	if c.pageToken != "" {
		query.Set("pageToken", c.pageToken)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.liveBaseURL+"/liveChat/messages/stream?"+query.Encode(), nil)
	if err != nil {
		return err
	}
	token, err := c.manager.AccessToken(ctx)
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+token)
	resp, err := c.http.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
		return fmt.Errorf("YouTube streamList API (%s): %s", resp.Status, strings.TrimSpace(string(body)))
	}
	decoder := json.NewDecoder(resp.Body)
	for {
		var response liveChatListResponse
		if err := decoder.Decode(&response); err != nil {
			if errors.Is(err, io.EOF) {
				return nil
			}
			return fmt.Errorf("decode YouTube chat stream: %w", err)
		}
		if response.OfflineAt != "" {
			c.chatID = ""
			c.pageToken = ""
			c.skipBacklog = false
			return nil
		}
		c.pageToken = response.NextPageToken
		if c.skipBacklog {
			// The initial stream response contains recent history. Cursor past it
			// so only newly arriving messages are emitted.
			c.skipBacklog = false
			continue
		}
		c.emitMessages(response.Items, emit)
	}
}

func (c *Client) emitMessages(items []liveChatItem, emit func(chat.Message)) {
	for _, item := range items {
		if item.Snippet.Type != "textMessageEvent" || item.ID == "" {
			continue
		}
		badges := make([]string, 0, len(item.Author.Badges))
		for _, badge := range item.Author.Badges {
			badges = append(badges, badge.Type)
		}
		at := item.Snippet.PublishedAt
		if at.IsZero() {
			at = time.Now()
		}
		emit(chat.Message{
			ID: item.ID, Platform: chat.YouTube, UserID: item.Author.ChannelID,
			Username: item.Author.Name, DisplayName: item.Author.Name, Text: item.Snippet.DisplayMessage,
			Badges: badges, Moderator: item.Author.Moderator, Broadcaster: item.Author.Owner,
			Self: item.Author.Owner || (c.channelID != "" && item.Author.ChannelID == c.channelID), At: at,
		})
	}
}

func (c *Client) api(ctx context.Context, method, endpoint string, input, output any) error {
	token, err := c.manager.AccessToken(ctx)
	if err != nil {
		return err
	}
	var body io.Reader
	if input != nil {
		data, err := json.Marshal(input)
		if err != nil {
			return err
		}
		body = strings.NewReader(string(data))
	}
	req, err := http.NewRequestWithContext(ctx, method, endpoint, body)
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+token)
	if input != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := c.http.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		data, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
		return fmt.Errorf("YouTube API (%s): %s", resp.Status, strings.TrimSpace(string(data)))
	}
	if output != nil {
		if err := json.NewDecoder(resp.Body).Decode(output); err != nil {
			return err
		}
	}
	return nil
}

func wait(ctx context.Context, duration time.Duration) error {
	timer := time.NewTimer(duration)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return nil
	}
}
