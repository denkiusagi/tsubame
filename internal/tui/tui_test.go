package tui

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	bubbletea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"
	"github.com/charmbracelet/x/ansi"
	"tsubame/internal/chat"
	"tsubame/internal/config"
	"tsubame/internal/hub"
)

func TestSettingsEnterStartsSelectedPlatformLogin(t *testing.T) {
	called := chat.Platform("")
	m := model{
		ctx: context.Background(), settings: true, selected: chat.YouTube, settingsRow: settingsYouTube,
		progress: make(chan string, 1), progressDone: make(chan struct{}),
		login: func(_ context.Context, platform chat.Platform, _ func(string)) error {
			called = platform
			return nil
		},
	}
	updated, command := m.Update(bubbletea.KeyMsg{Type: bubbletea.KeyEnter})
	if command == nil {
		t.Fatal("expected login command")
	}
	if !updated.(model).loginBusy {
		t.Fatal("login should be marked in progress")
	}
	if _, ok := command().(loginDoneMsg); !ok {
		t.Fatal("login command did not return completion message")
	}
	if called != chat.YouTube {
		t.Fatalf("login selected %q, want YouTube", called)
	}
}

func TestSettingsCanStartBothProviderLogins(t *testing.T) {
	called := chat.Platform("")
	m := model{
		ctx: context.Background(), settings: true, selected: chat.Twitch,
		progress: make(chan string, 1), progressDone: make(chan struct{}),
		login: func(_ context.Context, platform chat.Platform, _ func(string)) error {
			called = platform
			return nil
		},
	}
	_, command := m.Update(bubbletea.KeyMsg{Type: bubbletea.KeyRunes, Runes: []rune{'b'}})
	if command == nil {
		t.Fatal("expected login-both command")
	}
	_ = command()
	if called != "all" {
		t.Fatalf("login selected %q, want all", called)
	}
}

func TestQuestionMarkOpensSettingsButCanBeTyped(t *testing.T) {
	key := bubbletea.KeyMsg{Type: bubbletea.KeyRunes, Runes: []rune{'?'}}
	m := model{}
	updated, _ := m.Update(key)
	if !updated.(model).settings {
		t.Fatal("question mark should open settings when the input is empty")
	}
	m.input = "what"
	updated, _ = m.Update(key)
	if got := updated.(model).input; got != "what?" {
		t.Fatalf("question mark input became %q", got)
	}
}

func TestPlatformBarHidesUnauthenticatedPlatformsAndShowsConnectedErrors(t *testing.T) {
	messages := hub.New(10)
	messages.SetStatus(chat.Status{
		Platform: chat.Twitch, Authenticated: false, AuthKnown: true,
	})
	messages.SetStatus(chat.Status{
		Platform: chat.YouTube, Authenticated: true, AuthKnown: true,
		Text: "YouTube quota exceeded", ErrorDetail: `YouTube API (403 Forbidden): {"reason":"quotaExceeded"}`,
		Online: false, StreamingKnown: true, Error: true, QuotaExceeded: true, QuotaKnown: true,
	})
	m := model{hub: messages, width: 100, height: 24}
	view := ansi.Strip(m.View())
	if strings.Contains(view, "Twitch") || !strings.Contains(view, "YouTube (error)") || strings.Contains(view, "quotaExceeded") || strings.Contains(view, "403 Forbidden") {
		t.Fatalf("platform bar has incorrect visibility or leaks error details: %q", view)
	}
}

func TestConnectedStreamingPlatformUsesGreenCircle(t *testing.T) {
	messages := hub.New(10)
	messages.SetStatus(chat.Status{
		Platform: chat.Twitch, Authenticated: true, AuthKnown: true,
		Online: true, Streaming: true, StreamingKnown: true,
	})
	view := ansi.Strip((model{hub: messages, width: 80, height: 20}).View())
	if !strings.Contains(view, "● Twitch") {
		t.Fatalf("connected live platform indicator missing: %q", view)
	}
}

