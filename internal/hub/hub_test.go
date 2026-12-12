package hub

import (
	"errors"
	"testing"
	"time"

	"tsubame/internal/chat"
)

type testSender struct{ err error }

func (s testSender) SendMessage(string) error { return s.err }

type blockingSender struct {
	started chan struct{}
	release chan struct{}
	err     error
}

func (s blockingSender) SendMessage(string) error {
	close(s.started)
	<-s.release
	return s.err
}

func TestPrivilegedBadgesMarkMessagesForInvertedNameStyle(t *testing.T) {
	h := New(10)
	h.Publish(chat.Message{ID: "mod", Username: "mod", Badges: []string{"moderator:1"}})
	h.Publish(chat.Message{ID: "vip", Username: "vip", Badges: []string{"vip:1"}})
	h.Publish(chat.Message{ID: "member", Username: "member", Badges: []string{"Member (1 year)"}})
	h.Publish(chat.Message{ID: "viewer", Username: "viewer"})
	history := h.History()
	if len(history) != 4 || !history[0].Highlighted || !history[1].Highlighted || !history[2].Highlighted || history[3].Highlighted {
		t.Fatalf("unexpected privilege highlighting: %#v", history)
	}
}

func TestHistoryIsBoundedAndOrdered(t *testing.T) {
	h := New(2)
	h.Publish(chat.Message{ID: "1"})
	h.Publish(chat.Message{ID: "2"})
	h.Publish(chat.Message{ID: "3"})
	history := h.History()
	if len(history) != 2 || history[0].ID != "2" || history[1].ID != "3" {
		t.Fatalf("unexpected bounded history: %#v", history)
	}
}

func TestStatusUpdatesPreserveStreamingAndQuotaState(t *testing.T) {
	h := New(1)
	h.SetStatus(chat.Status{
		Platform: chat.YouTube, Text: "connected", Online: true,
		Authenticated: true, AuthKnown: true,
		Streaming: true, StreamingKnown: true, QuotaExceeded: true, QuotaKnown: true,
	})
	h.SetStatus(chat.Status{Platform: chat.YouTube, Streaming: false, StreamingKnown: true})
	status := h.Statuses()[0]
	if !status.Online || status.Authenticated != true || !status.AuthKnown || status.Streaming || !status.QuotaExceeded || status.Text != "connected" {
		t.Fatalf("partial status update lost existing state: %#v", status)
	}
	h.SetStatus(chat.Status{Platform: chat.YouTube, Text: "reader reconnecting", Online: false})
	status = h.Statuses()[0]
	if status.Online || status.Streaming || !status.QuotaExceeded || status.Text != "reader reconnecting" {
		t.Fatalf("connection status update lost stream/quota state: %#v", status)
	}
}

func TestSendAllContinuesAfterPlatformFailure(t *testing.T) {
	h := New(5)
	failure := errors.New("twitch unavailable")
	h.SetSender(chat.Twitch, testSender{err: failure})
	h.SetSender(chat.YouTube, testSender{})
	result := h.Send("all", "hello")
	if !errors.Is(result[chat.Twitch], failure) {
		t.Fatalf("expected Twitch error, got %v", result[chat.Twitch])
	}
	if err, ok := result[chat.YouTube]; !ok || err != nil {
		t.Fatalf("YouTube send did not continue: %#v", result)
	}
}

func TestSlowSubscriberDoesNotBlockPublisher(t *testing.T) {
	h := New(10)
	_, cancel := h.Subscribe()
	defer cancel()
	for i := 0; i < 100; i++ {
		h.Publish(chat.Message{ID: "message"})
	}
}

func TestSendPublishesOptimisticEchoAndReconcilesPlatformMessage(t *testing.T) {
	h := New(10)
	sender := blockingSender{started: make(chan struct{}), release: make(chan struct{})}
	h.SetSender(chat.Twitch, sender)
	updates, cancel := h.Subscribe()
	defer cancel()
	result := make(chan map[chat.Platform]error, 1)
	go func() { result <- h.Send(chat.Twitch, "hello") }()

	echo := <-updates
	if !echo.LocalEcho || echo.Username != "You" || echo.Text != "hello" || len(echo.TargetPlatforms) != 1 {
		t.Fatalf("unexpected optimistic echo: %#v", echo)
	}
	<-sender.started
	close(sender.release)
	if err := (<-result)[chat.Twitch]; err != nil {
		t.Fatalf("send failed: %v", err)
	}
	updated := <-updates
	if updated.LocalID != echo.LocalID || len(updated.FailedPlatforms) != 0 {
		t.Fatalf("successful send echo has failure markers: %#v", updated)
	}

	h.Publish(chat.Message{
		ID: "platform-message-id", Platform: chat.Twitch, Username: "Streamer",
		Text: "hello", Broadcaster: true, Self: true, At: time.Now(),
	})
	confirmed := <-updates
	if !confirmed.LocalEcho || !confirmed.Confirmed || confirmed.LocalID != echo.LocalID || confirmed.PlatformIDs[chat.Twitch] != "platform-message-id" {
		t.Fatalf("server message did not reconcile with local echo: %#v", confirmed)
	}
	if history := h.History(); len(history) != 1 || history[0].LocalID != echo.LocalID {
		t.Fatalf("history contains a duplicate echo: %#v", history)
	}
}

func TestSendAllReportsMissingPlatformAndMarksItsEchoFailed(t *testing.T) {
	h := New(10)
	h.SetSender(chat.Twitch, testSender{})
	result := h.Send("all", "hello")
	if err := result[chat.YouTube]; !errors.Is(err, ErrNotConnected) {
		t.Fatalf("missing YouTube connection was not reported: %v", err)
	}
	history := h.History()
	if len(history) != 1 || !history[0].LocalEcho || len(history[0].FailedPlatforms) != 1 || history[0].FailedPlatforms[0] != chat.YouTube {
		t.Fatalf("missing platform was not recorded on the combined echo: %#v", history)
	}
}
