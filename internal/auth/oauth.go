package auth

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os/exec"
	"runtime"
	"strings"
	"time"
)

var twitchScopes = []string{
	"user:read:chat", "user:write:chat", "user:bot", "channel:manage:broadcast",
	"moderator:manage:banned_users", "moderator:manage:chat_messages", "moderator:read:chat_messages",
	"moderator:read:chat_settings", "moderator:manage:chat_settings", "moderator:manage:announcements",
	"moderator:manage:shoutouts", "moderator:manage:warnings", "moderator:read:shield_mode",
	"moderator:manage:shield_mode", "moderator:read:automod_settings", "moderator:manage:automod_settings",
	"moderator:manage:blocked_terms", "moderator:read:unban_requests", "moderator:manage:unban_requests",
	"channel:manage:moderators", "channel:manage:vips", "channel:manage:raids",
	"channel:manage:polls", "channel:manage:predictions", "clips:edit",
}

const (
	twitchAuthorizeEndpoint = "https://id.twitch.tv/oauth2/authorize"
	twitchTokenEndpoint     = "https://id.twitch.tv/oauth2/token"
)

func AuthorizeTwitch(ctx context.Context, clientID, redirectURI string, store Store) error {
	return AuthorizeTwitchWithPrompt(ctx, clientID, redirectURI, store, func(authorizationURL string) {
		fmt.Printf("Complete Twitch authorization in your browser:\n%s\n", authorizationURL)
		if err := OpenBrowser(authorizationURL); err != nil {
			fmt.Printf("Could not open a browser automatically: %v\n", err)
		}
	})
}

func AuthorizeTwitchWithPrompt(ctx context.Context, clientID, redirectURI string, store Store, prompt func(authorizationURL string)) error {
	if clientID == "" {
		return errors.New("Twitch Client ID is missing; set twitch.client_id in the config before authorizing")
	}
	address, err := loopbackAddress(redirectURI)
	if err != nil {
		return fmt.Errorf("invalid twitch.redirect_uri: %w", err)
	}
	listener, err := net.Listen("tcp", address)
	if err != nil {
		return fmt.Errorf("cannot start Twitch OAuth callback at %s: %w; if that port is occupied, change twitch.redirect_uri and register the exact new URL with Twitch", redirectURI, err)
	}
	defer listener.Close()
	return twitchPKCE(ctx, clientID, redirectURI, listener, store, prompt, twitchAuthorizeEndpoint, twitchTokenEndpoint)
}

func twitchPKCE(ctx context.Context, clientID, redirectURI string, listener net.Listener, store Store, prompt func(string), authorizeEndpoint, tokenEndpoint string) error {
	verifierBytes := make([]byte, 32)
	if _, err := rand.Read(verifierBytes); err != nil {
		return err
	}
	verifier := base64.RawURLEncoding.EncodeToString(verifierBytes)
	challengeBytes := sha256.Sum256([]byte(verifier))
	challenge := base64.RawURLEncoding.EncodeToString(challengeBytes[:])
	stateBytes := make([]byte, 24)
	if _, err := rand.Read(stateBytes); err != nil {
		return err
	}
	state := base64.RawURLEncoding.EncodeToString(stateBytes)
	callback := make(chan url.Values, 1)
	mux := http.NewServeMux()
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet {
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
			return
		}
		gotState := r.URL.Query().Get("state")
		if subtle.ConstantTimeCompare([]byte(gotState), []byte(state)) != 1 {
			http.Error(w, "OAuth state mismatch", http.StatusBadRequest)
			return
		}
		select {
		case callback <- r.URL.Query():
		default:
		}
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		_, _ = io.WriteString(w, "Twitch authorization received. You can close this tab and return to tsubame.\n")
	})
	server := &http.Server{Handler: mux, ReadHeaderTimeout: 5 * time.Second}
	go func() { _ = server.Serve(listener) }()
	defer server.Shutdown(context.Background())
	params := url.Values{
		"client_id":             {clientID},
		"redirect_uri":          {redirectURI},
		"response_type":         {"code"},
		"scope":                 {strings.Join(twitchScopes, " ")},
		"state":                 {state},
		"code_challenge":        {challenge},
		"code_challenge_method": {"S256"},
	}
	authorizationURL := authorizeEndpoint + "?" + params.Encode()
	if prompt != nil {
		prompt(authorizationURL)
	}
	var values url.Values
	select {
	case values = <-callback:
	case <-ctx.Done():
		return ctx.Err()
	case <-time.After(5 * time.Minute):
		return errors.New("Twitch authorization timed out")
	}
	if providerErr := values.Get("error"); providerErr != "" {
		description := values.Get("error_description")
		if description != "" {
			return fmt.Errorf("Twitch authorization failed: %s (%s)", providerErr, description)
		}
		return fmt.Errorf("Twitch authorization failed: %s", providerErr)
	}
	code := values.Get("code")
	if code == "" {
		return errors.New("Twitch callback did not include an authorization code")
	}
	token, err := requestToken(ctx, tokenEndpoint, url.Values{
		"client_id":     {clientID},
		"code":          {code},
		"code_verifier": {verifier},
		"grant_type":    {"authorization_code"},
		"redirect_uri":  {redirectURI},
	})
	if err != nil {
		return err
	}
	return store.Put("twitch", token)
}

