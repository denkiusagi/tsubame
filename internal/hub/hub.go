package hub

import (
	"errors"
	"fmt"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"tsubame/internal/chat"
)

var ErrNotConnected = errors.New("platform is not connected")

type Hub struct {
	mu       sync.RWMutex
	capacity int
	messages []chat.Message
	statuses map[chat.Platform]chat.Status
	senders  map[chat.Platform]chat.Sender
	appError string
	clients  map[chan chat.Message]struct{}
	nextEcho atomic.Uint64
}

func New(capacity int) *Hub {
	if capacity < 1 {
		capacity = 2000
	}
	return &Hub{
		capacity: capacity,
		statuses: make(map[chat.Platform]chat.Status),
		senders:  make(map[chat.Platform]chat.Sender),
		clients:  make(map[chan chat.Message]struct{}),
	}
}

func (h *Hub) Publish(m chat.Message) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if m.At.IsZero() {
		m.At = time.Now()
	}
	if chat.IsPrivileged(m) {
		m.Highlighted = true
	}
	if !m.LocalEcho && m.Self {
		for i := len(h.messages) - 1; i >= 0; i-- {
			previous := h.messages[i]
			if !previous.LocalEcho || !containsPlatform(previous.TargetPlatforms, m.Platform) || previous.Text != m.Text {
				continue
			}
			age := m.At.Sub(previous.At)
			if age < 0 {
				age = -age
			}
			if age > 2*time.Minute {
				continue
			}
			previous.Confirmed = true
			previous.ConfirmedPlatforms = addPlatform(previous.ConfirmedPlatforms, m.Platform)
			previous.FailedPlatforms = removePlatform(previous.FailedPlatforms, m.Platform)
			if previous.PlatformIDs == nil {
				previous.PlatformIDs = make(map[chat.Platform]string)
			}
			previous.PlatformIDs[m.Platform] = m.ID
			h.messages[i] = previous
			h.broadcastLocked(previous)
			return
		}
	}
	h.appendLocked(m)
	h.broadcastLocked(m)
}

func containsPlatform(platforms []chat.Platform, platform chat.Platform) bool {
	for _, candidate := range platforms {
		if candidate == platform {
			return true
		}
	}
	return false
}

func addPlatform(platforms []chat.Platform, platform chat.Platform) []chat.Platform {
	if containsPlatform(platforms, platform) {
		return platforms
	}
	return append(platforms, platform)
}

func removePlatform(platforms []chat.Platform, platform chat.Platform) []chat.Platform {
	for i, candidate := range platforms {
		if candidate == platform {
			return append(platforms[:i], platforms[i+1:]...)
		}
	}
	return platforms
}

func (h *Hub) appendLocked(m chat.Message) {
	if len(h.messages) == h.capacity {
		copy(h.messages, h.messages[1:])
		h.messages[len(h.messages)-1] = m
		return
	}
	h.messages = append(h.messages, m)
}

func (h *Hub) broadcastLocked(m chat.Message) {
	for client := range h.clients {
		select {
		case client <- m:
		default:
			// A slow consumer should not stall either chat connection.
			select {
			case <-client:
			default:
			}
			select {
			case client <- m:
			default:
			}
		}
	}
}

func (h *Hub) History() []chat.Message {
	h.mu.RLock()
	defer h.mu.RUnlock()
	return append([]chat.Message(nil), h.messages...)
}

func (h *Hub) Subscribe() (<-chan chat.Message, func()) {
	updates, _, cancel := h.SubscribeWithHistory()
	return updates, cancel
}

func (h *Hub) SubscribeWithHistory() (<-chan chat.Message, []chat.Message, func()) {
	c := make(chan chat.Message, 32)
	h.mu.Lock()
	h.clients[c] = struct{}{}
	history := append([]chat.Message(nil), h.messages...)
	h.mu.Unlock()
	return c, history, func() {
		h.mu.Lock()
		delete(h.clients, c)
		close(c)
		h.mu.Unlock()
	}
}

func (h *Hub) SetStatus(status chat.Status) {
	h.mu.Lock()
	if previous, ok := h.statuses[status.Platform]; ok {
		if status.Text == "" {
			status.Text = previous.Text
			status.ErrorDetail = previous.ErrorDetail
			status.Online = previous.Online
			status.SendError = previous.SendError
			status.Error = previous.Error
		}
		if !status.StreamingKnown {
			status.Streaming = previous.Streaming
			status.StreamingKnown = previous.StreamingKnown
		}
		if !status.QuotaKnown {
			status.QuotaExceeded = previous.QuotaExceeded
			status.QuotaKnown = previous.QuotaKnown
			if previous.QuotaExceeded {
				if status.ErrorDetail == "" {
					status.ErrorDetail = previous.ErrorDetail
				}
				status.Error = true
			}
		}
		if !status.AuthKnown {
			status.Authenticated = previous.Authenticated
			status.AuthKnown = previous.AuthKnown
		}
	}
	h.statuses[status.Platform] = status
	h.mu.Unlock()
}

