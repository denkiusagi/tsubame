package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"log"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"time"

	"tsubame/internal/auth"
	"tsubame/internal/chat"
	"tsubame/internal/config"
	"tsubame/internal/hub"
	"tsubame/internal/overlay"
	"tsubame/internal/platform/twitch"
	"tsubame/internal/platform/youtube"
	"tsubame/internal/tui"
)

func main() {
	if err := run(os.Args[1:]); err != nil {
		log.Print(err)
		os.Exit(1)
	}
}

func run(args []string) error {
	flags := flag.NewFlagSet("tsubame", flag.ContinueOnError)
	configPath := flags.String("config", config.DefaultPath(), "path to TOML config")
	plain := flags.Bool("plain", false, "print normalized chat lines to stdout")
	tokenStore := flags.String("token-store", "keyring", "token storage: keyring or explicitly opted-in file")
	flags.Usage = func() {
		fmt.Fprintln(flags.Output(), "Usage: tsubame [flags] [auth twitch|youtube]")
		flags.PrintDefaults()
	}
	if err := flags.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return nil
		}
		return err
	}
	if *tokenStore != "keyring" && *tokenStore != "file" {
		return errors.New("--token-store must be keyring or file")
	}
	store := makeStore(*tokenStore, *configPath)
	cfg, err := config.Load(*configPath)
	if err != nil {
		return fmt.Errorf("load config %s: %w", *configPath, err)
	}
	log.Printf("Config file: %s", *configPath)
	command := flags.Args()
	if len(command) > 0 {
		if command[0] != "auth" || len(command) != 2 {
			return errors.New("usage: tsubame [flags] auth twitch|youtube")
		}
		return authorize(command[1], cfg, store, *configPath)
	}
	return start(cfg, store, *configPath, *plain)
}

func makeStore(kind, configPath string) auth.Store {
	if kind == "file" {
		return auth.NewFileStore(filepath.Join(filepath.Dir(configPath), "tokens.json"))
	}
	return auth.KeyringStore{}
}

func authorize(platform string, cfg config.Config, store auth.Store, configPath string) error {
	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer cancel()
	switch platform {
	case "twitch":
		if err := auth.AuthorizeTwitch(ctx, cfg.Twitch.ClientID, cfg.Twitch.RedirectURI, store); err != nil {
			return err
		}
		client := twitch.New(cfg.Twitch.ClientID, &auth.TokenManager{Platform: "twitch", ClientID: cfg.Twitch.ClientID, Store: store})
		if err := client.Discover(ctx); err != nil {
			log.Printf("Twitch authorized; identity was not cached: %v", err)
			return nil
		}
		userID, _ := client.Identity()
		return config.UpdateTwitchIdentity(configPath, userID)
	case "youtube":
		if err := auth.AuthorizeYouTube(ctx, cfg.YouTube.ClientID, cfg.YouTube.ClientSecret, store); err != nil {
			return err
		}
		manager := &auth.TokenManager{Platform: "youtube", ClientID: cfg.YouTube.ClientID, ClientSecret: cfg.YouTube.ClientSecret, Store: store}
		client := youtube.New(manager)
		channel, err := client.DiscoverIdentity(ctx)
		if err != nil {
			log.Printf("YouTube authorized; channel identity was not cached: %v", err)
			return nil
		}
		return config.UpdateYouTubeIdentity(configPath, channel.ChannelID, channel.Handle)
	default:
		return errors.New("platform must be twitch or youtube")
	}
}

type application struct {
	ctx        context.Context
	cfg        config.Config
	configPath string
	store      auth.Store
	messages   *hub.Hub
	status     func(chat.Status)
	updates    func(chat.Message)

	mu         sync.Mutex
	connecting map[chat.Platform]bool
	running    map[chat.Platform]bool
	cancel     map[chat.Platform]context.CancelFunc
}