func loopbackAddress(redirectURI string) (string, error) {
	parsed, err := url.Parse(redirectURI)
	if err != nil || parsed.Scheme != "http" || parsed.Host == "" || parsed.User != nil || parsed.RawQuery != "" || parsed.Fragment != "" {
		return "", errors.New("use a plain HTTP loopback URL with an explicit port, such as http://localhost:17563")
	}
	if parsed.Path != "" && parsed.Path != "/" {
		return "", errors.New("callback URL path must be empty or /")
	}
	host := parsed.Hostname()
	ip := net.ParseIP(host)
	if !strings.EqualFold(host, "localhost") && (ip == nil || !ip.IsLoopback()) {
		return "", errors.New("callback URL must use localhost or a loopback IP address")
	}
	port := parsed.Port()
	if port == "" || port == "0" {
		return "", errors.New("callback URL must use a fixed, non-zero port registered with Twitch")
	}
	return net.JoinHostPort(host, port), nil
}

func AuthorizeYouTube(ctx context.Context, clientID, clientSecret string, store Store) error {
	return AuthorizeYouTubeWithPrompt(ctx, clientID, clientSecret, store, func(authorizationURL string) {
		fmt.Printf("Open this URL to authorize YouTube:\n%s\n", authorizationURL)
		if err := OpenBrowser(authorizationURL); err != nil {
			fmt.Printf("Could not open a browser automatically: %v\n", err)
		}
	})
}