func TestOAuthAuthenticationColorsNameBeforeReaderConnects(t *testing.T) {
	messages := hub.New(10)
	messages.SetStatus(chat.Status{
		Platform: chat.YouTube, Authenticated: true, AuthKnown: true,
		Online: false, StreamingKnown: true,
	})
	m := model{hub: messages, width: 80, height: 20}
	coloredYouTube := lipgloss.NewStyle().Foreground(platformColor(chat.YouTube)).Bold(true).Render("YouTube")
	view := m.View()
	if !strings.Contains(view, coloredYouTube) {
		t.Fatalf("OAuth-authenticated YouTube name did not use brand color: %q", view)
	}
	if plain := ansi.Strip(view); !strings.Contains(plain, "○ YouTube") {
		t.Fatalf("disconnected reader should have an empty stream circle: %q", plain)
	}
}

func TestMessageFormattingHonorsDisplaySettings(t *testing.T) {
	message := chat.Message{
		Platform: chat.YouTube, Username: "streamer", DisplayName: "Streamer",
		Text: "hello", At: time.Date(2026, 12, 11, 9, 7, 0, 0, time.Local),
	}
	display := config.ChatDisplay{
		FontSize: 19, ShowUsername: true, ShowDisplayName: true,
		PlatformIndicator: "both", ShowTime: true,
	}
	row := strings.TrimRight(ansi.Strip((model{terminal: display, width: 80}).renderMessageRow(message)), " ")
	if row != "┃ YouTube 09:07 Streamer(streamer): hello" {
		t.Fatalf("unexpected full chat row: %q", row)
	}
	display.ShowDisplayName = false
	row = strings.TrimRight(ansi.Strip((model{terminal: display, width: 80}).renderMessageRow(message)), " ")
	if !strings.Contains(row, "┃ YouTube 09:07 streamer: hello") || strings.Contains(row, "(streamer)") {
		t.Fatalf("username-only row should not use brackets: %q", row)
	}
	display.ShowUsername = false
	display.ShowDisplayName = true
	display.PlatformIndicator = "none"
	display.ShowTime = false
	row = strings.TrimRight(ansi.Strip((model{terminal: display, width: 80}).renderMessageRow(message)), " ")
	if row != "Streamer: hello" {
		t.Fatalf("unexpected reduced chat row: %q", row)
	}
	display.ShowUsername = true
	display.PlatformIndicator = "bar"
	display.ShowTime = true
	row = strings.TrimRight(ansi.Strip((model{terminal: display, width: 80}).renderMessageRow(message)), " ")
	if !strings.HasPrefix(row, "┃09:07 ") {
		t.Fatalf("bar indicator mode should put the time directly after its bar: %q", row)
	}
	display.PlatformIndicator = "name"
	row = strings.TrimRight(ansi.Strip((model{terminal: display, width: 80}).renderMessageRow(message)), " ")
	if !strings.HasPrefix(row, "YouTube 09:07 ") {
		t.Fatalf("name indicator mode did not show platform name: %q", row)
	}
}

func TestPlatformIndicatorModes(t *testing.T) {
	for _, test := range []struct {
		mode string
		want string
	}{
		{mode: "none", want: ""},
		{mode: "bar", want: "┃"},
		{mode: "name", want: "Twitch "},
		{mode: "both", want: "┃ Twitch "},
	} {
		if got := platformIndicatorText(test.mode, chat.Twitch); got != test.want {
			t.Errorf("mode %q indicator = %q, want %q", test.mode, got, test.want)
		}
	}
	if len(platformIndicatorText("name", chat.Twitch)) != len(platformIndicatorText("name", chat.YouTube)) {
		t.Errorf("platform indicator names should share one column width")
	}
}

