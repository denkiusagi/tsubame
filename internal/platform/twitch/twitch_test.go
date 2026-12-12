package twitch

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/gorilla/websocket"
	"tsubame/internal/auth"
	"tsubame/internal/chat"
)

type testStore struct{}

func (testStore) Get(string) (auth.TokenSet, error) {
	return auth.TokenSet{AccessToken: "test-token", Expiry: time.Now().Add(time.Hour)}, nil
}
func (testStore) Put(string, auth.TokenSet) error { return nil }

func TestParseEventSubChatMessage(t *testing.T) {
	var message envelope
	data := []byte(`{"metadata":{"message_type":"notification"},"payload":{"event":{"message_id":"m-1","broadcaster_user_id":"owner","chatter_user_id":"owner","chatter_user_name":"Streamer","badges":[{"set_id":"broadcaster","id":"1"}],"message":{"text":"hello chat"}}}}`)
	if err := json.Unmarshal(data, &message); err != nil {
		t.Fatal(err)
	}
	got, ok := parseMessage(message)
	if !ok {
		t.Fatal("expected a normalized message")
	}
	if got.ID != "m-1" || got.Platform != chat.Twitch || got.Username != "Streamer" || got.Text != "hello chat" || !got.Broadcaster || !got.Self {
		t.Fatalf("unexpected normalized message: %#v", got)
	}
	if len(got.Badges) != 1 || got.Badges[0] != "broadcaster:1" {
		t.Fatalf("badges were not normalized: %#v", got.Badges)
	}
}

func TestEventSubWelcomeSubscribesAndEmits(t *testing.T) {
	subscribed := make(chan map[string]any, 1)
	var upgrader = websocket.Upgrader{CheckOrigin: func(*http.Request) bool { return true }}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/helix/eventsub/subscriptions" {
			defer r.Body.Close()
			var request map[string]any
			if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
				t.Errorf("decode subscription request: %v", err)
			}
			subscribed <- request
			w.WriteHeader(http.StatusAccepted)
			return
		}
		conn, err := upgrader.Upgrade(w, r, nil)
		if err != nil {
			t.Errorf("upgrade websocket: %v", err)
			return
		}
		defer conn.Close()
		welcome := `{"metadata":{"message_type":"session_welcome"},"payload":{"session":{"id":"session-1","keepalive_timeout_seconds":10}}}`
		if err := conn.WriteMessage(websocket.TextMessage, []byte(welcome)); err != nil {
			return
		}
		notification := `{"metadata":{"message_type":"notification"},"payload":{"event":{"message_id":"msg-1","broadcaster_user_id":"owner","chatter_user_id":"viewer","chatter_user_name":"Viewer","message":{"text":"hello"}}}}`
		_ = conn.WriteMessage(websocket.TextMessage, []byte(notification))
		_, _, _ = conn.ReadMessage()
	}))
	defer server.Close()

	manager := &auth.TokenManager{Platform: "twitch", Store: testStore{}}
	client := New("client-id", manager)
	client.http = server.Client()
	client.apiBase = server.URL + "/helix"
	client.eventSubURL = "ws" + strings.TrimPrefix(server.URL, "http") + "/ws"
	client.userID = "owner"
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	got := make(chan chat.Message, 1)
	err := client.runSession(ctx, func(message chat.Message) {
		got <- message
		cancel()
	}, func(chat.Status) {})
	if err == nil {
		t.Fatal("expected cancellation to end the session")
	}
	select {
	case message := <-got:
		if message.ID != "msg-1" || message.Username != "Viewer" || message.Text != "hello" || message.Self {
			t.Fatalf("unexpected EventSub message: %#v", message)
		}
	case <-time.After(time.Second):
		t.Fatal("EventSub message was not emitted")
	}
	select {
	case request := <-subscribed:
		condition := request["condition"].(map[string]any)
		if condition["broadcaster_user_id"] != "owner" || condition["user_id"] != "owner" {
			t.Fatalf("unexpected subscription condition: %#v", condition)
		}
		transport := request["transport"].(map[string]any)
		if transport["session_id"] != "session-1" {
			t.Fatalf("unexpected transport: %#v", transport)
		}
	case <-time.After(time.Second):
		t.Fatal("EventSub subscription was not created")
	}
}