func AuthorizeYouTubeWithPrompt(ctx context.Context, clientID, clientSecret string, store Store, prompt func(authorizationURL string)) error {
	if clientID == "" || clientSecret == "" {
		return errors.New("set youtube.client_id and youtube.client_secret in the config before authorizing")
	}
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return fmt.Errorf("start OAuth loopback listener: %w", err)
	}
	defer listener.Close()
	redirect := "http://" + listener.Addr().String()
	stateBytes := make([]byte, 24)
	if _, err := rand.Read(stateBytes); err != nil {
		return err
	}
	state := base64.RawURLEncoding.EncodeToString(stateBytes)
	callback := make(chan url.Values, 1)
	mux := http.NewServeMux()
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("state") != state {
			http.Error(w, "OAuth state mismatch", http.StatusBadRequest)
			return
		}
		select {
		case callback <- r.URL.Query():
		default:
		}
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		_, _ = io.WriteString(w, "Authorization received. You can close this tab and return to tsubame.\n")
	})
	server := &http.Server{Handler: mux, ReadHeaderTimeout: 5 * time.Second}
	go func() { _ = server.Serve(listener) }()
	defer server.Shutdown(context.Background())
	params := url.Values{
		"client_id": {clientID}, "redirect_uri": {redirect}, "response_type": {"code"},
		"scope":       {"https://www.googleapis.com/auth/youtube.readonly https://www.googleapis.com/auth/youtube.force-ssl"},
		"access_type": {"offline"}, "prompt": {"consent"}, "state": {state},
	}
	authorizationURL := "https://accounts.google.com/o/oauth2/v2/auth?" + params.Encode()
	if prompt != nil {
		prompt(authorizationURL)
	}
	select {
	case values := <-callback:
		if providerErr := values.Get("error"); providerErr != "" {
			return fmt.Errorf("Google authorization failed: %s", providerErr)
		}
		returnCode := values.Get("code")
		if returnCode == "" {
			return errors.New("Google authorization returned no code")
		}
		token, err := requestToken(ctx, "https://oauth2.googleapis.com/token", url.Values{
			"code": {returnCode}, "client_id": {clientID}, "client_secret": {clientSecret},
			"redirect_uri": {redirect}, "grant_type": {"authorization_code"},
		})
		if err != nil {
			return err
		}
		return store.Put("youtube", token)
	case <-ctx.Done():
		return ctx.Err()
	case <-time.After(5 * time.Minute):
		return errors.New("YouTube authorization timed out")
	}
}

// OpenBrowser asks the user's desktop to open a URL without invoking a shell.
func OpenBrowser(target string) error {
	parsed, err := url.Parse(target)
	if err != nil || (parsed.Scheme != "https" && parsed.Scheme != "http") || parsed.Host == "" {
		return errors.New("refusing to open an invalid authorization URL")
	}
	command, args, err := browserCommand(runtime.GOOS, target, exec.LookPath)
	if err != nil {
		return err
	}
	cmd := exec.Command(command, args...)
	if err := cmd.Start(); err != nil {
		return err
	}
	if err := cmd.Process.Release(); err != nil {
		return err
	}
	return nil
}

func browserCommand(goos, target string, lookPath func(string) (string, error)) (string, []string, error) {
	var command string
	var args []string
	switch goos {
	case "darwin":
		command, args = "open", []string{target}
	case "windows":
		command, args = "rundll32", []string{"url.dll,FileProtocolHandler", target}
	default:
		if path, err := lookPath("xdg-open"); err == nil {
			return path, []string{target}, nil
		}
		if path, err := lookPath("gio"); err == nil {
			return path, []string{"open", target}, nil
		} else {
			return "", nil, fmt.Errorf("no Linux browser opener found (tried xdg-open and gio): %w", err)
		}
	}
	return command, args, nil
}

func requestToken(ctx context.Context, endpoint string, form url.Values) (TokenSet, error) {
	var response struct {
		AccessToken  string `json:"access_token"`
		RefreshToken string `json:"refresh_token"`
		TokenType    string `json:"token_type"`
		ExpiresIn    int    `json:"expires_in"`
		Error        string `json:"error"`
		Description  string `json:"error_description"`
	}
	if err := postForm(ctx, endpoint, form, &response); err != nil {
		return TokenSet{}, err
	}
	if response.Error != "" {
		return TokenSet{}, fmt.Errorf("OAuth %s: %s", response.Error, response.Description)
	}
	if response.AccessToken == "" {
		return TokenSet{}, errors.New("OAuth response did not contain an access token")
	}
	token := TokenSet{AccessToken: response.AccessToken, RefreshToken: response.RefreshToken, TokenType: response.TokenType}
	if response.ExpiresIn > 0 {
		token.Expiry = time.Now().Add(time.Duration(response.ExpiresIn) * time.Second)
	}
	return token, nil
}

func postForm(ctx context.Context, endpoint string, form url.Values, output any) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, strings.NewReader(form.Encode()))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
		return fmt.Errorf("OAuth request failed (%s): %s", resp.Status, strings.TrimSpace(string(body)))
	}
	return json.NewDecoder(resp.Body).Decode(output)
}
