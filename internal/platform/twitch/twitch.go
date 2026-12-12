package twitch

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/gorilla/websocket"
	"tsubame/internal/auth"
	"tsubame/internal/chat"
	"tsubame/internal/retry"
)

const apiBase = "https://api.twitch.tv/helix"

type Client struct {
	clientID    string
	manager     *auth.TokenManager
	http        *http.Client
	apiBase     string
	eventSubURL string
	userID      string
	username    string
}

func New(clientID string, manager *auth.TokenManager) *Client {
	return &Client{
		clientID: clientID, manager: manager, http: &http.Client{Timeout: 20 * time.Second},
		apiBase: apiBase, eventSubURL: "wss://eventsub.wss.twitch.tv/ws",
	}
}

func (c *Client) Discover(ctx context.Context) error {
	var response struct {
		Data []struct {
			ID          string `json:"id"`
			Login       string `json:"login"`
			DisplayName string `json:"display_name"`
		} `json:"data"`
	}
	if err := c.api(ctx, http.MethodGet, c.apiBase+"/users", nil, &response); err != nil {
		return err
	}
	if len(response.Data) == 0 {
		return errors.New("Twitch did not return the authenticated user")
	}
	c.userID = response.Data[0].ID
	c.username = response.Data[0].DisplayName
	if c.username == "" {
		c.username = response.Data[0].Login
	}
	return nil
}

func (c *Client) Username() string { return c.username }

func (c *Client) Identity() (userID, username string) {
	return c.userID, c.username
}

func (c *Client) MonitorStream(ctx context.Context, status func(chat.Status)) {
	check := func() {
		checkCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
		defer cancel()
		var response struct {
			Data []struct {
				ID string `json:"id"`
			} `json:"data"`
		}
		query := "?user_id=" + url.QueryEscape(c.userID)
		if err := c.api(checkCtx, http.MethodGet, c.apiBase+"/streams"+query, nil, &response); err != nil {
			return
		}
		status(chat.Status{
			Platform: chat.Twitch, Streaming: len(response.Data) > 0, StreamingKnown: true,
		})
	}
	check()
	ticker := time.NewTicker(time.Minute)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			check()
		}
	}
}

func (c *Client) SendMessage(text string) error {
	if c.userID == "" {
		return errors.New("Twitch identity has not been discovered")
	}
	if len([]rune(text)) > 500 {
		return errors.New("Twitch chat messages are limited to 500 characters")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	return c.api(ctx, http.MethodPost, c.apiBase+"/chat/messages", map[string]string{
		"broadcaster_id": c.userID,
		"sender_id":      c.userID,
		"message":        text,
	}, nil)
}

func (c *Client) Run(ctx context.Context, emit func(chat.Message), status func(chat.Status)) {
	delay := time.Second
	for ctx.Err() == nil {
		status(chat.Status{Platform: chat.Twitch, Text: "connecting", Online: false})
		err := c.runSession(ctx, emit, status)
		if ctx.Err() != nil {
			return
		}
		message := "reconnecting"
		detail := ""
		if err != nil {
			message = "Twitch chat reconnecting"
			detail = err.Error()
		}
		status(chat.Status{Platform: chat.Twitch, Text: message, ErrorDetail: detail, Online: false, Error: err != nil})
		select {
		case <-ctx.Done():
			return
		case <-time.After(retry.Jitter(delay)):
		}
		if delay < 30*time.Second {
			delay = min(delay*2, 30*time.Second)
		}
	}
}

func (c *Client) runSession(ctx context.Context, emit func(chat.Message), status func(chat.Status)) error {
	if c.userID == "" {
		return errors.New("Twitch identity unavailable")
	}
	accessToken, err := c.manager.AccessToken(ctx)
	if err != nil {
		return err
	}
	endpoint := c.eventSubURL
	transferred := false
	for {
		conn, _, err := websocket.DefaultDialer.DialContext(ctx, endpoint, nil)
		if err != nil {
			return err
		}
		stopClose := context.AfterFunc(ctx, func() { _ = conn.Close() })
		_ = conn.SetReadDeadline(time.Now().Add(20 * time.Second))
		_, data, err := conn.ReadMessage()
		if err != nil {
			stopClose()
			_ = conn.Close()
			if ctx.Err() != nil {
				return ctx.Err()
			}
			return err
		}
		var welcome envelope
		if err := json.Unmarshal(data, &welcome); err != nil {
			stopClose()
			_ = conn.Close()
			return fmt.Errorf("decode EventSub welcome: %w", err)
		}
		if welcome.Metadata.MessageType != "session_welcome" {
			stopClose()
			_ = conn.Close()
			return fmt.Errorf("expected EventSub welcome, got %s", welcome.Metadata.MessageType)
		}
		if !transferred {
			if sessionID := welcome.Payload.Session.ID; sessionID == "" {
				stopClose()
				_ = conn.Close()
				return errors.New("EventSub welcome had no session ID")
			} else if err := c.subscribe(ctx, accessToken, sessionID); err != nil {
				stopClose()
				_ = conn.Close()
				return err
			}
		}
		transferred = false
		status(chat.Status{Platform: chat.Twitch, Text: "connected", Online: true})
		keepalive := time.Duration(welcome.Payload.Session.KeepaliveTimeoutSeconds) * time.Second
		if keepalive < time.Second {
			keepalive = 10 * time.Second
		}
		reconnectURL := ""
		for {
			_ = conn.SetReadDeadline(time.Now().Add(keepalive + 2*time.Second))
			_, data, err = conn.ReadMessage()
			if err != nil {
				break
			}
			var message envelope
			if err := json.Unmarshal(data, &message); err != nil {
				continue
			}
			switch message.Metadata.MessageType {
			case "session_keepalive":
			case "session_reconnect":
				reconnectURL = message.Payload.Session.ReconnectURL
			case "revocation":
				stopClose()
				_ = conn.Close()
				return errors.New("EventSub subscription revoked; re-authorize Twitch")
			case "notification":
				if m, ok := parseMessage(message); ok {
					emit(m)
				}
			}
			if reconnectURL != "" {
				break
			}
		}
		stopClose()
		_ = conn.Close()
		if reconnectURL != "" {
			endpoint = reconnectURL
			transferred = true
			continue
		}
		if ctx.Err() != nil {
			return ctx.Err()
		}
		return err
	}
}

func (c *Client) subscribe(ctx context.Context, accessToken, sessionID string) error {
	body := map[string]any{
		"type": "channel.chat.message", "version": "1",
		"condition": map[string]string{"broadcaster_user_id": c.userID, "user_id": c.userID},
		"transport": map[string]string{"method": "websocket", "session_id": sessionID},
	}
	data, _ := json.Marshal(body)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.apiBase+"/eventsub/subscriptions", bytes.NewReader(data))
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+accessToken)
	req.Header.Set("Client-Id", c.clientID)
	req.Header.Set("Content-Type", "application/json")
	resp, err := c.http.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
		return fmt.Errorf("create EventSub subscription (%s): %s", resp.Status, strings.TrimSpace(string(body)))
	}
	return nil
}