func (a *application) connect(platform chat.Platform) error {
	a.mu.Lock()
	if a.running[platform] {
		a.mu.Unlock()
		return nil
	}
	if a.connecting[platform] {
		a.mu.Unlock()
		return errors.New("platform connection is already starting")
	}
	a.connecting[platform] = true
	a.mu.Unlock()
	connected := false
	sourceCtx, cancelSource := context.WithCancel(a.ctx)
	defer func() {
		a.mu.Lock()
		delete(a.connecting, platform)
		if connected {
			a.running[platform] = true
			a.cancel[platform] = cancelSource
		} else {
			cancelSource()
		}
		a.mu.Unlock()
	}()

	switch platform {
	case chat.Twitch:
		if a.cfg.Twitch.ClientID == "" {
			err := errors.New("set twitch.client_id in config before logging in")
			a.status(chat.Status{Platform: platform, Text: "Twitch client configuration missing", ErrorDetail: err.Error(), AuthKnown: true, Error: true})
			return err
		}
		manager := &auth.TokenManager{Platform: "twitch", ClientID: a.cfg.Twitch.ClientID, Store: a.store}
		if _, err := manager.AccessToken(sourceCtx); err != nil {
			missingAuthorization := strings.Contains(err.Error(), "no twitch authorization found")
			text, detail := "authorization required", ""
			if !missingAuthorization {
				text, detail = "Twitch authorization failed", err.Error()
			}
			a.status(chat.Status{Platform: platform, Text: text, ErrorDetail: detail, AuthKnown: true, Error: !missingAuthorization})
			return err
		}
		a.status(chat.Status{Platform: platform, Authenticated: true, AuthKnown: true})
		client := twitch.New(a.cfg.Twitch.ClientID, manager)
		if err := client.Discover(sourceCtx); err != nil {
			a.status(chat.Status{Platform: platform, Text: "Twitch identity lookup failed", ErrorDetail: err.Error(), Error: true})
			return err
		}
		if a.cfg.Twitch.Channel != "" && !strings.EqualFold(a.cfg.Twitch.Channel, client.Username()) {
			err := errors.New("configured channel does not match the authorized account")
			a.status(chat.Status{Platform: platform, Text: "Twitch account mismatch", ErrorDetail: err.Error(), Error: true})
			return err
		}
		a.cacheTwitchIdentity(client)
		a.messages.SetSender(platform, client)
		a.status(chat.Status{Platform: platform, Text: "identity found; connecting chat"})
		go client.Run(sourceCtx, a.updates, a.status)
		go client.MonitorStream(sourceCtx, a.status)
	case chat.YouTube:
		if a.cfg.YouTube.ClientID == "" || a.cfg.YouTube.ClientSecret == "" {
			err := errors.New("set youtube.client_id and youtube.client_secret in config before logging in")
			a.status(chat.Status{Platform: platform, Text: "YouTube client configuration missing", ErrorDetail: err.Error(), AuthKnown: true, Error: true})
			return err
		}
		manager := &auth.TokenManager{Platform: "youtube", ClientID: a.cfg.YouTube.ClientID, ClientSecret: a.cfg.YouTube.ClientSecret, Store: a.store}
		if _, err := manager.AccessToken(sourceCtx); err != nil {
			missingAuthorization := strings.Contains(err.Error(), "no youtube authorization found")
			text, detail := "authorization required", ""
			if !missingAuthorization {
				text, detail = "YouTube authorization failed", err.Error()
			}
			a.status(chat.Status{Platform: platform, Text: text, ErrorDetail: detail, AuthKnown: true, Error: !missingAuthorization})
			return err
		}
		a.status(chat.Status{Platform: platform, Authenticated: true, AuthKnown: true})
		client := youtube.New(manager)
		client.SetIdentity(a.cfg.YouTube.ChannelID, a.cfg.YouTube.Handle)
		a.messages.SetSender(platform, client)
		if err := client.Discover(sourceCtx); err != nil {
			quotaExceeded := chat.IsQuotaExceeded(err.Error())
			noBroadcast := strings.Contains(err.Error(), "no active YouTube live broadcast")
			text := "YouTube discovery failed"
			detail := err.Error()
			if noBroadcast {
				text = "Waiting for an active YouTube broadcast"
				detail = ""
			} else if quotaExceeded {
				text = "YouTube quota exceeded"
			}
			a.status(chat.Status{
				Platform: platform, Text: text, ErrorDetail: detail,
				StreamingKnown: noBroadcast, QuotaExceeded: quotaExceeded, QuotaKnown: quotaExceeded,
				Error: !noBroadcast,
			})
			if !quotaExceeded && noBroadcast && client.Identity().ChannelID == "" {
				if _, identityErr := client.DiscoverIdentity(sourceCtx); identityErr == nil {
					a.cacheYouTubeIdentity(client.Identity())
				}
			}
		} else {
			a.cacheYouTubeIdentity(client.Identity())
			a.status(chat.Status{Platform: platform, Text: "broadcast found; connecting chat", Streaming: true, StreamingKnown: true, QuotaKnown: true})
		}
		go client.Run(sourceCtx, a.updates, a.status)
	default:
		return fmt.Errorf("unsupported platform %q", platform)
	}
	connected = true
	return nil
}

