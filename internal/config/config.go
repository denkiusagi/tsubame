package config

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"

	"github.com/BurntSushi/toml"
)

type Config struct {
	Overlay Overlay `toml:"overlay"`
	Twitch  Twitch  `toml:"twitch"`
	YouTube YouTube `toml:"youtube"`
	UI      UI      `toml:"ui"`
}

type Overlay struct {
	Addr string `toml:"addr"`
}

type Twitch struct {
	ClientID    string `toml:"client_id"`
	RedirectURI string `toml:"redirect_uri"`
	Channel     string `toml:"channel"`
	UserID      string `toml:"user_id"`
}

type YouTube struct {
	ClientID     string `toml:"client_id"`
	ClientSecret string `toml:"client_secret"`
	ChannelID    string `toml:"channel_id"`
	Handle       string `toml:"handle"`
}

type ChatDisplay struct {
	FontSize                    int    `toml:"font_size" json:"font_size"`
	ChatGap                     int    `toml:"chat_gap" json:"chat_gap"`
	ChatGapLines                int    `toml:"chat_gap_lines" json:"-"`
	PlatformIndicator           string `toml:"platform_indicator" json:"platform_indicator"`
	PlatformIndicatorStyle      string `toml:"platform_indicator_style" json:"platform_indicator_style"`
	ShowUsername                bool   `toml:"show_username" json:"show_username"`
	ShowDisplayName             bool   `toml:"show_display_name" json:"show_display_name"`
	ShowPlatformIcon            bool   `toml:"show_platform_icon" json:"show_platform_icon"`
	ShowTime                    bool   `toml:"show_time" json:"show_time"`
	BackgroundOpacity           int    `toml:"background_opacity" json:"background_opacity"`
	CornerRadius                int    `toml:"corner_radius" json:"corner_radius"`
	RailWidth                   int    `toml:"rail_width" json:"rail_width"`
	BackgroundMode              string `toml:"background_mode" json:"background_mode"`
	StackPosition               string `toml:"stack_position" json:"stack_position"`
	EnterAnimation              string `toml:"enter_animation" json:"enter_animation"`
	ExitAnimation               string `toml:"exit_animation" json:"exit_animation"`
	AnimationDuration           int    `toml:"animation_duration" json:"animation_duration"`
	MessageTimeout              int    `toml:"message_timeout" json:"message_timeout"`
	LegacyShowPlatformIndicator bool   `toml:"show_platform_indicator" json:"-"`
	LegacyRoundedBackground     bool   `toml:"rounded_background" json:"-"`
}

type OverlaySettings struct {
	ChatDisplay
	SelfName  string `json:"self_name"`
	SelfColor string `json:"self_color"`
}

type UI struct {
	Scrollback int         `toml:"scrollback" json:"scrollback"`
	Terminal   ChatDisplay `toml:"terminal" json:"terminal"`
	Overlay    ChatDisplay `toml:"overlay" json:"overlay"`
	SelfName   string      `toml:"self_name" json:"self_name"`
	SelfColor  string      `toml:"self_color" json:"self_color"`

	// Legacy flat fields are read for migration and ignored once nested tables exist.
	FontSize              int  `toml:"font_size" json:"-"`
	ChatGap               int  `toml:"chat_gap" json:"-"`
	ShowUsername          bool `toml:"show_username" json:"-"`
	ShowDisplayName       bool `toml:"show_display_name" json:"-"`
	ShowPlatformIndicator bool `toml:"show_platform_indicator" json:"-"`
	ShowTime              bool `toml:"show_time" json:"-"`
}

