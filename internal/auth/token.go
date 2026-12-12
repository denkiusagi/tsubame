package auth

import (
	"context"
	"fmt"
	"net/url"
	"sync"
	"time"
)

type TokenManager struct {
	Platform     string
	ClientID     string
	ClientSecret string
	Store        Store
	mu           sync.Mutex
}

func (m *TokenManager) AccessToken(ctx context.Context) (string, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	token, err := m.Store.Get(m.Platform)
	if err != nil {
		return "", fmt.Errorf("no %s authorization found; run `tsubame auth %s`: %w", m.Platform, m.Platform, err)
	}
	if token.Expiry.IsZero() || time.Until(token.Expiry) > 2*time.Minute {
		return token.AccessToken, nil
	}
	if token.RefreshToken == "" {
		return "", fmt.Errorf("%s access token expired; run `tsubame auth %s` again", m.Platform, m.Platform)
	}
	endpoint := "https://id.twitch.tv/oauth2/token"
	form := url.Values{"client_id": {m.ClientID}, "refresh_token": {token.RefreshToken}, "grant_type": {"refresh_token"}}
	if m.Platform == "youtube" {
		endpoint = "https://oauth2.googleapis.com/token"
		form.Set("client_secret", m.ClientSecret)
	}
	refreshed, err := requestToken(ctx, endpoint, form)
	if err != nil {
		return "", fmt.Errorf("refresh %s token: %w", m.Platform, err)
	}
	if refreshed.RefreshToken == "" {
		refreshed.RefreshToken = token.RefreshToken
	}
	if err := m.Store.Put(m.Platform, refreshed); err != nil {
		return "", fmt.Errorf("save refreshed %s token: %w", m.Platform, err)
	}
	return refreshed.AccessToken, nil
}
