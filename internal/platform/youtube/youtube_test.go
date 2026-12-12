package youtube

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"tsubame/internal/auth"
	"tsubame/internal/chat"
)

type staticStore struct{}

func (staticStore) Get(string) (auth.TokenSet, error) {
	return auth.TokenSet{AccessToken: "test-access-token", Expiry: time.Now().Add(time.Hour)}, nil
}
func (staticStore) Put(string, auth.TokenSet) error { return nil }

func TestDiscoverFindsActiveBroadcastAndChannel(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer test-access-token" {
			t.Errorf("unexpected authorization header: %q", r.Header.Get("Authorization"))
		}
		switch r.URL.Path {
		case "/youtube/v3/liveBroadcasts":
			_, _ = fmt.Fprint(w, `{"items":[{"id":"broadcast-1","snippet":{"channelId":"owner-channel","liveChatId":"chat-1"},"status":{"lifeCycleStatus":"live"}}]}`)
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()

	manager := &auth.TokenManager{Platform: "youtube", Store: staticStore{}}
	client := New(manager)
	client.http = server.Client()
	client.baseURL = server.URL + "/youtube/v3"
	if err := client.Discover(context.Background()); err != nil {
		t.Fatal(err)
	}
	if client.chatID != "chat-1" || client.channelID != "owner-channel" {
		t.Fatalf("unexpected YouTube identity/discovery: chat=%q channel=%q", client.chatID, client.channelID)
	}
}

func TestDiscoverIdentityReadsAuthorizedChannel(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/youtube/v3/channels" || r.URL.Query().Get("mine") != "true" {
			http.NotFound(w, r)
			return
		}
		_, _ = fmt.Fprint(w, `{"items":[{"id":"UCowner123","snippet":{"customUrl":"@streamer"}}]}`)
	}))
	defer server.Close()
	client := New(&auth.TokenManager{Platform: "youtube", Store: staticStore{}})
	client.http = server.Client()
	client.baseURL = server.URL + "/youtube/v3"
	identity, err := client.DiscoverIdentity(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if identity.ChannelID != "UCowner123" || identity.Handle != "@streamer" || client.Identity() != identity {
		t.Fatalf("unexpected channel identity: returned=%#v cached=%#v", identity, client.Identity())
	}
}

func TestPublicDiscoveryUsesCachedChannelWithoutDataAPI(t *testing.T) {
	const videoID = "video123456"
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/channel/UCowner123/live":
			http.Redirect(w, r, "/watch?v="+videoID, http.StatusFound)
		case "/watch":
			_, _ = fmt.Fprintf(w, `<script>var ytInitialPlayerResponse = {"videoDetails":{"videoId":%q,"channelId":"UCowner123","isLiveContent":true},"microformat":{"playerMicroformatRenderer":{"liveBroadcastDetails":{"isLiveNow":true,"isUpcoming":false}}}};</script>`, videoID)
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()
	client := New(nil)
	client.http = server.Client()
	client.webBaseURL = server.URL
	client.SetIdentity("UCowner123", "@streamer")
	if err := client.DiscoverPublic(context.Background()); err != nil {
		t.Fatal(err)
	}
	if client.broadcast != videoID || client.channelID != "UCowner123" || client.chatID != "" {
		t.Fatalf("public discovery set unexpected IDs: video=%q channel=%q chat=%q", client.broadcast, client.channelID, client.chatID)
	}
}

func TestQuotaExhaustionFallsBackToPublicLiveDiscovery(t *testing.T) {
	const videoID = "video123456"
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/youtube/v3/liveBroadcasts":
			w.WriteHeader(http.StatusForbidden)
			_, _ = fmt.Fprint(w, `{"error":{"errors":[{"reason":"quotaExceeded"}]}}`)
		case "/channel/UCowner123/live":
			http.Redirect(w, r, "/watch?v="+videoID, http.StatusFound)
		case "/watch":
			_, _ = fmt.Fprintf(w, `<script>ytInitialPlayerResponse = {"videoDetails":{"videoId":%q,"channelId":"UCowner123"},"microformat":{"playerMicroformatRenderer":{"liveBroadcastDetails":{"isLiveNow":true}}}};</script>`, videoID)
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()
	client := New(&auth.TokenManager{Platform: "youtube", Store: staticStore{}})
	client.http = server.Client()
	client.baseURL = server.URL + "/youtube/v3"
	client.webBaseURL = server.URL
	client.SetIdentity("UCowner123", "@streamer")
	if err := client.discoverWithPublicFallback(context.Background()); err != nil {
		t.Fatal(err)
	}
	if client.broadcast != videoID || client.chatID != "" {
		t.Fatalf("quota fallback did not discover public stream: video=%q chat=%q", client.broadcast, client.chatID)
	}
}