func (a *application) cacheTwitchIdentity(client *twitch.Client) {
	userID, _ := client.Identity()
	if err := config.UpdateTwitchIdentity(a.configPath, userID); err != nil {
		a.status(chat.Status{Platform: chat.Twitch, Text: "Twitch identity cache could not be updated", ErrorDetail: err.Error(), Error: true})
		return
	}
	a.cfg.Twitch.UserID = userID
}

func (a *application) cacheYouTubeIdentity(identity youtube.ChannelIdentity) {
	if err := config.UpdateYouTubeIdentity(a.configPath, identity.ChannelID, identity.Handle); err != nil {
		a.status(chat.Status{Platform: chat.YouTube, Text: "YouTube identity cache could not be updated", ErrorDetail: err.Error(), Error: true})
		return
	}
	if identity.ChannelID != "" {
		a.cfg.YouTube.ChannelID = identity.ChannelID
	}
	if identity.Handle != "" {
		a.cfg.YouTube.Handle = identity.Handle
	}
}

func (a *application) reconnect(platform chat.Platform) error {
	a.mu.Lock()
	if cancel := a.cancel[platform]; cancel != nil {
		cancel()
		delete(a.cancel, platform)
	}
	delete(a.running, platform)
	a.mu.Unlock()
	a.messages.RemoveSender(platform)
	return a.connect(platform)
}

func (a *application) login(ctx context.Context, platform chat.Platform, report func(string)) error {
	platforms := []chat.Platform{platform}
	if platform == "all" {
		platforms = []chat.Platform{chat.Twitch, chat.YouTube}
	}
	var failures []error
	for _, current := range platforms {
		if report != nil {
			report("Starting " + string(current) + " authorization…")
		}
		var err error
		switch current {
		case chat.Twitch:
			err = auth.AuthorizeTwitchWithPrompt(ctx, a.cfg.Twitch.ClientID, a.cfg.Twitch.RedirectURI, a.store, func(authorizationURL string) {
				message := "Waiting for Twitch authorization. If your browser did not open, visit: " + authorizationURL
				if openErr := auth.OpenBrowser(authorizationURL); openErr != nil {
					message = "Open this Twitch authorization URL: " + authorizationURL + " (browser error: " + openErr.Error() + ")"
				}
				if report != nil {
					report(message)
				}
			})
		case chat.YouTube:
			err = auth.AuthorizeYouTubeWithPrompt(ctx, a.cfg.YouTube.ClientID, a.cfg.YouTube.ClientSecret, a.store, func(authorizationURL string) {
				message := "Waiting for Google authorization. If your browser did not open, visit: " + authorizationURL
				if openErr := auth.OpenBrowser(authorizationURL); openErr != nil {
					message = "Open this Google authorization URL: " + authorizationURL + " (browser error: " + openErr.Error() + ")"
				}
				if report != nil {
					report(message)
				}
			})
		default:
			err = fmt.Errorf("unsupported platform %q", current)
		}
		if err == nil && ctx.Err() == nil {
			switch current {
			case chat.Twitch:
				client := twitch.New(a.cfg.Twitch.ClientID, &auth.TokenManager{Platform: "twitch", ClientID: a.cfg.Twitch.ClientID, Store: a.store})
				if discoverErr := client.Discover(ctx); discoverErr == nil {
					a.cacheTwitchIdentity(client)
				} else if report != nil {
					report("Twitch authorized; identity cache could not be refreshed: " + discoverErr.Error())
				}
			case chat.YouTube:
				manager := &auth.TokenManager{Platform: "youtube", ClientID: a.cfg.YouTube.ClientID, ClientSecret: a.cfg.YouTube.ClientSecret, Store: a.store}
				client := youtube.New(manager)
				if channel, discoverErr := client.DiscoverIdentity(ctx); discoverErr == nil {
					a.cacheYouTubeIdentity(channel)
				} else if report != nil {
					report("Google authorized; YouTube channel ID could not be cached: " + discoverErr.Error())
				}
			}
		}
		if err == nil && ctx.Err() != nil {
			err = ctx.Err()
		}
		if err == nil {
			if report != nil {
				report(string(current) + " authorized; connecting chat…")
			}
			err = a.reconnect(current)
		}
		if err != nil {
			a.status(chat.Status{Platform: current, Text: "Login failed", ErrorDetail: err.Error(), Error: true})
			failures = append(failures, fmt.Errorf("%s: %w", current, err))
		} else if report != nil {
			report(string(current) + " is ready")
		}
	}
	return errors.Join(failures...)
}