func TestTerminalChatFlowOrder(t *testing.T) {
	messages := []chat.Message{{Text: "old"}, {Text: "new"}}
	bottom := model{messages: messages, terminal: config.ChatDisplay{StackPosition: "bottom"}}
	if got := bottom.orderedMessages(); got[0].Text != "old" || got[1].Text != "new" {
		t.Fatalf("bottom flow should keep chronological order: %#v", got)
	}
	top := model{messages: messages, terminal: config.ChatDisplay{StackPosition: "top"}}
	if got := top.orderedMessages(); got[0].Text != "new" || got[1].Text != "old" {
		t.Fatalf("top flow should show newest first: %#v", got)
	}
}

func TestParseTimeoutInput(t *testing.T) {
	for _, test := range []struct {
		input string
		want  int
		ok    bool
	}{
		{"", 0, true},
		{"off", 0, true},
		{"12s", 12, true},
		{"5m", 300, true},
		{"1m30s", 90, true},
		{"90", 90, true},
		{"1h", 3600, true},
		{"soon", 0, false},
		{"5x", 0, false},
	} {
		got, ok := parseTimeoutInput(test.input)
		if got != test.want || ok != test.ok {
			t.Errorf("parseTimeoutInput(%q) = (%d, %v), want (%d, %v)", test.input, got, ok, test.want, test.ok)
		}
	}
}

func TestPrivilegedUsernameUsesInvertedBackground(t *testing.T) {
	message := chat.Message{
		Platform: chat.Twitch, Username: "mod", DisplayName: "Mod",
		Text: "hello", Moderator: true, Highlighted: true, At: time.Now(),
	}
	display := config.ChatDisplay{ShowUsername: true, ShowDisplayName: true, PlatformIndicator: "both", ShowTime: true}
	row := (model{terminal: display, width: 80}).renderMessageRow(message)
	want := lipgloss.NewStyle().
		Foreground(lipgloss.Color("#11111a")).
		Background(platformColor(chat.Twitch)).
		Bold(true).
		Padding(0, 1).
		Render("Mod(mod)")
	if !strings.Contains(row, want) {
		t.Fatalf("moderator name did not use inverted cutout styling: %q", row)
	}
}

func TestSettingsShowsRightSideChatPreview(t *testing.T) {
	display := config.ChatDisplay{
		FontSize: 19, ShowUsername: true, ShowDisplayName: true,
		PlatformIndicator: "both", ShowTime: true,
	}
	m := model{settings: true, width: 120, height: 40, terminal: display, overlay: display, overlayURL: "http://127.0.0.1:8099/"}
	rawView := m.View()
	view := ansi.Strip(rawView)
	if !strings.Contains(view, "PREVIEW") || !strings.Contains(view, "PixelPilot(pixelpilot)") || !strings.Contains(view, "TERMINAL") || !strings.Contains(view, "OBS OVERLAY") || !strings.Contains(view, "http://127.0.0.1:8099/") {
		t.Fatalf("settings preview is missing formatted sample messages or overlay link: %q", view)
	}
	if !strings.Contains(rawView, "\x1b]8;;http://127.0.0.1:8099/") {
		t.Fatalf("OBS preview link is not clickable: %q", rawView)
	}
	headerFound := false
	for _, line := range strings.Split(view, "\n") {
		if strings.Contains(line, "TSUBAME · SETTINGS") && strings.Contains(line, "PREVIEW") {
			headerFound = true
			break
		}
	}
	if !headerFound {
		t.Fatalf("settings preview is not positioned on the right: %q", view)
	}
	m.terminal.ShowUsername = false
	m.terminal.ShowDisplayName = false
	m.overlay.ShowUsername = false
	m.overlay.ShowDisplayName = false
	view = ansi.Strip(m.View())
	if strings.Contains(view, "PixelPilot") || strings.Contains(view, "Sora(") {
		t.Fatalf("preview did not honor hidden names: %q", view)
	}
}