func TestPublicDiscoveryReadsLivePageWithoutWatchRedirect(t *testing.T) {
	const videoID = "964I5AMNvlk"
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/@streamer/live" {
			http.NotFound(w, r)
			return
		}
		_, _ = fmt.Fprintf(w, `<link rel="canonical" href="https://www.youtube.com/watch?v=%s"><script>var ytInitialPlayerResponse = {"videoDetails":{"videoId":%q,"channelId":"UCowner123"},"microformat":{"playerMicroformatRenderer":{"liveBroadcastDetails":{"isLiveNow":true}}}};</script>`, videoID, videoID)
	}))
	defer server.Close()
	client := New(nil)
	client.http = server.Client()
	client.webBaseURL = server.URL
	client.SetIdentity("", "@streamer")
	if err := client.DiscoverPublic(context.Background()); err != nil {
		t.Fatal(err)
	}
	if client.broadcast != videoID {
		t.Fatalf("discovered video = %q, want %q", client.broadcast, videoID)
	}
}

func TestPublicDiscoveryFetchesWatchPageWhenLivePageLacksPlayerState(t *testing.T) {
	const videoID = "964I5AMNvlk"
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/channel/UCowner123/live":
			_, _ = fmt.Fprintf(w, `<link rel="canonical" href="https://www.youtube.com/watch?v=%s">`, videoID)
		case "/watch":
			if r.URL.Query().Get("v") != videoID {
				t.Errorf("watch request for %q, want %q", r.URL.Query().Get("v"), videoID)
			}
			_, _ = fmt.Fprintf(w, `<script>ytInitialPlayerResponse = {"videoDetails":{"videoId":%q,"channelId":"UCowner123"},"microformat":{"playerMicroformatRenderer":{"liveBroadcastDetails":{"isLiveNow":true}}}};</script>`, videoID)
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()
	client := New(nil)
	client.http = server.Client()
	client.webBaseURL = server.URL
	client.channelID = "UCowner123"
	if err := client.DiscoverPublic(context.Background()); err != nil {
		t.Fatal(err)
	}
	if client.broadcast != videoID {
		t.Fatalf("discovered video = %q, want %q", client.broadcast, videoID)
	}
}

func TestPublicDiscoveryRejectsNonLiveAndWrongChannelVideos(t *testing.T) {
	tests := []struct {
		name string
		body string
	}{
		{
			name: "offline video",
			body: `{"videoDetails":{"videoId":"video123456","channelId":"UCowner123"},"microformat":{"playerMicroformatRenderer":{"liveBroadcastDetails":{"isLiveNow":false}}}}`,
		},
		{
			name: "different channel",
			body: `{"videoDetails":{"videoId":"video123456","channelId":"UCother123"},"microformat":{"playerMicroformatRenderer":{"liveBroadcastDetails":{"isLiveNow":true}}}}`,
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path == "/channel/UCowner123/live" {
					http.Redirect(w, r, "/watch?v=video123456", http.StatusFound)
					return
				}
				_, _ = fmt.Fprintf(w, `<script>ytInitialPlayerResponse = %s;</script>`, test.body)
			}))
			defer server.Close()
			client := New(nil)
			client.http = server.Client()
			client.webBaseURL = server.URL
			client.channelID = "UCowner123"
			if err := client.DiscoverPublic(context.Background()); err == nil {
				t.Fatal("expected non-live or wrong-channel page to be rejected")
			}
			if client.broadcast != "" {
				t.Fatalf("rejected video was cached as current: %q", client.broadcast)
			}
		})
	}
}