func defaultChatDisplay(indicator string) ChatDisplay {
	return ChatDisplay{
		FontSize: 19, ChatGap: 5, ChatGapLines: 1,
		ShowUsername: true, ShowDisplayName: true,
		PlatformIndicator: indicator, PlatformIndicatorStyle: "rounded", ShowPlatformIcon: true, ShowTime: true,
		BackgroundOpacity: 88, CornerRadius: 9, RailWidth: 3, BackgroundMode: "fit", StackPosition: "bottom",
		EnterAnimation: "slide-left", ExitAnimation: "fade", AnimationDuration: 180, MessageTimeout: 0,
	}
}

const defaultConfig = `# tsubame settings. OAuth tokens are stored separately in the OS keyring.

[overlay]
addr = "127.0.0.1:8099"

[twitch]
# Set this to your Twitch developer app's Client ID.
client_id = ""
# Register this exact URL as its OAuth Redirect URL; use a Public client.
redirect_uri = "http://localhost:17563"
channel = ""
# Cached after successful OAuth/API identity lookup; do not edit manually.
user_id = ""

[youtube]
# Configure a Desktop OAuth client in Google Cloud.
client_id = ""
client_secret = ""
# Cached after successful OAuth/API identity lookup; set manually if quota is already exhausted.
channel_id = ""
handle = ""

[ui]
scrollback = 2000
self_name = "You"
self_color = "#ffffff"

[ui.terminal]
# Blank rows between terminal messages.
chat_gap_lines = 1
platform_indicator = "both"
# bottom: new messages at the bottom; top: new at the top.
stack_position = "bottom"
show_username = true
show_display_name = true
show_time = true

[ui.overlay]
# OBS overlay font size in pixels; the terminal uses its own configured font.
font_size = 19
# OBS chat spacing in pixels.
chat_gap = 5
platform_indicator = "bar"
# Rail ends: "rounded" or "square".
platform_indicator_style = "rounded"
show_username = true
show_display_name = true
show_platform_icon = true
show_time = true
background_opacity = 88
# Background corner radius in pixels; 0 makes square corners.
corner_radius = 9
# Platform rail thickness in pixels.
rail_width = 3
background_mode = "fit"
stack_position = "bottom"
enter_animation = "slide-left"
exit_animation = "fade"
animation_duration = 180
# Seconds before an OBS message is removed; 0 keeps it until it leaves the screen.
message_timeout = 0
`

func DefaultPath() string {
	if path := os.Getenv("XDG_CONFIG_HOME"); path != "" {
		return filepath.Join(path, "tsubame", "config.toml")
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return "config.toml"
	}
	return filepath.Join(home, ".config", "tsubame", "config.toml")
}

func Load(path string) (Config, error) {
	cfg := Config{
		Overlay: Overlay{Addr: "127.0.0.1:8099"},
		Twitch:  Twitch{RedirectURI: "http://localhost:17563"},
		UI: UI{
			Scrollback: 2000,
			Terminal:   defaultChatDisplay("both"),
			Overlay:    defaultChatDisplay("bar"),
			SelfName:   "You",
			SelfColor:  "#ffffff",
		},
	}
	metadata, err := toml.DecodeFile(path, &cfg)
	if err != nil {
		if !os.IsNotExist(err) {
			return Config{}, err
		}
		if err := createDefault(path); err != nil && !errors.Is(err, os.ErrExist) {
			return Config{}, fmt.Errorf("create default config %s: %w", path, err)
		}
		metadata, err = toml.DecodeFile(path, &cfg)
		if err != nil {
			return Config{}, fmt.Errorf("read config %s: %w", path, err)
		}
	}
	applyLegacyDisplay(&cfg.UI.Terminal, cfg.UI, metadata, "terminal", "both")
	applyLegacyDisplay(&cfg.UI.Overlay, cfg.UI, metadata, "overlay", "bar")
	if metadata.IsDefined("ui", "overlay", "rounded_background") && !metadata.IsDefined("ui", "overlay", "corner_radius") {
		if cfg.UI.Overlay.LegacyRoundedBackground {
			cfg.UI.Overlay.CornerRadius = 9
		} else {
			cfg.UI.Overlay.CornerRadius = 0
		}
	}
	if cfg.Overlay.Addr == "" {
		cfg.Overlay.Addr = "127.0.0.1:8099"
	}
	if cfg.Twitch.RedirectURI == "" {
		cfg.Twitch.RedirectURI = "http://localhost:17563"
	}
	if cfg.UI.Scrollback < 1 {
		cfg.UI.Scrollback = 2000
	}
	cfg.UI.Terminal = normalizeDisplay(cfg.UI.Terminal)
	cfg.UI.Overlay = normalizeDisplay(cfg.UI.Overlay)
	if strings.TrimSpace(cfg.UI.SelfName) == "" {
		cfg.UI.SelfName = "You"
	}
	if !ValidColor(cfg.UI.SelfColor) {
		cfg.UI.SelfColor = "#ffffff"
	}
	return cfg, nil
}

