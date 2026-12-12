package chat

import (
	"strings"
	"time"
)

type Platform string

const (
	Twitch  Platform = "twitch"
	YouTube Platform = "youtube"
)

type Message struct {
	ID                 string              `json:"id"`
	LocalID            string              `json:"local_id,omitempty"`
	Platform           Platform            `json:"platform"`
	TargetPlatforms    []Platform          `json:"target_platforms,omitempty"`
	ConfirmedPlatforms []Platform          `json:"confirmed_platforms,omitempty"`
	FailedPlatforms    []Platform          `json:"failed_platforms,omitempty"`
	PlatformIDs        map[Platform]string `json:"platform_ids,omitempty"`
	UserID             string              `json:"user_id,omitempty"`
	Username           string              `json:"username"`
	DisplayName        string              `json:"display_name,omitempty"`
	Text               string              `json:"text"`
	Badges             []string            `json:"badges,omitempty"`
	Moderator          bool                `json:"moderator,omitempty"`
	Broadcaster        bool                `json:"broadcaster,omitempty"`
	Self               bool                `json:"self,omitempty"`
	Highlighted        bool                `json:"highlighted,omitempty"`
	LocalEcho          bool                `json:"local_echo,omitempty"`
	Confirmed          bool                `json:"confirmed,omitempty"`
	At                 time.Time           `json:"at"`
}

type Status struct {
	Platform       Platform
	Text           string
	ErrorDetail    string
	Authenticated  bool
	AuthKnown      bool
	Online         bool
	Streaming      bool
	StreamingKnown bool
	QuotaExceeded  bool
	QuotaKnown     bool
	SendError      bool
	Error          bool
}

type Sender interface {
	SendMessage(text string) error
}

func IsPrivileged(message Message) bool {
	if message.Self || message.LocalEcho {
		return false
	}
	if message.Moderator || message.Broadcaster {
		return true
	}
	for _, badge := range message.Badges {
		badge = strings.ToLower(badge)
		for _, marker := range []string{"moderator", "vip", "member", "owner", "broadcaster", "subscriber", "founder", "sponsorship"} {
			if strings.Contains(badge, marker) {
				return true
			}
		}
	}
	return false
}

func IsQuotaExceeded(text string) bool {
	text = strings.ToLower(text)
	return strings.Contains(text, "quotaexceeded") ||
		strings.Contains(text, "quota exceeded") ||
		strings.Contains(text, "dailylimitexceeded") ||
		strings.Contains(text, "daily limit exceeded")
}