func TestStreamListSkipsInitialHistoryAndContinuesFromPageToken(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/youtube/v3/liveChat/messages/stream" {
			http.NotFound(w, r)
			return
		}
		if r.URL.Query().Get("pageToken") != "" {
			t.Errorf("first stream request had unexpected page token %q", r.URL.Query().Get("pageToken"))
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = fmt.Fprint(w, `{"nextPageToken":"cursor-1","items":[{"id":"old","snippet":{"type":"textMessageEvent","displayMessage":"old history"},"authorDetails":{"channelId":"viewer","displayName":"Viewer"}}]}`+"\n")
		_, _ = fmt.Fprint(w, `{"nextPageToken":"cursor-2","items":[{"id":"new","snippet":{"type":"textMessageEvent","displayMessage":"new message","publishedAt":"2026-01-02T03:04:07Z"},"authorDetails":{"channelId":"owner-channel","displayName":"Streamer","isChatOwner":true}}]}`+"\n")
	}))
	defer server.Close()

	client := New(&auth.TokenManager{Platform: "youtube", Store: staticStore{}})
	client.http = server.Client()
	client.liveBaseURL = server.URL + "/youtube/v3"
	client.chatID = "chat-1"
	client.channelID = "owner-channel"
	client.skipBacklog = true
	var messages []chat.Message
	if err := client.streamList(context.Background(), func(message chat.Message) { messages = append(messages, message) }); err != nil {
		t.Fatal(err)
	}
	if len(messages) != 1 || messages[0].ID != "new" || messages[0].Text != "new message" || !messages[0].Self {
		t.Fatalf("stream returned unexpected messages: %#v", messages)
	}
	if client.pageToken != "cursor-2" || client.skipBacklog {
		t.Fatalf("stream cursor/backlog state is wrong: page=%q skip=%v", client.pageToken, client.skipBacklog)
	}
}

func TestInnerTubePublicReaderSkipsHistoryAndContinuesAtLiveEdge(t *testing.T) {
	requests := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet && r.URL.Path == "/live_chat" {
			_, _ = fmt.Fprint(w, `<script>ytcfg.set({"INNERTUBE_API_KEY":"test-key","INNERTUBE_CLIENT_VERSION":"2.20261201.00.00","VISITOR_DATA":"visitor"});</script><script>var ytInitialData={"liveChatRenderer":{"continuations":[{"timedContinuationData":{"continuation":"initial","timeoutMs":250}}]}};</script>`)
			return
		}
		if r.Method != http.MethodPost || r.URL.Path != "/youtubei/v1/live_chat/get_live_chat" {
			http.NotFound(w, r)
			return
		}
		if r.URL.Query().Get("key") != "test-key" {
			t.Errorf("unexpected InnerTube API key")
		}
		var request struct {
			Continuation string `json:"continuation"`
			Context      struct {
				Client struct {
					ClientName    string `json:"clientName"`
					ClientVersion string `json:"clientVersion"`
					VisitorData   string `json:"visitorData"`
				} `json:"client"`
			} `json:"context"`
		}
		if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
			t.Errorf("decode InnerTube request: %v", err)
		}
		if request.Context.Client.ClientName != "WEB" || request.Context.Client.VisitorData != "visitor" {
			t.Errorf("unexpected InnerTube client context: %#v", request.Context.Client)
		}
		requests++
		w.Header().Set("Content-Type", "application/json")
		if requests == 1 {
			if request.Continuation != "initial" {
				t.Errorf("initial continuation = %q", request.Continuation)
			}
			_, _ = fmt.Fprint(w, `{"continuationContents":{"liveChatContinuation":{"actions":[{"addChatItemAction":{"item":{"liveChatTextMessageRenderer":{"id":"old","message":{"simpleText":"old history"},"authorName":{"simpleText":"Earlier Viewer"},"authorExternalChannelId":"viewer-id"}}}}],"continuations":[{"timedContinuationData":{"continuation":"cursor-live","timeoutMs":250}}]}}}`)
			return
		}
		if request.Continuation != "cursor-live" {
			t.Errorf("next continuation = %q, want cursor-live", request.Continuation)
		}
		_, _ = fmt.Fprint(w, `{"continuationContents":{"liveChatContinuation":{"actions":[{"addChatItemAction":{"item":{"liveChatTextMessageRenderer":{"id":"new","message":{"runs":[{"text":"new live message"}]},"authorName":{"simpleText":"Streamer"},"authorExternalChannelId":"owner-channel","timestampUsec":"1765307047000000"}}}}],"continuations":[{"timedContinuationData":{"continuation":"cursor-next","timeoutMs":250}}]}}}`)
	}))
	defer server.Close()

	client := New(nil)
	client.http = server.Client()
	client.webBaseURL = server.URL
	client.innerTubeAPIBase = server.URL + "/youtubei/v1"
	client.broadcast = "video-1"
	client.channelID = "owner-channel"
	client.chatID = "chat-1"
	client.skipBacklog = true
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	var messages []chat.Message
	err := client.streamInnerTube(ctx, func(message chat.Message) {
		messages = append(messages, message)
		cancel()
	})
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("stream ended with %v, want context cancellation", err)
	}
	if len(messages) != 1 || messages[0].ID != "new" || messages[0].Text != "new live message" || !messages[0].Self {
		t.Fatalf("InnerTube emitted unexpected messages: %#v", messages)
	}
	if requests != 2 {
		t.Fatalf("InnerTube made %d requests, want 2", requests)
	}
}