func ValidColor(value string) bool {
	matched, _ := regexp.MatchString(`^#[0-9a-fA-F]{6}$`, value)
	return matched
}

func applyLegacyDisplay(display *ChatDisplay, ui UI, metadata toml.MetaData, table, legacyMode string) {
	if !metadata.IsDefined("ui", table) {
		if metadata.IsDefined("ui", "font_size") {
			display.FontSize = ui.FontSize
		}
		if metadata.IsDefined("ui", "chat_gap") {
			if table == "terminal" {
				display.ChatGapLines = ui.ChatGap / 5
			} else {
				display.ChatGap = ui.ChatGap
			}
		}
		if metadata.IsDefined("ui", "show_username") {
			display.ShowUsername = ui.ShowUsername
		}
		if metadata.IsDefined("ui", "show_display_name") {
			display.ShowDisplayName = ui.ShowDisplayName
		}
		if metadata.IsDefined("ui", "show_platform_indicator") {
			if ui.ShowPlatformIndicator {
				display.PlatformIndicator = legacyMode
			} else {
				display.PlatformIndicator = "none"
			}
		}
		if metadata.IsDefined("ui", "show_time") {
			display.ShowTime = ui.ShowTime
		}
	}
	if metadata.IsDefined("ui", table, "show_platform_indicator") && !metadata.IsDefined("ui", table, "platform_indicator") {
		if display.LegacyShowPlatformIndicator {
			display.PlatformIndicator = legacyMode
		} else {
			display.PlatformIndicator = "none"
		}
	}
	if table == "terminal" && metadata.IsDefined("ui", table, "chat_gap") && !metadata.IsDefined("ui", table, "chat_gap_lines") {
		display.ChatGapLines = display.ChatGap / 5
	}
}

func normalizeDisplay(display ChatDisplay) ChatDisplay {
	if display.FontSize < 10 || display.FontSize > 48 {
		display.FontSize = 19
	}
	if display.ChatGap < 0 || display.ChatGap > 20 {
		display.ChatGap = 5
	}
	if display.ChatGapLines < 0 || display.ChatGapLines > 20 {
		display.ChatGapLines = 1
	}
	switch display.PlatformIndicator {
	case "none", "bar", "name", "both":
	default:
		display.PlatformIndicator = "both"
	}
	if display.PlatformIndicatorStyle != "rounded" && display.PlatformIndicatorStyle != "square" {
		display.PlatformIndicatorStyle = "rounded"
	}
	if display.BackgroundOpacity < 0 || display.BackgroundOpacity > 100 {
		display.BackgroundOpacity = 88
	}
	if display.CornerRadius < 0 || display.CornerRadius > 32 {
		display.CornerRadius = 9
	}
	if display.RailWidth < 1 || display.RailWidth > 12 {
		display.RailWidth = 3
	}
	switch display.BackgroundMode {
	case "fit", "full-width", "full-screen":
	default:
		display.BackgroundMode = "fit"
	}
	if display.StackPosition != "top" && display.StackPosition != "bottom" {
		display.StackPosition = "bottom"
	}
	display.EnterAnimation = normalizeAnimation(display.EnterAnimation, "slide-left")
	display.ExitAnimation = normalizeAnimation(display.ExitAnimation, "fade")
	if display.AnimationDuration < 50 || display.AnimationDuration > 1000 {
		display.AnimationDuration = 180
	}
	if display.MessageTimeout < 0 || display.MessageTimeout > 3600 {
		display.MessageTimeout = 0
	}
	return display
}

