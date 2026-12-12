package auth

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"
)

type oauthTestStore struct{ token TokenSet }

func (s *oauthTestStore) Get(string) (TokenSet, error) { return s.token, nil }
func (s *oauthTestStore) Put(_ string, token TokenSet) error {
	s.token = token
	return nil
}

func TestTwitchPKCEBrowserCallbackStoresToken(t *testing.T) {
	challengeFromBrowser := make(chan string, 1)
	var redirectURI string
	tokenServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if err := r.ParseForm(); err != nil {
			t.Errorf("parse token request: %v", err)
			return
		}
		if r.Form.Get("client_id") != "test-client" || r.Form.Get("code") != "approved-code" || r.Form.Get("grant_type") != "authorization_code" {
			t.Errorf("unexpected token request: %#v", r.Form)
		}
		if r.Form.Get("redirect_uri") != redirectURI {
			t.Errorf("token request used redirect %q, want %q", r.Form.Get("redirect_uri"), redirectURI)
		}
		select {
		case challenge := <-challengeFromBrowser:
			verifierHash := sha256.Sum256([]byte(r.Form.Get("code_verifier")))
			if got := base64.RawURLEncoding.EncodeToString(verifierHash[:]); got != challenge {
				t.Errorf("PKCE verifier does not match challenge")
			}
		case <-time.After(time.Second):
			t.Error("browser challenge was not captured")
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = fmt.Fprint(w, `{"access_token":"access","refresh_token":"refresh","expires_in":3600,"token_type":"bearer"}`)
	}))
	defer tokenServer.Close()

	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	redirectURI = "http://" + listener.Addr().String()
	store := &oauthTestStore{}
	callbackDone := make(chan struct{})
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	err = twitchPKCE(ctx, "test-client", redirectURI, listener, store, func(authorizationURL string) {
		parsed, err := url.Parse(authorizationURL)
		if err != nil {
			t.Errorf("parse browser URL: %v", err)
			return
		}
		query := parsed.Query()
		if query.Get("response_type") != "code" || query.Get("code_challenge_method") != "S256" || query.Get("client_id") != "test-client" {
			t.Errorf("unexpected authorization URL parameters: %#v", query)
		}
		challengeFromBrowser <- query.Get("code_challenge")
		callback, _ := url.Parse(redirectURI)
		badQuery := callback.Query()
		badQuery.Set("state", "wrong-state")
		callback.RawQuery = badQuery.Encode()
		badResp, err := http.Get(callback.String())
		if err != nil {
			t.Errorf("send invalid-state callback: %v", err)
			return
		}
		if badResp.StatusCode != http.StatusBadRequest {
			t.Errorf("invalid-state callback status is %d", badResp.StatusCode)
		}
		_ = badResp.Body.Close()

		callbackQuery := callback.Query()
		callbackQuery.Set("state", query.Get("state"))
		callbackQuery.Set("code", "approved-code")
		callback.RawQuery = callbackQuery.Encode()
		go func() {
			defer close(callbackDone)
			resp, err := http.Get(callback.String())
			if err != nil {
				t.Errorf("request loopback callback: %v", err)
				return
			}
			_ = resp.Body.Close()
		}()
	}, "https://twitch.example/authorize", tokenServer.URL)
	if err != nil {
		t.Fatal(err)
	}
	select {
	case <-callbackDone:
	case <-time.After(time.Second):
		t.Fatal("loopback callback request did not finish")
	}
	if store.token.AccessToken != "access" || store.token.RefreshToken != "refresh" {
		t.Fatalf("OAuth token was not stored: %#v", store.token)
	}
}

func TestTwitchRedirectMustBeLoopback(t *testing.T) {
	for _, redirectURI := range []string{"http://localhost:17563", "http://127.0.0.1:17563"} {
		if _, err := loopbackAddress(redirectURI); err != nil {
			t.Errorf("valid loopback URL %q rejected: %v", redirectURI, err)
		}
	}
	for _, redirectURI := range []string{"https://127.0.0.1:17563", "http://example.com:17563", "http://127.0.0.1"} {
		if _, err := loopbackAddress(redirectURI); err == nil {
			t.Errorf("invalid redirect URL accepted: %s", redirectURI)
		}
	}
}

func TestLinuxBrowserOpenerFallsBackToGio(t *testing.T) {
	lookPath := func(name string) (string, error) {
		if name == "gio" {
			return "/usr/bin/gio", nil
		}
		return "", fmt.Errorf("%s not found", name)
	}
	command, args, err := browserCommand("linux", "https://example.com/oauth", lookPath)
	if err != nil {
		t.Fatal(err)
	}
	if command != "/usr/bin/gio" || len(args) != 2 || args[0] != "open" || args[1] != "https://example.com/oauth" {
		t.Fatalf("unexpected gio command: %q %#v", command, args)
	}
}

func TestTwitchCallbackPortConflictHasRecoveryHint(t *testing.T) {
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	redirectURI := "http://" + listener.Addr().String()
	err = AuthorizeTwitchWithPrompt(context.Background(), "test-client", redirectURI, &oauthTestStore{}, nil)
	if err == nil {
		t.Fatal("expected listener conflict")
	}
	if !strings.Contains(err.Error(), "change twitch.redirect_uri") {
		t.Fatalf("missing port-conflict recovery hint: %v", err)
	}
}