func TestInnerTubeRequiresOfficialAPIForAuthenticatedChat(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = fmt.Fprint(w, `{"playabilityStatus":{"status":"LOGIN_REQUIRED"}}`)
	}))
	defer server.Close()
	client := New(nil)
	client.http = server.Client()
	client.webBaseURL = server.URL
	client.broadcast = "video-1"
	_, err := client.loadInnerTubeSession(context.Background())
	if !errors.Is(err, errInnerTubeRequiresAPI) {
		t.Fatalf("got %v, want official API fallback classification", err)
	}
}

func TestInnerTubePublicReaderSkipsHistoryAndContinuesLive(t *testing.T) {
	var requests int
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet && r.URL.Path == "/live_chat" {
			_, _ = fmt.Fprint(w, `<script>ytcfg.set({"INNERTUBE_API_KEY":"test-key","INNERTUBE_CLIENT_VERSION":"2.20261201.00.00","VISITOR_DATA":"visitor"});</script><script>var ytInitialData={"liveChatRenderer":{"continuations":[{"timedContinuationData":{"continuation":"initial","timeoutMs":1}}]}};</script>`)
			return
		}
		if r.Method != http.MethodPost || r.URL.Path != "/youtubei/v1/live_chat/get_live_chat" {
			http.NotFound(w, r)
			return
		}
		if r.URL.Query().Get("key") != "test-key" {
			t.Errorf("unexpected InnerTube API key")
		}
		var request struct {
			Continuation string `json:"continuation"`
			Context      struct {
				Client struct {
					ClientName    string `json:"clientName"`
					ClientVersion string `json:"clientVersion"`
					VisitorData   string `json:"visitorData"`
				} `json:"client"`
			} `json:"context"`
		}
		if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
			t.Errorf("decode InnerTube request: %v", err)
		}
		if request.Context.Client.ClientName != "WEB" || request.Context.Client.VisitorData != "visitor" {
			t.Errorf("unexpected InnerTube client context: %#v", request.Context.Client)
		}
		requests++
		w.Header().Set("Content-Type", "application/json")
		if requests == 1 {
			if request.Continuation != "initial" {
				t.Errorf("initial continuation = %q", request.Continuation)
			}
			_, _ = fmt.Fprint(w, `{"continuationContents":{"liveChatContinuation":{"actions":[{"addChatItemAction":{"item":{"liveChatTextMessageRenderer":{"id":"old","message":{"simpleText":"old history"},"authorName":{"simpleText":"Earlier Viewer"},"authorExternalChannelId":"viewer-id"}}}}],"continuations":[{"timedContinuationData":{"continuation":"cursor-live","timeoutMs":1}}]}}}`)
			return
		}
		if request.Continuation != "cursor-live" {
			t.Errorf("reconnect continuation = %q, want cursor-live", request.Continuation)
		}
		_, _ = fmt.Fprint(w, `{"continuationContents":{"liveChatContinuation":{"actions":[{"addChatItemAction":{"item":{"liveChatTextMessageRenderer":{"id":"new","message":{"runs":[{"text":"new live message"}]},"authorName":{"simpleText":"Streamer"},"authorExternalChannelId":"owner-channel","timestampUsec":"1765307047000000"}}}}],"continuations":[{"timedContinuationData":{"continuation":"cursor-next","timeoutMs":1000}}]}}}`)
	}))
	defer server.Close()

	client := New(nil)
	client.http = server.Client()
	client.webBaseURL = server.URL
	client.innerTubeAPIBase = server.URL + "/youtubei/v1"
	client.broadcast = "video-1"
	client.channelID = "owner-channel"
	client.chatID = "chat-1"
	client.skipBacklog = true
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	var got []chat.Message
	err := client.streamInnerTube(ctx, func(message chat.Message) {
		got = append(got, message)
		cancel()
	})
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("stream ended with %v, want context cancellation", err)
	}
	if len(got) != 1 || got[0].ID != "new" || got[0].Text != "new live message" || !got[0].Self {
		t.Fatalf("InnerTube emitted unexpected messages: %#v", got)
	}
	if requests != 2 {
		t.Fatalf("InnerTube made %d requests, want 2", requests)
	}
}