func normalizeAnimation(value, fallback string) string {
	switch value {
	case "none", "fade", "slide-left", "slide-right":
		return value
	default:
		return fallback
	}
}

func UpdateTwitchIdentity(path, userID string) error {
	if userID == "" {
		return nil
	}
	return updateStringFields(path, "twitch", map[string]string{"user_id": userID})
}

func UpdateYouTubeIdentity(path, channelID, handle string) error {
	fields := make(map[string]string, 2)
	if channelID != "" {
		fields["channel_id"] = channelID
	}
	if handle != "" {
		fields["handle"] = handle
	}
	if len(fields) == 0 {
		return nil
	}
	return updateStringFields(path, "youtube", fields)
}

func UpdateChatSettings(path string, ui UI) error {
	ui.Terminal = clampDisplay(ui.Terminal)
	ui.Overlay = clampDisplay(ui.Overlay)
	if strings.TrimSpace(ui.SelfName) == "" {
		ui.SelfName = "You"
	}
	if !ValidColor(ui.SelfColor) {
		ui.SelfColor = "#ffffff"
	}
	if err := updateFields(path, "ui", map[string]string{
		"self_name":  strconv.Quote(ui.SelfName),
		"self_color": strconv.Quote(ui.SelfColor),
	}); err != nil {
		return err
	}
	if err := updateFields(path, "ui.terminal", displayFields(ui.Terminal, false)); err != nil {
		return err
	}
	return updateFields(path, "ui.overlay", displayFields(ui.Overlay, true))
}

func clampDisplay(display ChatDisplay) ChatDisplay {
	return normalizeDisplay(display)
}

func displayFields(display ChatDisplay, overlay bool) map[string]string {
	fields := map[string]string{
		"platform_indicator": strconv.Quote(display.PlatformIndicator),
		"show_username":      strconv.FormatBool(display.ShowUsername),
		"show_display_name":  strconv.FormatBool(display.ShowDisplayName),
		"show_time":          strconv.FormatBool(display.ShowTime),
		"stack_position":     strconv.Quote(display.StackPosition),
	}
	if overlay {
		fields["font_size"] = strconv.Itoa(display.FontSize)
		fields["chat_gap"] = strconv.Itoa(display.ChatGap)
		fields["platform_indicator_style"] = strconv.Quote(display.PlatformIndicatorStyle)
		fields["rail_width"] = strconv.Itoa(display.RailWidth)
		fields["show_platform_icon"] = strconv.FormatBool(display.ShowPlatformIcon)
		fields["background_opacity"] = strconv.Itoa(display.BackgroundOpacity)
		fields["corner_radius"] = strconv.Itoa(display.CornerRadius)
		fields["background_mode"] = strconv.Quote(display.BackgroundMode)
		fields["enter_animation"] = strconv.Quote(display.EnterAnimation)
		fields["exit_animation"] = strconv.Quote(display.ExitAnimation)
		fields["animation_duration"] = strconv.Itoa(display.AnimationDuration)
		fields["message_timeout"] = strconv.Itoa(display.MessageTimeout)
	} else {
		fields["chat_gap_lines"] = strconv.Itoa(display.ChatGapLines)
	}
	return fields
}

func updateStringFields(path, section string, fields map[string]string) error {
	encoded := make(map[string]string, len(fields))
	for key, value := range fields {
		encoded[key] = strconv.Quote(value)
	}
	return updateFields(path, section, encoded)
}