func (h *Hub) SetQuotaExceeded(platform chat.Platform, exceeded bool) {
	h.mu.Lock()
	status := h.statuses[platform]
	status.Platform = platform
	status.QuotaExceeded = exceeded
	status.QuotaKnown = true
	if !exceeded && (chat.IsQuotaExceeded(status.ErrorDetail) || chat.IsQuotaExceeded(status.Text)) {
		status.Error = false
		status.ErrorDetail = ""
		status.Text = ""
	}
	h.statuses[platform] = status
	h.mu.Unlock()
}

func (h *Hub) SetSendError(platform chat.Platform, detail string) {
	h.mu.Lock()
	status := h.statuses[platform]
	status.Platform = platform
	status.SendError = true
	status.Error = true
	status.ErrorDetail = detail
	h.statuses[platform] = status
	h.mu.Unlock()
}

func (h *Hub) ClearSendError(platform chat.Platform) {
	h.mu.Lock()
	status := h.statuses[platform]
	if status.SendError {
		status.SendError = false
		status.Error = false
		status.ErrorDetail = ""
		h.statuses[platform] = status
	}
	h.mu.Unlock()
}

func (h *Hub) SetAppError(message string) {
	h.mu.Lock()
	h.appError = message
	h.mu.Unlock()
}

func (h *Hub) AppError() string {
	h.mu.RLock()
	defer h.mu.RUnlock()
	return h.appError
}

func (h *Hub) Statuses() []chat.Status {
	h.mu.RLock()
	defer h.mu.RUnlock()
	result := make([]chat.Status, 0, len(h.statuses))
	for _, platform := range []chat.Platform{chat.Twitch, chat.YouTube} {
		if status, ok := h.statuses[platform]; ok {
			result = append(result, status)
		}
	}
	return result
}

func (h *Hub) SetSender(platform chat.Platform, sender chat.Sender) {
	h.mu.Lock()
	h.senders[platform] = sender
	h.mu.Unlock()
}

func (h *Hub) RemoveSender(platform chat.Platform) {
	h.mu.Lock()
	delete(h.senders, platform)
	h.mu.Unlock()
}

func (h *Hub) HasSender(platform chat.Platform) bool {
	h.mu.RLock()
	defer h.mu.RUnlock()
	return h.senders[platform] != nil
}

func (h *Hub) HasAnySender() bool {
	h.mu.RLock()
	defer h.mu.RUnlock()
	return len(h.senders) > 0
}

func (h *Hub) Send(target chat.Platform, text string) map[chat.Platform]error {
	text = strings.TrimSpace(text)
	result := make(map[chat.Platform]error)
	if text == "" {
		return result
	}
	targets := []chat.Platform{target}
	if target == "all" {
		targets = []chat.Platform{chat.Twitch, chat.YouTube}
	}
	h.mu.RLock()
	senders := make(map[chat.Platform]chat.Sender, len(targets))
	for _, platform := range targets {
		if sender := h.senders[platform]; sender != nil {
			senders[platform] = sender
		}
	}
	h.mu.RUnlock()
	localID := fmt.Sprintf("local-%d", h.nextEcho.Add(1))
	echoPlatform := target
	if target == "all" {
		echoPlatform = "all"
	}
	h.Publish(chat.Message{
		LocalID: localID, Platform: echoPlatform, TargetPlatforms: targets,
		Username: "You", DisplayName: "You", Text: text, LocalEcho: true, Self: true, At: time.Now(),
	})
	type sendResult struct {
		platform chat.Platform
		err      error
	}
	results := make(chan sendResult, len(senders))
	for _, platform := range targets {
		sender := senders[platform]
		if sender == nil {
			result[platform] = ErrNotConnected
			continue
		}
		go func(platform chat.Platform, sender chat.Sender) {
			results <- sendResult{platform: platform, err: sender.SendMessage(text)}
		}(platform, sender)
	}
	for range len(senders) {
		resultValue := <-results
		result[resultValue.platform] = resultValue.err
	}
	h.updateEcho(localID, result)
	return result
}

func (h *Hub) updateEcho(localID string, results map[chat.Platform]error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	for i := len(h.messages) - 1; i >= 0; i-- {
		if h.messages[i].LocalID != localID || !h.messages[i].LocalEcho {
			continue
		}
		message := h.messages[i]
		message.FailedPlatforms = nil
		for _, platform := range message.TargetPlatforms {
			if results[platform] != nil && !containsPlatform(message.ConfirmedPlatforms, platform) {
				message.FailedPlatforms = append(message.FailedPlatforms, platform)
			}
		}
		h.messages[i] = message
		h.broadcastLocked(message)
		return
	}
}