func start(cfg config.Config, store auth.Store, configPath string, plain bool) error {
	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer cancel()
	messages := hub.New(cfg.UI.Scrollback)
	if err := overlay.ValidateAddress(cfg.Overlay.Addr); err != nil {
		return err
	}
	var displayMu sync.RWMutex
	overlayDisplay := cfg.UI.Overlay
	selfName := cfg.UI.SelfName
	selfColor := cfg.UI.SelfColor
	currentOverlaySettings := func() config.OverlaySettings {
		displayMu.RLock()
		defer displayMu.RUnlock()
		return config.OverlaySettings{ChatDisplay: overlayDisplay, SelfName: selfName, SelfColor: selfColor}
	}
	saveDisplay := func(ui config.UI) error {
		if err := config.UpdateChatSettings(configPath, ui); err != nil {
			return err
		}
		displayMu.Lock()
		overlayDisplay = ui.Overlay
		selfName = ui.SelfName
		selfColor = ui.SelfColor
		displayMu.Unlock()
		return nil
	}
	var outputMu sync.Mutex
	status := func(value chat.Status) {
		messages.SetStatus(value)
		if plain && value.Text != "" {
			outputMu.Lock()
			text := value.Text
			if value.ErrorDetail != "" {
				text += ": " + value.ErrorDetail
			}
			fmt.Fprintf(os.Stderr, "[%s] %s\n", value.Platform, text)
			outputMu.Unlock()
		}
	}
	updates := func(message chat.Message) {
		messages.Publish(message)
		if plain {
			outputMu.Lock()
			fmt.Fprintf(os.Stdout, "%s %s: %s\n", message.Platform, message.Username, message.Text)
			outputMu.Unlock()
		}
	}
	app := &application{
		ctx: ctx, cfg: cfg, configPath: configPath, store: store, messages: messages,
		status: status, updates: updates,
		connecting: make(map[chat.Platform]bool), running: make(map[chat.Platform]bool), cancel: make(map[chat.Platform]context.CancelFunc),
	}
	for _, platform := range []chat.Platform{chat.Twitch, chat.YouTube} {
		messages.SetStatus(chat.Status{Platform: platform, Text: "Starting connection…"})
	}

	server := overlay.New(cfg.Overlay.Addr, messages, currentOverlaySettings)
	serverErr := make(chan error, 1)
	go func() { serverErr <- server.ListenAndServe(ctx) }()
	log.Printf("OBS overlay: http://%s/", cfg.Overlay.Addr)

	if plain {
		for _, platform := range []chat.Platform{chat.Twitch, chat.YouTube} {
			if err := app.connect(platform); err != nil {
				log.Printf("%s: %v", platform, err)
			}
		}
		select {
		case <-ctx.Done():
			return nil
		case err := <-serverErr:
			if err != nil {
				return fmt.Errorf("overlay server: %w", err)
			}
			return nil
		}
	}
	tuiErr := make(chan error, 1)
	ready := make(chan struct{}, 1)
	startInSettings := true
	for _, platform := range []string{"twitch", "youtube"} {
		if token, err := store.Get(platform); err == nil && token.AccessToken != "" {
			startInSettings = false
			break
		}
	}
	go func() {
		overlayURL := "http://" + cfg.Overlay.Addr + "/"
		tuiErr <- tui.Run(ctx, messages, cfg.UI.Scrollback, app.login, cfg.UI, overlayURL, saveDisplay, ready, startInSettings)
	}()
	for {
		select {
		case <-ready:
			for _, platform := range []chat.Platform{chat.Twitch, chat.YouTube} {
				go func(platform chat.Platform) { _ = app.connect(platform) }(platform)
			}
			ready = nil
		case err := <-serverErr:
			if err == nil {
				err = errors.New("overlay server stopped unexpectedly")
			}
			messages.SetAppError("OBS overlay: " + err.Error())
			serverErr = nil
		case err := <-tuiErr:
			cancel()
			if err != nil {
				return err
			}
			select {
			case <-serverErr:
			case <-time.After(4 * time.Second):
			}
			return nil
		case <-ctx.Done():
			cancel()
			return nil
		}
	}
}

func init() {
	log.SetFlags(log.LstdFlags)
	log.SetPrefix("tsubame: ")
}