func updateFields(path, section string, fields map[string]string) error {
	data, err := os.ReadFile(path)
	if err != nil {
		return fmt.Errorf("read config for update: %w", err)
	}
	lines := strings.Split(string(data), "\n")
	sectionPattern := regexp.MustCompile(`^\s*\[([^]]+)\]\s*(?:#.*)?$`)
	keyPatterns := make(map[string]*regexp.Regexp, len(fields))
	for key := range fields {
		keyPatterns[key] = regexp.MustCompile(`^(\s*)` + regexp.QuoteMeta(key) + `\s*=`)
	}

	sectionStart, sectionEnd := -1, len(lines)
	for i, line := range lines {
		match := sectionPattern.FindStringSubmatch(line)
		if len(match) != 2 {
			continue
		}
		if sectionStart >= 0 {
			sectionEnd = i
			break
		}
		if match[1] == section {
			sectionStart = i
		}
	}
	if sectionStart < 0 {
		if len(lines) > 0 && lines[len(lines)-1] == "" {
			lines = lines[:len(lines)-1]
		}
		lines = append(lines, "", "["+section+"]")
		sectionStart = len(lines) - 1
		sectionEnd = len(lines)
	}

	missing := make(map[string]string)
	for key, value := range fields {
		missing[key] = value
	}
	for i := sectionStart + 1; i < sectionEnd; i++ {
		for key, value := range fields {
			if match := keyPatterns[key].FindStringSubmatch(lines[i]); len(match) == 2 {
				lines[i] = match[1] + key + " = " + value
				delete(missing, key)
			}
		}
	}
	if len(missing) > 0 {
		keys := make([]string, 0, len(missing))
		for key := range missing {
			keys = append(keys, key)
		}
		// Keep the output deterministic for review and config diffs.
		for i := 0; i < len(keys); i++ {
			for j := i + 1; j < len(keys); j++ {
				if keys[j] < keys[i] {
					keys[i], keys[j] = keys[j], keys[i]
				}
			}
		}
		insert := make([]string, 0, len(keys))
		for _, key := range keys {
			insert = append(insert, key+" = "+missing[key])
		}
		lines = append(lines[:sectionEnd], append(insert, lines[sectionEnd:]...)...)
	}
	updated := strings.Join(lines, "\n")
	var check Config
	if _, err := toml.Decode(updated, &check); err != nil {
		return fmt.Errorf("validate updated config: %w", err)
	}
	if err := writeConfigAtomically(path, []byte(updated)); err != nil {
		return fmt.Errorf("write cached identity to config: %w", err)
	}
	return nil
}

func writeConfigAtomically(path string, data []byte) error {
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		return err
	}
	tempPath := path + ".tmp"
	file, err := os.OpenFile(tempPath, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0600)
	if err != nil {
		return err
	}
	if _, err := file.Write(data); err != nil {
		_ = file.Close()
		_ = os.Remove(tempPath)
		return err
	}
	if err := file.Chmod(0600); err != nil {
		_ = file.Close()
		_ = os.Remove(tempPath)
		return err
	}
	if err := file.Sync(); err != nil {
		_ = file.Close()
		_ = os.Remove(tempPath)
		return err
	}
	if err := file.Close(); err != nil {
		_ = os.Remove(tempPath)
		return err
	}
	return os.Rename(tempPath, path)
}

func createDefault(path string) error {
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		return err
	}
	file, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if err != nil {
		return err
	}
	created := false
	defer func() {
		if !created {
			_ = file.Close()
			_ = os.Remove(path)
		}
	}()
	if _, err := file.WriteString(defaultConfig); err != nil {
		return err
	}
	if err := file.Chmod(0600); err != nil {
		return err
	}
	if err := file.Sync(); err != nil {
		return err
	}
	if err := file.Close(); err != nil {
		return err
	}
	created = true
	return nil
}