type envelope struct {
	Metadata struct {
		MessageType string `json:"message_type"`
	} `json:"metadata"`
	Payload struct {
		Session struct {
			ID                      string `json:"id"`
			ReconnectURL            string `json:"reconnect_url"`
			KeepaliveTimeoutSeconds int    `json:"keepalive_timeout_seconds"`
		} `json:"session"`
		Event struct {
			MessageID            string    `json:"message_id"`
			MessageTimestamp     time.Time `json:"message_timestamp"`
			BroadcasterUserID    string    `json:"broadcaster_user_id"`
			ChatterUserID        string    `json:"chatter_user_id"`
			ChatterUserLogin     string    `json:"chatter_user_login"`
			ChatterUserName      string    `json:"chatter_user_name"`
			ChatterIsModerator   bool      `json:"chatter_is_moderator"`
			ChatterIsBroadcaster bool      `json:"chatter_is_broadcaster"`
			Badges               []struct {
				SetID string `json:"set_id"`
				ID    string `json:"id"`
			} `json:"badges"`
			Message struct {
				Text string `json:"text"`
			} `json:"message"`
		} `json:"event"`
	} `json:"payload"`
}

func parseMessage(e envelope) (chat.Message, bool) {
	event := e.Payload.Event
	if event.MessageID == "" || event.ChatterUserName == "" {
		return chat.Message{}, false
	}
	badges := make([]string, 0, len(event.Badges))
	for _, badge := range event.Badges {
		badges = append(badges, badge.SetID+":"+badge.ID)
	}
	at := event.MessageTimestamp
	if at.IsZero() {
		at = time.Now()
	}
	username := event.ChatterUserLogin
	if username == "" {
		username = event.ChatterUserName
	}
	return chat.Message{
		ID: event.MessageID, Platform: chat.Twitch, UserID: event.ChatterUserID,
		Username: username, DisplayName: event.ChatterUserName, Text: event.Message.Text, Badges: badges,
		Moderator: event.ChatterIsModerator, Broadcaster: event.ChatterIsBroadcaster || (event.ChatterUserID != "" && event.ChatterUserID == event.BroadcasterUserID),
		Self: event.ChatterIsBroadcaster || (event.ChatterUserID != "" && event.ChatterUserID == event.BroadcasterUserID), At: at,
	}, true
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
		body = bytes.NewReader(data)
	}
	req, err := http.NewRequestWithContext(ctx, method, endpoint, body)
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Client-Id", c.clientID)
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
		return fmt.Errorf("Twitch API (%s): %s", resp.Status, strings.TrimSpace(string(data)))
	}
	if output != nil {
		if err := json.NewDecoder(resp.Body).Decode(output); err != nil {
			return err
		}
	}
	return nil
}