func TestSettingsTogglesAndSavesTerminalAppearance(t *testing.T) {
	var saved config.UI
	m := model{
		settings: true, settingsRow: settingsTerminalShowTime,
		terminal: config.ChatDisplay{ShowTime: true, ShowUsername: true, ShowDisplayName: true},
	}
	m.saveSettings = func(ui config.UI) error {
		saved = ui
		return nil
	}
	updated, _ := m.Update(bubbletea.KeyMsg{Type: bubbletea.KeyEnter})
	if updated.(model).terminal.ShowTime || saved.Terminal.ShowTime {
		t.Fatalf("terminal show-time toggle did not persist: model=%#v saved=%#v", updated.(model).terminal, saved.Terminal)
	}
	if saved.Overlay.ShowTime {
		t.Fatalf("terminal toggle unexpectedly changed overlay settings: %#v", saved.Overlay)
	}
}

func TestChatGapSettingIsIndependentPerSurface(t *testing.T) {
	var saved config.UI
	m := model{
		settings: true, settingsRow: settingsOverlayGap,
		terminal: config.ChatDisplay{FontSize: 19, ChatGap: 5, ChatGapLines: 1},
		overlay:  config.ChatDisplay{FontSize: 19, ChatGap: 4},
		saveSettings: func(ui config.UI) error {
			saved = ui
			return nil
		},
	}
	updated, _ := m.Update(bubbletea.KeyMsg{Type: bubbletea.KeyRight})
	m = updated.(model)
	if m.overlay.ChatGap != 5 || saved.Overlay.ChatGap != 5 {
		t.Fatalf("overlay chat gap was not adjusted and saved: model=%#v saved=%#v", m.overlay, saved.Overlay)
	}
	if saved.Terminal.ChatGapLines != 1 {
		t.Fatalf("overlay gap changed terminal line spacing: %#v", saved.Terminal)
	}
	m.settingsRow = settingsTerminalGap
	updated, _ = m.Update(bubbletea.KeyMsg{Type: bubbletea.KeyRight})
	m = updated.(model)
	if m.terminal.ChatGapLines != 2 || saved.Terminal.ChatGapLines != 2 || chatGapRows(m.terminal) != 2 {
		t.Fatalf("terminal line spacing should increment by one line: %#v", saved.Terminal)
	}
	if saved.Overlay.ChatGap != 5 {
		t.Fatalf("terminal gap changed overlay gap: %#v", saved.Overlay)
	}
}

func TestSelfNameAndColorApplyToOwnMessages(t *testing.T) {
	display := config.ChatDisplay{ShowUsername: true, ShowDisplayName: true, PlatformIndicator: "both", ShowTime: true}
	m := model{terminal: display, selfName: "Rain", selfColor: "#ffcc00", width: 80}
	name := formatMessageName(chat.Message{Self: true}, display, m.selfName)
	if name != "Rain" {
		t.Fatalf("self name = %q, want Rain", name)
	}
	row := m.renderMessageRow(chat.Message{Platform: "all", Self: true, LocalEcho: true, Text: "hello", At: time.Now()})
	want := lipgloss.NewStyle().Foreground(lipgloss.Color("#ffcc00")).Bold(true).Render("Rain")
	if !strings.Contains(row, want) {
		t.Fatalf("self message did not use configured color: %q", row)
	}
}

func TestEditingSelfNameSavesProfileSetting(t *testing.T) {
	var saved config.UI
	m := model{
		settings: true, settingsRow: settingsSelfName, selfName: "You",
		saveSettings: func(ui config.UI) error {
			saved = ui
			return nil
		},
	}
	updated, _ := m.Update(bubbletea.KeyMsg{Type: bubbletea.KeyEnter})
	m = updated.(model)
	if !m.editingValue {
		t.Fatal("self-name editor did not open")
	}
	updated, _ = m.Update(bubbletea.KeyMsg{Type: bubbletea.KeyCtrlU})
	m = updated.(model)
	updated, _ = m.Update(bubbletea.KeyMsg{Type: bubbletea.KeyRunes, Runes: []rune("Rain")})
	m = updated.(model)
	updated, _ = m.Update(bubbletea.KeyMsg{Type: bubbletea.KeyEnter})
	m = updated.(model)
	if m.selfName != "Rain" || saved.SelfName != "Rain" {
		t.Fatalf("self name was not saved: model=%q saved=%q", m.selfName, saved.SelfName)
	}
}

