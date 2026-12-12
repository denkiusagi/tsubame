package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestLoadCreatesPrivateDefaultConfigAndReadsOverrides(t *testing.T) {
	path := filepath.Join(t.TempDir(), "new", "tsubame", "config.toml")
	missing, err := Load(path)
	if err != nil {
		t.Fatal(err)
	}
	if missing.Overlay.Addr != "127.0.0.1:8099" || missing.Twitch.RedirectURI != "http://localhost:17563" || missing.UI.Scrollback != 2000 {
		t.Fatalf("unexpected defaults: %#v", missing)
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0600 {
		t.Fatalf("new config permissions are %o, want 600", info.Mode().Perm())
	}
	if err := os.WriteFile(path, []byte("[overlay]\naddr = \"127.0.0.1:9100\"\n[ui]\nscrollback = 50\n"), 0600); err != nil {
		t.Fatal(err)
	}
	loaded, err := Load(path)
	if err != nil {
		t.Fatal(err)
	}
	if loaded.Overlay.Addr != "127.0.0.1:9100" || loaded.Twitch.RedirectURI != "http://localhost:17563" || loaded.UI.Scrollback != 50 {
		t.Fatalf("overrides not loaded: %#v", loaded)
	}
}

func TestChatSettingsDefaultsAndUpdates(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.toml")
	loaded, err := Load(path)
	if err != nil {
		t.Fatal(err)
	}
	if loaded.UI.SelfName != "You" || loaded.UI.SelfColor != "#ffffff" {
		t.Fatalf("unexpected profile defaults: %#v", loaded.UI)
	}
	for name, display := range map[string]ChatDisplay{"terminal": loaded.UI.Terminal, "overlay": loaded.UI.Overlay} {
		if display.FontSize != 19 || display.ChatGap != 5 || !display.ShowUsername || !display.ShowDisplayName || !display.ShowTime {
			t.Fatalf("unexpected %s display defaults: %#v", name, display)
		}
	}
	if loaded.UI.Terminal.ChatGapLines != 1 {
		t.Fatalf("unexpected terminal line spacing default: %#v", loaded.UI.Terminal)
	}
	if loaded.UI.Terminal.PlatformIndicator != "both" || loaded.UI.Overlay.PlatformIndicator != "bar" {
		t.Fatalf("unexpected platform indicator defaults: terminal=%q overlay=%q", loaded.UI.Terminal.PlatformIndicator, loaded.UI.Overlay.PlatformIndicator)
	}
	if loaded.UI.Overlay.PlatformIndicatorStyle != "rounded" {
		t.Fatalf("unexpected overlay indicator style: %#v", loaded.UI.Overlay)
	}
	if !loaded.UI.Overlay.ShowPlatformIcon || loaded.UI.Overlay.BackgroundOpacity != 88 || loaded.UI.Overlay.CornerRadius != 9 || loaded.UI.Overlay.RailWidth != 3 || loaded.UI.Overlay.BackgroundMode != "fit" {
		t.Fatalf("unexpected overlay background defaults: %#v", loaded.UI.Overlay)
	}
	if loaded.UI.Overlay.StackPosition != "bottom" || loaded.UI.Overlay.EnterAnimation != "slide-left" || loaded.UI.Overlay.ExitAnimation != "fade" || loaded.UI.Overlay.AnimationDuration != 180 || loaded.UI.Overlay.MessageTimeout != 0 {
		t.Fatalf("unexpected overlay animation defaults: %#v", loaded.UI.Overlay)
	}
	updated := loaded.UI
	updated.Terminal.ChatGapLines = 7
	updated.Terminal.ShowUsername = false
	updated.Terminal.ShowDisplayName = true
	updated.Terminal.PlatformIndicator = "name"
	updated.Terminal.StackPosition = "top"
	updated.Terminal.ShowTime = true
	updated.Overlay.FontSize = 24
	updated.Overlay.ChatGap = 12
	updated.Overlay.ShowUsername = true
	updated.Overlay.ShowDisplayName = false
	updated.Overlay.PlatformIndicator = "both"
	updated.Overlay.PlatformIndicatorStyle = "square"
	updated.Overlay.ShowPlatformIcon = false
	updated.Overlay.ShowTime = false
	updated.Overlay.BackgroundOpacity = 45
	updated.Overlay.CornerRadius = 0
	updated.Overlay.RailWidth = 6
	updated.Overlay.BackgroundMode = "full-screen"
	updated.Overlay.StackPosition = "top"
	updated.Overlay.EnterAnimation = "slide-right"
	updated.Overlay.ExitAnimation = "slide-left"
	updated.Overlay.AnimationDuration = 350
	updated.Overlay.MessageTimeout = 120
	updated.SelfName = "Streamer"
	updated.SelfColor = "#ffcc00"
	if err := UpdateChatSettings(path, updated); err != nil {
		t.Fatal(err)
	}
	loaded, err = Load(path)
	if err != nil {
		t.Fatal(err)
	}
	if loaded.UI.Terminal.ChatGapLines != 7 || loaded.UI.Terminal.ShowUsername || !loaded.UI.Terminal.ShowDisplayName || loaded.UI.Terminal.PlatformIndicator != "name" || loaded.UI.Terminal.StackPosition != "top" || !loaded.UI.Terminal.ShowTime {
		t.Fatalf("terminal display settings did not round-trip: %#v", loaded.UI.Terminal)
	}
	if loaded.UI.Overlay.FontSize != 24 || loaded.UI.Overlay.ChatGap != 12 || !loaded.UI.Overlay.ShowUsername || loaded.UI.Overlay.ShowDisplayName || loaded.UI.Overlay.PlatformIndicator != "both" || loaded.UI.Overlay.PlatformIndicatorStyle != "square" || loaded.UI.Overlay.ShowPlatformIcon || loaded.UI.Overlay.ShowTime {
		t.Fatalf("overlay display settings did not round-trip: %#v", loaded.UI.Overlay)
	}
	if loaded.UI.Overlay.BackgroundOpacity != 45 || loaded.UI.Overlay.CornerRadius != 0 || loaded.UI.Overlay.RailWidth != 6 || loaded.UI.Overlay.BackgroundMode != "full-screen" || loaded.UI.Overlay.StackPosition != "top" || loaded.UI.Overlay.EnterAnimation != "slide-right" || loaded.UI.Overlay.ExitAnimation != "slide-left" || loaded.UI.Overlay.AnimationDuration != 350 || loaded.UI.Overlay.MessageTimeout != 120 {
		t.Fatalf("overlay background settings did not round-trip: %#v", loaded.UI.Overlay)
	}
	if loaded.UI.SelfName != "Streamer" || loaded.UI.SelfColor != "#ffcc00" {
		t.Fatalf("profile settings did not round-trip: %#v", loaded.UI)
	}
}

func TestLegacyFlatChatSettingsMigrateToBothDisplays(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.toml")
	original := "[ui]\nscrollback = 50\nfont_size = 22\nchat_gap = 9\nshow_username = false\nshow_display_name = true\nshow_platform_indicator = true\nshow_time = true\n"
	if err := os.WriteFile(path, []byte(original), 0600); err != nil {
		t.Fatal(err)
	}
	loaded, err := Load(path)
	if err != nil {
		t.Fatal(err)
	}
	if loaded.UI.Scrollback != 50 {
		t.Fatalf("legacy scrollback was lost: %#v", loaded.UI)
	}
	for name, display := range map[string]ChatDisplay{"terminal": loaded.UI.Terminal, "overlay": loaded.UI.Overlay} {
		wantIndicator := "both"
		if name == "overlay" {
			wantIndicator = "bar"
		}
		if display.FontSize != 22 || display.ShowUsername || !display.ShowDisplayName || display.PlatformIndicator != wantIndicator || !display.ShowTime {
			t.Fatalf("legacy %s settings were not migrated: %#v", name, display)
		}
	}
	if loaded.UI.Terminal.ChatGapLines != 1 || loaded.UI.Overlay.ChatGap != 9 {
		t.Fatalf("legacy chat gap was not migrated: terminal=%#v overlay=%#v", loaded.UI.Terminal, loaded.UI.Overlay)
	}
}

func TestLegacyNestedTerminalChatGapMigratesToLines(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.toml")
	if err := os.WriteFile(path, []byte("[ui.terminal]\nchat_gap = 10\n"), 0600); err != nil {
		t.Fatal(err)
	}
	loaded, err := Load(path)
	if err != nil {
		t.Fatal(err)
	}
	if loaded.UI.Terminal.ChatGapLines != 2 {
		t.Fatalf("legacy terminal chat_gap migrated to %d lines, want 2", loaded.UI.Terminal.ChatGapLines)
	}
}

func TestLegacyRoundedBackgroundMigratesToCornerRadius(t *testing.T) {
	for _, test := range []struct {
		value string
		want  int
	}{
		{value: "true", want: 9},
		{value: "false", want: 0},
	} {
		path := filepath.Join(t.TempDir(), "config.toml")
		if err := os.WriteFile(path, []byte("[ui.overlay]\nrounded_background = "+test.value+"\n"), 0600); err != nil {
			t.Fatal(err)
		}
		loaded, err := Load(path)
		if err != nil {
			t.Fatal(err)
		}
		if loaded.UI.Overlay.CornerRadius != test.want {
			t.Fatalf("rounded_background=%s migrated to corner radius %d, want %d", test.value, loaded.UI.Overlay.CornerRadius, test.want)
		}
	}
}

func TestUpdateIdentityKeepsOtherConfigAndPersistsIdentifiers(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.toml")
	original := "# keep this comment\n[overlay]\naddr = \"127.0.0.1:9100\"\n\n[twitch]\nclient_id = \"client\"\n\n[youtube]\nclient_id = \"google\"\nclient_secret = \"secret\"\n[ui]\nscrollback = 50\n"
	if err := os.WriteFile(path, []byte(original), 0600); err != nil {
		t.Fatal(err)
	}
	if err := UpdateTwitchIdentity(path, "twitch-user-1"); err != nil {
		t.Fatal(err)
	}
	if err := UpdateYouTubeIdentity(path, "UCchannel123", "@streamer"); err != nil {
		t.Fatal(err)
	}
	got, err := Load(path)
	if err != nil {
		t.Fatal(err)
	}
	if got.Twitch.UserID != "twitch-user-1" || got.YouTube.ChannelID != "UCchannel123" || got.YouTube.Handle != "@streamer" {
		t.Fatalf("cached identities not loaded from config: %#v", got)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(data), "# keep this comment") || !strings.Contains(string(data), "addr = \"127.0.0.1:9100\"") || !strings.Contains(string(data), "client_secret = \"secret\"") {
		t.Fatalf("identity update lost existing config content: %s", data)
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0600 {
		t.Fatalf("updated config permissions are %o, want 600", info.Mode().Perm())
	}
}