func TestOverlayIconAndBackgroundSettings(t *testing.T) {
	var saved config.UI
	m := model{
		settings: true, settingsRow: settingsOverlayShowPlatformIcon,
		overlay: config.ChatDisplay{ShowPlatformIcon: true, BackgroundOpacity: 88, CornerRadius: 9, RailWidth: 3, BackgroundMode: "fit"},
		saveSettings: func(ui config.UI) error {
			saved = ui
			return nil
		},
	}
	updated, _ := m.Update(bubbletea.KeyMsg{Type: bubbletea.KeyEnter})
	m = updated.(model)
	if m.overlay.ShowPlatformIcon || saved.Overlay.ShowPlatformIcon {
		t.Fatalf("platform icon toggle did not persist: %#v", saved.Overlay)
	}
	m.settingsRow = settingsOverlayBackgroundOpacity
	updated, _ = m.Update(bubbletea.KeyMsg{Type: bubbletea.KeyRight})
	m = updated.(model)
	if m.overlay.BackgroundOpacity != 93 || saved.Overlay.BackgroundOpacity != 93 {
		t.Fatalf("background opacity did not adjust: %#v", saved.Overlay)
	}
	m.settingsRow = settingsOverlayBackgroundMode
	updated, _ = m.Update(bubbletea.KeyMsg{Type: bubbletea.KeyRight})
	m = updated.(model)
	if m.overlay.BackgroundMode != "full-width" || saved.Overlay.BackgroundMode != "full-width" {
		t.Fatalf("background mode did not cycle: %#v", saved.Overlay)
	}
	m.settingsRow = settingsOverlayCornerRadius
	updated, _ = m.Update(bubbletea.KeyMsg{Type: bubbletea.KeyRight})
	m = updated.(model)
	if m.overlay.CornerRadius != 10 || saved.Overlay.CornerRadius != 10 {
		t.Fatalf("corner radius did not adjust: %#v", saved.Overlay)
	}
	m.settingsRow = settingsOverlayRailWidth
	updated, _ = m.Update(bubbletea.KeyMsg{Type: bubbletea.KeyRight})
	m = updated.(model)
	if m.overlay.RailWidth != 4 || saved.Overlay.RailWidth != 4 {
		t.Fatalf("rail width did not adjust: %#v", saved.Overlay)
	}
}

func TestFontSizeSettingAdjustsOverlaySize(t *testing.T) {
	var saved config.UI
	m := model{
		settings: true, settingsRow: settingsOverlayFontSize,
		overlay: config.ChatDisplay{FontSize: 19},
		saveSettings: func(ui config.UI) error {
			saved = ui
			return nil
		},
	}
	updated, _ := m.Update(bubbletea.KeyMsg{Type: bubbletea.KeyRight})
	if got := updated.(model).overlay.FontSize; got != 20 {
		t.Fatalf("font size after right arrow = %d, want 20", got)
	}
	if saved.Overlay.FontSize != 20 {
		t.Fatalf("font size was not persisted: %#v", saved.Overlay)
	}
	if saved.Terminal.FontSize != 0 {
		t.Fatalf("overlay font size changed terminal settings: %#v", saved.Terminal)
	}
}

func TestInputBoxShowsSelectedPlatformAndColoredRail(t *testing.T) {
	m := model{target: chat.YouTube, input: "Hello chat", width: 60}
	lines := m.inputBox()
	if len(lines) != 4 {
		t.Fatalf("input box has %d lines, want 4 with vertical padding", len(lines))
	}
	plain := ansi.Strip(strings.Join(lines, "\n"))
	if !strings.Contains(plain, "┃ Hello chat▏") || !strings.Contains(plain, "┃ YouTube ") || !strings.Contains(plain, "Tab target") {
		t.Fatalf("filled input panel is missing its rail, platform, or prompt: %q", plain)
	}
	for _, line := range lines {
		if got := ansi.StringWidth(ansi.Strip(line)); got != 60 {
			t.Fatalf("input box row width = %d, want 60: %q", got, line)
		}
	}
}

func TestInputBoxGrowsWhenInputWraps(t *testing.T) {
	short := model{target: chat.Twitch, input: "short", width: 24, height: 24}.inputBox()
	long := model{target: chat.Twitch, input: "one two three four five six", width: 24, height: 24}.inputBox()
	if len(long) <= len(short) {
		t.Fatalf("wrapped input did not expand the panel: short=%d lines, long=%d lines", len(short), len(long))
	}
	plain := ansi.Strip(strings.Join(long, "\n"))
	if !strings.Contains(plain, "one") || !strings.Contains(plain, "six") {
		t.Fatalf("wrapped panel lost input content: %q", plain)
	}
}

func TestHoveringErrorMarkerOverlaysDetailsOnCurrentScreen(t *testing.T) {
	messages := hub.New(10)
	messages.SetStatus(chat.Status{
		Platform: chat.YouTube, Authenticated: true, AuthKnown: true,
		Text: "YouTube quota exceeded", ErrorDetail: `YouTube API (403 Forbidden): {"reason":"quotaExceeded"}`,
		Error: true, QuotaExceeded: true, QuotaKnown: true,
	})
	m := model{hub: messages, width: 100, height: 24}
	before := ansi.Strip(m.View())
	if !strings.Contains(before, "YouTube (error)") || strings.Contains(before, "quotaExceeded") {
		t.Fatalf("error details should be hidden until hover: %q", before)
	}
	regions := m.errorRegions()
	if len(regions) != 1 {
		t.Fatalf("got %d error hover regions, want 1", len(regions))
	}
	region := regions[0]
	updated, _ := m.Update(bubbletea.MouseMsg{X: region.x1, Y: region.y, Action: bubbletea.MouseActionMotion})
	m = updated.(model)
	view := ansi.Strip(m.View())
	if !strings.Contains(view, "TSUBAME") || !strings.Contains(view, "YouTube API") || !strings.Contains(view, "quotaExceeded") {
		t.Fatalf("hover tooltip did not overlay the current screen: %q", view)
	}
}

func TestSendFailureOpensPopupAndMarksQuota(t *testing.T) {
	messages := hub.New(10)
	m := model{hub: messages}
	updated, _ := m.Update(sendDoneMsg{result: map[chat.Platform]error{
		chat.YouTube: errors.New("YouTube API: quotaExceeded"),
	}})
	got := updated.(model)
	if got.status == "" {
		t.Fatal("send failure should leave a concise footer status")
	}
	statuses := messages.Statuses()
	if len(statuses) != 1 || !statuses[0].QuotaExceeded || !statuses[0].SendError || !strings.Contains(statuses[0].ErrorDetail, "quotaExceeded") {
		t.Fatalf("YouTube quota state was not recorded: %#v", statuses)
	}
}

func TestWrapTextPreservesLongAuthorizationURL(t *testing.T) {
	url := "https://id.twitch.tv/oauth2/authorize?client_id=client&redirect_uri=http://localhost:17563&state=state&scope=chat:read+chat:edit"
	lines := wrapText(url, 32)
	if got := strings.Join(lines, ""); got != url {
		t.Fatalf("wrapped URL changed: %q", got)
	}
	for _, line := range lines {
		if len([]rune(line)) > 32 {
			t.Fatalf("wrapped line is too long: %q", line)
		}
	}
	errorText := `YouTube API (400 Bad Request): {"error": {"code": 400, "message": "bad request"}}`
	if got := strings.Join(wrapText(errorText, 24), ""); got != errorText {
		t.Fatalf("wrapped error text changed: %q", got)
	}
}
