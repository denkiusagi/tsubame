package tui

import (
	"context"
	"fmt"
	"strconv"
	"strings"
	"time"

	bubbletea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"
	"github.com/charmbracelet/x/ansi"
	"tsubame/internal/chat"
	"tsubame/internal/config"
	"tsubame/internal/hub"
)

type model struct {
	ctx          context.Context
	hub          *hub.Hub
	updates      <-chan chat.Message
	ready        chan<- struct{}
	readySent    bool
	progress     chan string
	progressDone <-chan struct{}
	login        LoginFunc
	terminal     config.ChatDisplay
	overlay      config.ChatDisplay
	selfName     string
	selfColor    string
	saveSettings SaveSettingsFunc
	messages     []chat.Message
	input        string
	target       chat.Platform
	selected     chat.Platform
	settings     bool
	settingsRow  int
	editingValue bool
	editDraft    string
	autoSettings bool
	loginBusy    bool
	hoveredError chat.Platform
	mouseX       int
	mouseY       int
	width        int
	height       int
	scrollback   int
	overlayURL   string
	status       string
}

type incomingMsg chat.Message
type tickMsg time.Time
type sendDoneMsg struct{ result map[chat.Platform]error }
type authProgressMsg string
type loginDoneMsg struct{ err error }

type LoginFunc func(context.Context, chat.Platform, func(string)) error
type SaveSettingsFunc func(config.UI) error

const (
	settingsTwitch = iota
	settingsYouTube
	settingsSelfName
	settingsSelfColor
	settingsTerminalGap
	settingsTerminalIndicator
	settingsTerminalStackPosition
	settingsTerminalShowUsername
	settingsTerminalShowDisplayName
	settingsTerminalShowTime
	settingsOverlayFontSize
	settingsOverlayGap
	settingsOverlayIndicator
	settingsOverlayIndicatorStyle
	settingsOverlayRailWidth
	settingsOverlayShowUsername
	settingsOverlayShowDisplayName
	settingsOverlayShowPlatformIcon
	settingsOverlayShowTime
	settingsOverlayBackgroundOpacity
	settingsOverlayCornerRadius
	settingsOverlayBackgroundMode
	settingsOverlayStackPosition
	settingsOverlayEnterAnimation
	settingsOverlayExitAnimation
	settingsOverlayAnimationDuration
	settingsOverlayMessageTimeout
	settingsRowCount
)

func Run(ctx context.Context, messages *hub.Hub, scrollback int, login LoginFunc, ui config.UI, overlayURL string, saveSettings SaveSettingsFunc, ready chan<- struct{}, startInSettings bool) error {
	updates, initial, stop := messages.SubscribeWithHistory()
	defer stop()
	if scrollback < 1 {
		scrollback = 2000
	}
	if len(initial) > scrollback {
		initial = initial[len(initial)-scrollback:]
	}
	progress := make(chan string, 16)
	progressDone := make(chan struct{})
	defer close(progressDone)
	program := bubbletea.NewProgram(model{
		ctx: ctx, hub: messages, updates: updates,
		ready:    ready,
		progress: progress, progressDone: progressDone, login: login,
		terminal: ui.Terminal, overlay: ui.Overlay, selfName: ui.SelfName, selfColor: ui.SelfColor,
		overlayURL: overlayURL, saveSettings: saveSettings,
		messages: initial, target: "all", selected: chat.Twitch,
		settings: startInSettings, autoSettings: startInSettings, width: 80, height: 24, scrollback: scrollback,
		status: "Ready",
	}, bubbletea.WithAltScreen(), bubbletea.WithMouseAllMotion())
	_, err := program.Run()
	return err
}

func (m model) Init() bubbletea.Cmd {
	return bubbletea.Batch(waitForMessage(m.updates), waitForProgress(m.progress, m.progressDone), tick())
}

func waitForMessage(updates <-chan chat.Message) bubbletea.Cmd {
	return func() bubbletea.Msg {
		message, open := <-updates
		if !open {
			return nil
		}
		return incomingMsg(message)
	}
}

func waitForProgress(progress <-chan string, done <-chan struct{}) bubbletea.Cmd {
	return func() bubbletea.Msg {
		select {
		case message := <-progress:
			return authProgressMsg(message)
		case <-done:
			return nil
		}
	}
}

func tick() bubbletea.Cmd {
	return bubbletea.Tick(120*time.Millisecond, func(at time.Time) bubbletea.Msg { return tickMsg(at) })
}

func (m model) Update(msg bubbletea.Msg) (bubbletea.Model, bubbletea.Cmd) {
	switch msg := msg.(type) {
	case bubbletea.WindowSizeMsg:
		m.width, m.height = msg.Width, msg.Height
		m.hoveredError = m.errorAt(m.mouseX, m.mouseY)
		if m.ready != nil && !m.readySent {
			m.readySent = true
			return m, func() bubbletea.Msg {
				select {
				case m.ready <- struct{}{}:
				default:
				}
				return nil
			}
		}
		return m, nil
	case incomingMsg:
		message := chat.Message(msg)
		key := messageKey(message)
		replaced := false
		for i := range m.messages {
			if messageKey(m.messages[i]) == key {
				m.messages[i] = message
				replaced = true
				break
			}
		}
		if !replaced {
			m.messages = append(m.messages, message)
			if len(m.messages) > m.scrollback {
				m.messages = append([]chat.Message(nil), m.messages[len(m.messages)-m.scrollback:]...)
			}
		}
		return m, waitForMessage(m.updates)
	case tickMsg:
		m.hoveredError = m.errorAt(m.mouseX, m.mouseY)
		if m.autoSettings && m.hub.HasAnySender() {
			m.settings = false
			m.autoSettings = false
		}
		return m, tick()
	case authProgressMsg:
		m.status = string(msg)
		return m, waitForProgress(m.progress, m.progressDone)
	case loginDoneMsg:
		m.loginBusy = false
		if msg.err != nil {
			m.status = "Login failed · hover the platform's (error) marker for details"
		} else {
			m.status = "Login complete"
		}
		return m, nil
	case sendDoneMsg:
		var failures []string
		for _, platform := range []chat.Platform{chat.Twitch, chat.YouTube} {
			if err, ok := msg.result[platform]; ok {
				if err != nil {
					failures = append(failures, fmt.Sprintf("%s: %v", platformLabel(platform), err))
					m.hub.SetSendError(platform, err.Error())
					if platform == chat.YouTube && chat.IsQuotaExceeded(err.Error()) {
						m.hub.SetQuotaExceeded(chat.YouTube, true)
					}
				} else {
					m.hub.ClearSendError(platform)
					if platform == chat.YouTube {
						m.hub.SetQuotaExceeded(chat.YouTube, false)
					}
				}
			}
		}
		if len(failures) > 0 {
			m.status = "Send failed · hover a platform's (error) marker for details"
		} else {
			m.status = "Message sent"
		}
		return m, nil
	case bubbletea.MouseMsg:
		m.mouseX, m.mouseY = msg.X, msg.Y
		m.hoveredError = m.errorAt(msg.X, msg.Y)
		return m, nil
	case bubbletea.KeyMsg:
		if m.settings {
			if m.editingValue {
				switch msg.String() {
				case "ctrl+c":
					return m, bubbletea.Quit
				case "esc":
					m.editingValue = false
					m.status = "Edit cancelled"
				case "enter":
					switch m.settingsRow {
					case settingsSelfName:
						value := strings.TrimSpace(m.editDraft)
						if value == "" {
							value = "You"
						}
						m.selfName = value
						m.editingValue = false
						m.saveDisplay()
					case settingsSelfColor:
						value := strings.TrimSpace(m.editDraft)
						if !config.ValidColor(value) {
							m.status = "Color must be #RRGGBB"
							return m, nil
						}
						m.selfColor = value
						m.editingValue = false
						m.saveDisplay()
					case settingsOverlayMessageTimeout:
						seconds, ok := parseTimeoutInput(m.editDraft)
						if !ok {
							m.status = "Use a duration like 12s, 5m, 1m30s, or off"
							return m, nil
						}
						m.overlay.MessageTimeout = seconds
						m.editingValue = false
						m.saveDisplay()
					}
				case "backspace", "ctrl+h":
					if len(m.editDraft) > 0 {
						_, size := lastRune(m.editDraft)
						m.editDraft = m.editDraft[:len(m.editDraft)-size]
					}
				case "ctrl+u":
					m.editDraft = ""
				default:
					if msg.Type == bubbletea.KeyRunes {
						m.editDraft += string(msg.Runes)
					} else if msg.Type == bubbletea.KeySpace {
						m.editDraft += " "
					}
				}
				return m, nil
			}
			switch msg.String() {
			case "ctrl+c":
				return m, bubbletea.Quit
			case "esc", "?":
				m.settings = false
			case "up", "k":
				m.settingsRow = (m.settingsRow + settingsRowCount - 1) % settingsRowCount
				m.syncSelectedPlatform()
			case "down", "j", "tab":
				m.settingsRow = (m.settingsRow + 1) % settingsRowCount
				m.syncSelectedPlatform()
			case "1", "t":
				m.settingsRow = settingsTwitch
				m.syncSelectedPlatform()
			case "2", "y":
				m.settingsRow = settingsYouTube
				m.syncSelectedPlatform()
			case "left", "h":
				switch m.settingsRow {
				case settingsOverlayFontSize:
					m.adjustFontSize(-1)
				case settingsTerminalGap:
					m.adjustGap(true, -1)
				case settingsOverlayGap:
					m.adjustGap(false, -1)
				case settingsTerminalIndicator:
					m.cyclePlatformIndicator(true, -1)
				case settingsTerminalStackPosition:
					m.cycleTerminalStackPosition(-1)
				case settingsOverlayIndicator:
					m.cyclePlatformIndicator(false, -1)
				case settingsOverlayIndicatorStyle:
					m.cyclePlatformIndicatorStyle(-1)
				case settingsOverlayRailWidth:
					m.adjustRailWidth(-1)
				case settingsOverlayBackgroundOpacity:
					m.adjustBackgroundOpacity(-5)
				case settingsOverlayCornerRadius:
					m.adjustCornerRadius(-1)
				case settingsOverlayBackgroundMode:
					m.cycleBackgroundMode(-1)
				case settingsOverlayStackPosition:
					m.cycleStackPosition(-1)
				case settingsOverlayEnterAnimation:
					m.cycleAnimation(true, -1)
				case settingsOverlayExitAnimation:
					m.cycleAnimation(false, -1)
				case settingsOverlayAnimationDuration:
					m.adjustAnimationDuration(-50)
				}
			case "right", "l":
				switch m.settingsRow {
				case settingsOverlayFontSize:
					m.adjustFontSize(1)
				case settingsTerminalGap:
					m.adjustGap(true, 1)
				case settingsOverlayGap:
					m.adjustGap(false, 1)
				case settingsTerminalIndicator:
					m.cyclePlatformIndicator(true, 1)
				case settingsTerminalStackPosition:
					m.cycleTerminalStackPosition(1)
				case settingsOverlayIndicator:
					m.cyclePlatformIndicator(false, 1)
				case settingsOverlayIndicatorStyle:
					m.cyclePlatformIndicatorStyle(1)
				case settingsOverlayRailWidth:
					m.adjustRailWidth(1)
				case settingsOverlayBackgroundOpacity:
					m.adjustBackgroundOpacity(5)
				case settingsOverlayCornerRadius:
					m.adjustCornerRadius(1)
				case settingsOverlayBackgroundMode:
					m.cycleBackgroundMode(1)
				case settingsOverlayStackPosition:
					m.cycleStackPosition(1)
				case settingsOverlayEnterAnimation:
					m.cycleAnimation(true, 1)
				case settingsOverlayExitAnimation:
					m.cycleAnimation(false, 1)
				case settingsOverlayAnimationDuration:
					m.adjustAnimationDuration(50)
				}
			case "enter", " ":
				switch m.settingsRow {
				case settingsTwitch, settingsYouTube:
					return m.beginLogin(m.selected)
				case settingsOverlayFontSize:
					m.adjustFontSize(1)
				case settingsTerminalGap:
					m.adjustGap(true, 1)
				case settingsOverlayGap:
					m.adjustGap(false, 1)
				case settingsTerminalIndicator:
					m.cyclePlatformIndicator(true, 1)
				case settingsTerminalStackPosition:
					m.cycleTerminalStackPosition(1)
				case settingsOverlayIndicator:
					m.cyclePlatformIndicator(false, 1)
				case settingsOverlayIndicatorStyle:
					m.cyclePlatformIndicatorStyle(1)
				case settingsOverlayRailWidth:
					m.adjustRailWidth(1)
				case settingsTerminalShowUsername:
					m.terminal.ShowUsername = !m.terminal.ShowUsername
					m.saveDisplay()
				case settingsTerminalShowDisplayName:
					m.terminal.ShowDisplayName = !m.terminal.ShowDisplayName
					m.saveDisplay()
				case settingsTerminalShowTime:
					m.terminal.ShowTime = !m.terminal.ShowTime
					m.saveDisplay()
				case settingsOverlayShowUsername:
					m.overlay.ShowUsername = !m.overlay.ShowUsername
					m.saveDisplay()
				case settingsOverlayShowDisplayName:
					m.overlay.ShowDisplayName = !m.overlay.ShowDisplayName
					m.saveDisplay()
				case settingsOverlayShowPlatformIcon:
					m.overlay.ShowPlatformIcon = !m.overlay.ShowPlatformIcon
					m.saveDisplay()
				case settingsOverlayShowTime:
					m.overlay.ShowTime = !m.overlay.ShowTime
					m.saveDisplay()
				case settingsOverlayBackgroundOpacity:
					m.adjustBackgroundOpacity(5)
				case settingsOverlayCornerRadius:
					m.adjustCornerRadius(1)
				case settingsOverlayBackgroundMode:
					m.cycleBackgroundMode(1)
				case settingsOverlayStackPosition:
					m.cycleStackPosition(1)
				case settingsOverlayEnterAnimation:
					m.cycleAnimation(true, 1)
				case settingsOverlayExitAnimation:
					m.cycleAnimation(false, 1)
				case settingsOverlayAnimationDuration:
					m.adjustAnimationDuration(50)
				case settingsOverlayMessageTimeout:
					m.editingValue = true
					m.editDraft = timeoutEditValue(m.overlay.MessageTimeout)
					m.status = "Enter a duration like 12s, 5m, or off"
				case settingsSelfName:
					m.editingValue = true
					m.editDraft = m.selfName
					m.status = "Edit your display name and press Enter"
				case settingsSelfColor:
					m.editingValue = true
					m.editDraft = m.selfColor
					m.status = "Enter a color like #ffcc00 and press Enter"
				}
			case "b":
				return m.beginLogin("all")
			}
			return m, nil
		}
		switch msg.String() {
		case "ctrl+c":
			return m, bubbletea.Quit
		case "esc":
			return m, bubbletea.Quit
		case "?":
			if m.input == "" {
				m.settings = true
			} else {
				m.input += "?"
			}
		case "tab":
			switch m.target {
			case "all":
				m.target = chat.Twitch
			case chat.Twitch:
				m.target = chat.YouTube
			default:
				m.target = "all"
			}
		case "enter":
			text := strings.TrimSpace(m.input)
			if text == "" {
				break
			}
			target := m.target
			m.input = ""
			return m, func() bubbletea.Msg {
				return sendDoneMsg{result: m.hub.Send(target, text)}
			}
		case "backspace", "ctrl+h":
			if len(m.input) > 0 {
				_, size := lastRune(m.input)
				m.input = m.input[:len(m.input)-size]
			}
		case "ctrl+u":
			m.input = ""
		default:
			if msg.Type == bubbletea.KeyRunes {
				m.input += string(msg.Runes)
			} else if msg.Type == bubbletea.KeySpace {
				m.input += " "
			}
		}
	}
	return m, nil
}

func (m *model) syncSelectedPlatform() {
	if m.settingsRow == settingsTwitch {
		m.selected = chat.Twitch
	} else if m.settingsRow == settingsYouTube {
		m.selected = chat.YouTube
	}
}

func (m *model) adjustFontSize(delta int) {
	fontSize := m.overlay.FontSize + delta
	if fontSize < 10 {
		fontSize = 10
	}
	if fontSize > 48 {
		fontSize = 48
	}
	if fontSize == m.overlay.FontSize {
		return
	}
	m.overlay.FontSize = fontSize
	m.saveDisplay()
}

func (m *model) adjustGap(terminal bool, delta int) {
	display := &m.overlay
	value := &display.ChatGap
	if terminal {
		display = &m.terminal
		value = &display.ChatGapLines
	}
	gap := *value + delta
	if gap < 0 {
		gap = 0
	}
	if gap > 20 {
		gap = 20
	}
	if gap == *value {
		return
	}
	*value = gap
	m.saveDisplay()
}

func (m *model) cyclePlatformIndicator(terminal bool, delta int) {
	display := &m.overlay
	if terminal {
		display = &m.terminal
	}
	display.PlatformIndicator = cycleChoice(display.PlatformIndicator, []string{"none", "bar", "name", "both"}, delta)
	m.saveDisplay()
}

func (m *model) cyclePlatformIndicatorStyle(delta int) {
	m.overlay.PlatformIndicatorStyle = cycleChoice(m.overlay.PlatformIndicatorStyle, []string{"rounded", "square"}, delta)
	m.saveDisplay()
}

func (m *model) adjustBackgroundOpacity(delta int) {
	opacity := m.overlay.BackgroundOpacity + delta
	if opacity < 0 {
		opacity = 0
	}
	if opacity > 100 {
		opacity = 100
	}
	if opacity == m.overlay.BackgroundOpacity {
		return
	}
	m.overlay.BackgroundOpacity = opacity
	m.saveDisplay()
}

func (m *model) cycleBackgroundMode(delta int) {
	modes := []string{"fit", "full-width", "full-screen"}
	index := 0
	for i, mode := range modes {
		if mode == m.overlay.BackgroundMode {
			index = i
			break
		}
	}
	index = (index + delta + len(modes)) % len(modes)
	m.overlay.BackgroundMode = modes[index]
	m.saveDisplay()
}

func (m *model) cycleStackPosition(delta int) {
	m.overlay.StackPosition = cycleChoice(m.overlay.StackPosition, []string{"bottom", "top"}, delta)
	m.saveDisplay()
}

func (m *model) cycleTerminalStackPosition(delta int) {
	m.terminal.StackPosition = cycleChoice(m.terminal.StackPosition, []string{"bottom", "top"}, delta)
	m.saveDisplay()
}

func (m *model) adjustRailWidth(delta int) {
	width := m.overlay.RailWidth + delta
	if width < 1 {
		width = 1
	}
	if width > 12 {
		width = 12
	}
	if width == m.overlay.RailWidth {
		return
	}
	m.overlay.RailWidth = width
	m.saveDisplay()
}

func (m *model) adjustCornerRadius(delta int) {
	radius := m.overlay.CornerRadius + delta
	if radius < 0 {
		radius = 0
	}
	if radius > 32 {
		radius = 32
	}
	if radius == m.overlay.CornerRadius {
		return
	}
	m.overlay.CornerRadius = radius
	m.saveDisplay()
}

func (m *model) cycleAnimation(enter bool, delta int) {
	value := &m.overlay.ExitAnimation
	if enter {
		value = &m.overlay.EnterAnimation
	}
	*value = cycleChoice(*value, []string{"none", "fade", "slide-left", "slide-right"}, delta)
	m.saveDisplay()
}

func (m *model) adjustAnimationDuration(delta int) {
	duration := m.overlay.AnimationDuration + delta
	if duration < 50 {
		duration = 50
	}
	if duration > 1000 {
		duration = 1000
	}
	if duration == m.overlay.AnimationDuration {
		return
	}
	m.overlay.AnimationDuration = duration
	m.saveDisplay()
}

func cycleChoice(current string, options []string, delta int) string {
	index := 0
	for i, option := range options {
		if option == current {
			index = i
			break
		}
	}
	index = (index + delta + len(options)) % len(options)
	return options[index]
}

func (m *model) saveDisplay() {
	if m.saveSettings == nil {
		m.status = "Settings updated for this session"
		return
	}
	ui := config.UI{
		Scrollback: m.scrollback,
		Terminal:   m.terminal,
		Overlay:    m.overlay,
		SelfName:   m.selfName,
		SelfColor:  m.selfColor,
	}
	if err := m.saveSettings(ui); err != nil {
		m.status = "Could not save display settings: " + err.Error()
		return
	}
	m.status = "Display settings saved"
}

func (m model) beginLogin(platform chat.Platform) (model, bubbletea.Cmd) {
	if m.loginBusy || m.login == nil {
		return m, nil
	}
	m.loginBusy = true
	m.status = "Starting browser authorization…"
	return m, func() bubbletea.Msg {
		report := func(message string) {
			select {
			case m.progress <- message:
			case <-m.progressDone:
			}
		}
		return loginDoneMsg{err: m.login(m.ctx, platform, report)}
	}
}

type errorRegion struct {
	platform chat.Platform
	x1       int
	x2       int
	y        int
}

func (m model) platformStatus(platform chat.Platform) chat.Status {
	if m.hub == nil {
		return chat.Status{Platform: platform}
	}
	for _, status := range m.hub.Statuses() {
		if status.Platform == platform {
			return status
		}
	}
	return chat.Status{Platform: platform}
}

func (m model) platformLoggedIn(platform chat.Platform, status chat.Status) bool {
	return status.AuthKnown && status.Authenticated || (m.hub != nil && m.hub.HasSender(platform))
}

func statusHasError(status chat.Status) bool {
	return status.Error || status.QuotaExceeded || chat.IsQuotaExceeded(status.ErrorDetail) || chat.IsQuotaExceeded(status.Text)
}

func statusErrorDetail(status chat.Status) string {
	if status.ErrorDetail != "" {
		return status.ErrorDetail
	}
	return status.Text
}

func (m model) errorRegions() []errorRegion {
	var regions []errorRegion
	platforms := []chat.Platform{chat.Twitch, chat.YouTube}
	if m.settings {
		for i, platform := range platforms {
			status := m.platformStatus(platform)
			if !statusHasError(status) {
				continue
			}
			start := 2 + 2 + lipgloss.Width(platformLabel(platform)) + 1
			regions = append(regions, errorRegion{platform: platform, x1: start, x2: start + lipgloss.Width("(error)"), y: 2 + i})
		}
		return regions
	}
	column := 0
	for _, platform := range platforms {
		status := m.platformStatus(platform)
		if !m.platformLoggedIn(platform, status) {
			continue
		}
		labelWidth := lipgloss.Width(platformLabel(platform))
		if statusHasError(status) {
			start := column + 2 + labelWidth + 1
			regions = append(regions, errorRegion{platform: platform, x1: start, x2: start + lipgloss.Width("(error)"), y: 1})
		}
		groupWidth := 2 + labelWidth
		if statusHasError(status) {
			groupWidth += 1 + lipgloss.Width("(error)")
		}
		column += groupWidth + 3
	}
	return regions
}

func (m model) errorAt(x, y int) chat.Platform {
	for _, region := range m.errorRegions() {
		if y == region.y && x >= region.x1 && x < region.x2 {
			return region.platform
		}
	}
	return ""
}

func (m model) platformError(platform chat.Platform) string {
	status := m.platformStatus(platform)
	if !statusHasError(status) {
		return ""
	}
	return statusErrorDetail(status)
}

func lastRune(value string) (rune, int) {
	for i := len(value) - 1; i >= 0; i-- {
		if value[i]&0xc0 != 0x80 {
			return []rune(value[i:])[0], len(value) - i
		}
	}
	return 0, len(value)
}

func messageKey(message chat.Message) string {
	if message.LocalID != "" {
		return string(message.Platform) + ":local:" + message.LocalID
	}
	return string(message.Platform) + ":" + message.ID
}

func (m model) View() string {
	if m.width < 1 {
		m.width = 80
	}
	if m.height < 6 {
		m.height = 24
	}
	base := m.baseView()
	if m.hoveredError != "" {
		if detail := m.platformError(m.hoveredError); detail != "" {
			tooltip := m.errorTooltip(m.hoveredError, detail)
			return overlayView(base, tooltip, m.width, m.height)
		}
	}
	return base
}

func (m model) settingsView() string {
	head, body, footer, selectedBodyLine := m.settingsLayout()
	if m.width < 72 {
		previewLimit := max(5, m.height/3)
		optionsLimit := max(5, m.height-previewLimit-1)
		bodyLimit := max(1, optionsLimit-len(head)-len(footer))
		parts := append([]string(nil), head...)
		parts = append(parts, settingsBodyWindow(body, selectedBodyLine, bodyLimit)...)
		parts = append(parts, footer...)
		parts = append(parts, lipgloss.NewStyle().Foreground(lipgloss.Color("#353647")).Render(strings.Repeat("─", max(1, m.width-2))))
		preview := m.settingsPreview(max(20, m.width-2))
		if len(preview) > previewLimit {
			preview = preview[:previewLimit]
		}
		parts = append(parts, preview...)
		return strings.Join(parts, "\n")
	}
	leftWidth := min(58, max(40, m.width*45/100))
	rightWidth := max(24, m.width-leftWidth-3)
	bodyLimit := max(1, m.height-len(head)-len(footer))
	leftLines := append([]string(nil), head...)
	leftLines = append(leftLines, settingsBodyWindow(body, selectedBodyLine, bodyLimit)...)
	leftLines = append(leftLines, footer...)
	left := lipgloss.NewStyle().Width(leftWidth).Render(strings.Join(leftLines, "\n"))
	rightLines := m.settingsPreview(rightWidth)
	if len(rightLines) > m.height {
		rightLines = rightLines[:m.height]
	}
	right := strings.Join(rightLines, "\n")
	return lipgloss.JoinHorizontal(lipgloss.Top, left, "   ", right)
}

func (m model) settingsLayout() (head, body, footer []string, selectedBodyLine int) {
	head = []string{
		lipgloss.NewStyle().Bold(true).Foreground(lipgloss.Color("#f4f0ff")).Render("TSUBAME · SETTINGS"),
		lipgloss.NewStyle().Faint(true).Render("Accounts, appearance, and OBS overlay options."),
	}
	for index, platform := range []chat.Platform{chat.Twitch, chat.YouTube} {
		selected := m.settingsRow == index
		prefix := "  "
		if selected {
			prefix = "› "
		}
		label := "Login"
		item := m.platformStatus(platform)
		loggedIn := m.platformLoggedIn(platform, item)
		if loggedIn {
			label = "Re-login"
		}
		if m.loginBusy {
			label = "Working…"
		}
		nameColor := lipgloss.Color("#767681")
		if loggedIn {
			nameColor = platformColor(platform)
		}
		dot, dotColor := "○", lipgloss.Color("#656570")
		if item.Streaming {
			dot, dotColor = "●", lipgloss.Color("#53d769")
		}
		row := prefix + lipgloss.NewStyle().Foreground(dotColor).Render(dot) + " " +
			lipgloss.NewStyle().Foreground(nameColor).Bold(loggedIn).Render(platformLabel(platform))
		if statusHasError(item) {
			row += renderErrorMarker(item)
		}
		row += lipgloss.NewStyle().Foreground(lipgloss.Color("#a6a4b1")).Render("  [" + label + "]")
		head = append(head, row)
	}
	selectedBodyLine = -1
	appendOption := func(index int, label, value string) {
		prefix := "  "
		if m.settingsRow == index {
			prefix = "› "
			selectedBodyLine = len(body)
		}
		body = append(body, prefix+lipgloss.NewStyle().Foreground(lipgloss.Color("#edeaf4")).Render(label)+
			lipgloss.NewStyle().Faint(true).Render("  "+value))
	}
	selfName := m.selfName
	if m.editingValue && m.settingsRow == settingsSelfName {
		selfName = m.editDraft + "▏"
	}
	selfColor := m.selfColor
	if m.editingValue && m.settingsRow == settingsSelfColor {
		selfColor = m.editDraft + "▏"
	}
	timeout := messageTimeoutLabel(m.overlay.MessageTimeout)
	if m.editingValue && m.settingsRow == settingsOverlayMessageTimeout {
		timeout = m.editDraft + "▏"
	}
	body = append(body, "", lipgloss.NewStyle().Foreground(lipgloss.Color("#a6a4b1")).Render("PROFILE"))
	appendOption(settingsSelfName, "Your name", selfName)
	appendOption(settingsSelfColor, "Your color", selfColor)

	body = append(body, "", lipgloss.NewStyle().Foreground(lipgloss.Color("#a6a4b1")).Render("TERMINAL CHAT"))
	appendOption(settingsTerminalGap, "Line spacing", "‹ "+fmt.Sprint(m.terminal.ChatGapLines)+" ›")
	appendOption(settingsTerminalIndicator, "Platform indicator", platformIndicatorLabel(m.terminal.PlatformIndicator))
	appendOption(settingsTerminalStackPosition, "Chat flow", stackPositionLabel(m.terminal.StackPosition))
	appendOption(settingsTerminalShowUsername, "Show username", toggleLabel(m.terminal.ShowUsername))
	appendOption(settingsTerminalShowDisplayName, "Show display name", toggleLabel(m.terminal.ShowDisplayName))
	appendOption(settingsTerminalShowTime, "Show time", toggleLabel(m.terminal.ShowTime))
	body = append(body, "", lipgloss.NewStyle().Foreground(lipgloss.Color("#a6a4b1")).Render("OBS OVERLAY"))
	appendOption(settingsOverlayFontSize, "Font size", "‹ "+fmt.Sprint(m.overlay.FontSize)+" ›")
	appendOption(settingsOverlayGap, "Chat gap", "‹ "+fmt.Sprint(m.overlay.ChatGap)+" ›")
	appendOption(settingsOverlayIndicator, "Platform indicator", platformIndicatorLabel(m.overlay.PlatformIndicator))
	appendOption(settingsOverlayIndicatorStyle, "Rail style", platformIndicatorStyleLabel(m.overlay.PlatformIndicatorStyle))
	appendOption(settingsOverlayRailWidth, "Rail thickness", "‹ "+fmt.Sprint(m.overlay.RailWidth)+" px ›")
	appendOption(settingsOverlayShowUsername, "Show username", toggleLabel(m.overlay.ShowUsername))
	appendOption(settingsOverlayShowDisplayName, "Show display name", toggleLabel(m.overlay.ShowDisplayName))
	appendOption(settingsOverlayShowPlatformIcon, "Show platform icon", toggleLabel(m.overlay.ShowPlatformIcon))
	appendOption(settingsOverlayShowTime, "Show time", toggleLabel(m.overlay.ShowTime))
	appendOption(settingsOverlayBackgroundOpacity, "Background opacity", "‹ "+fmt.Sprint(m.overlay.BackgroundOpacity)+"% ›")
	appendOption(settingsOverlayCornerRadius, "Corner radius", "‹ "+fmt.Sprint(m.overlay.CornerRadius)+" px ›")
	appendOption(settingsOverlayBackgroundMode, "Background mode", backgroundModeLabel(m.overlay.BackgroundMode))
	appendOption(settingsOverlayStackPosition, "Chat flow", stackPositionLabel(m.overlay.StackPosition))
	appendOption(settingsOverlayEnterAnimation, "New chat animation", animationLabel(m.overlay.EnterAnimation))
	appendOption(settingsOverlayExitAnimation, "Old chat animation", animationLabel(m.overlay.ExitAnimation))
	appendOption(settingsOverlayAnimationDuration, "Animation duration", fmt.Sprint(m.overlay.AnimationDuration)+" ms")
	appendOption(settingsOverlayMessageTimeout, "Message timeout", timeout)
	footer = append(footer, "",
		lipgloss.NewStyle().Foreground(lipgloss.Color("#a6a4b1")).Render("↑/↓ select · Enter toggle/edit · ←/→ values"),
		lipgloss.NewStyle().Foreground(lipgloss.Color("#a6a4b1")).Render("b login both · ?/Esc back"),
	)
	if m.loginBusy {
		for _, line := range wrapText(m.status, max(12, m.width-4)) {
			footer = append(footer, lipgloss.NewStyle().Foreground(lipgloss.Color("#f4f0ff")).Render(line))
		}
	} else if m.status != "" {
		for _, line := range wrapText(m.status, max(12, m.width-4)) {
			footer = append(footer, lipgloss.NewStyle().Faint(true).Render(line))
		}
	}
	return head, body, footer, selectedBodyLine
}

func settingsBodyWindow(body []string, selected, limit int) []string {
	if len(body) <= limit {
		return body
	}
	contentLimit := max(1, limit-2)
	start := 0
	if selected >= 0 {
		start = max(0, selected-contentLimit/2)
	}
	if start+contentLimit > len(body) {
		start = max(0, len(body)-contentLimit)
	}
	end := min(len(body), start+contentLimit)
	visible := append([]string(nil), body[start:end]...)
	if start > 0 && len(visible) > 0 {
		visible[0] = lipgloss.NewStyle().Faint(true).Render("↑ more settings")
	}
	if end < len(body) && len(visible) > 0 {
		visible[len(visible)-1] = lipgloss.NewStyle().Faint(true).Render("↓ more settings")
	}
	return visible
}

func (m model) settingsPreview(width int) []string {
	lines := []string{
		lipgloss.NewStyle().Bold(true).Foreground(lipgloss.Color("#f4f0ff")).Render("PREVIEW"),
	}
	now := time.Now()
	messages := []chat.Message{
		{
			Platform: chat.Twitch, Username: "pixelpilot", DisplayName: "PixelPilot",
			Text: "hello from Twitch", At: now.Add(-3 * time.Minute),
		},
		{
			Platform: chat.YouTube, Username: "sora", DisplayName: "Sora",
			Text: "member message", At: now.Add(-2 * time.Minute),
			Badges: []string{"member"}, Highlighted: true,
		},
		{
			Platform: chat.Twitch, Username: "modster", DisplayName: "Modster",
			Text: "VIP message", At: now.Add(-time.Minute),
			Badges: []string{"vip:1"}, Highlighted: true,
		},
		{
			Platform: "all", Username: "You", DisplayName: "You",
			Text: "outgoing message", LocalEcho: true, Self: true, At: now,
		},
	}
	appendPreview := func(title string, display config.ChatDisplay) {
		lines = append(lines, "", lipgloss.NewStyle().Foreground(lipgloss.Color("#a6a4b1")).Render(title))
		for index, message := range messages {
			if index > 0 {
				for range chatGapRows(display) {
					lines = append(lines, "")
				}
			}
			lines = append(lines, m.renderMessageRowWidth(display, message, max(12, width-2)))
		}
	}
	appendPreview("TERMINAL", m.terminal)
	lines = append(lines, "", lipgloss.NewStyle().Foreground(lipgloss.Color("#a6a4b1")).Render("OBS OVERLAY"))
	url := m.overlayURL
	if url == "" {
		url = "http://127.0.0.1:8099/"
	}
	linkText := lipgloss.NewStyle().Foreground(lipgloss.Color("#7aa2ff")).Underline(true).Render(url)
	lines = append(lines,
		osc8Link(url, linkText),
		lipgloss.NewStyle().Faint(true).Render("Opens the live overlay in your browser"),
	)
	return lines
}

func osc8Link(url, label string) string {
	return "\x1b]8;;" + url + "\x1b\\" + label + "\x1b]8;;\x1b\\"
}

func (m model) orderedMessages() []chat.Message {
	if m.terminal.StackPosition != "top" {
		return m.messages
	}
	reversed := make([]chat.Message, len(m.messages))
	for index, message := range m.messages {
		reversed[len(m.messages)-1-index] = message
	}
	return reversed
}

func (m model) baseView() string {
	if m.settings {
		return m.settingsView()
	}
	var lines []string
	lines = append(lines, lipgloss.NewStyle().Bold(true).Foreground(lipgloss.Color("#f4f0ff")).Render("TSUBAME"))
	var indicators []string
	for _, platform := range []chat.Platform{chat.Twitch, chat.YouTube} {
		item := m.platformStatus(platform)
		if !m.platformLoggedIn(platform, item) {
			continue
		}
		dot, dotColor := "○", lipgloss.Color("#656570")
		if item.Streaming {
			dot, dotColor = "●", lipgloss.Color("#53d769")
		}
		nameColor := lipgloss.Color("#767681")
		if m.platformLoggedIn(platform, item) {
			nameColor = platformColor(platform)
		}
		label := lipgloss.NewStyle().Foreground(dotColor).Render(dot) + " " +
			lipgloss.NewStyle().Foreground(nameColor).Bold(true).Render(platformLabel(platform))
		if statusHasError(item) {
			label += renderErrorMarker(item)
		}
		indicators = append(indicators, label)
	}
	indicatorRows := 0
	if len(indicators) > 0 {
		lines = append(lines, strings.Join(indicators, lipgloss.NewStyle().Faint(true).Render("   ")))
		indicatorRows = 1
	}
	lines = append(lines, lipgloss.NewStyle().Foreground(lipgloss.Color("#353647")).Render(strings.Repeat("─", max(1, m.width))))

	footerStatus := []string{""}
	if m.status != "" {
		footerStatus = wrapText(m.status, max(12, m.width-2))
	}
	maxInputLines := max(1, m.height-(6+indicatorRows+len(footerStatus)))
	composer := m.inputBoxWithLimit(maxInputLines)
	available := max(1, m.height-(indicatorRows+2+len(composer)+len(footerStatus)))
	var rendered []string
	for index, message := range m.orderedMessages() {
		if index > 0 {
			for range chatGapRows(m.terminal) {
				rendered = append(rendered, "")
			}
		}
		rendered = append(rendered, m.renderMessageRow(message))
	}
	joined := strings.Join(rendered, "\n")
	messageLines := strings.Split(joined, "\n")
	if len(messageLines) > available {
		if m.terminal.StackPosition == "top" {
			messageLines = messageLines[:available]
		} else {
			messageLines = messageLines[len(messageLines)-available:]
		}
	}
	if m.terminal.StackPosition == "top" {
		for len(messageLines) < available {
			messageLines = append(messageLines, "")
		}
	} else if padding := available - len(messageLines); padding > 0 {
		messageLines = append(make([]string, padding), messageLines...)
	}
	lines = append(lines, messageLines...)
	lines = append(lines, composer...)
	for _, line := range footerStatus {
		lines = append(lines, lipgloss.NewStyle().Faint(true).Render(line))
	}
	return strings.Join(lines, "\n")
}

func (m model) renderMessageRow(message chat.Message) string {
	return m.renderMessageRowWidth(m.terminal, message, m.width-2)
}

func (m model) renderMessageRowWidth(display config.ChatDisplay, message chat.Message, width int) string {
	color := platformColor(message.Platform)
	if message.Self || message.LocalEcho {
		color = lipgloss.Color(m.selfColor)
		if !config.ValidColor(m.selfColor) {
			color = lipgloss.Color("#ffffff")
		}
	}
	name := formatMessageName(message, display, m.selfName)
	var row strings.Builder
	wrotePrefix := false
	if indicator := platformIndicatorText(display.PlatformIndicator, message.Platform); indicator != "" {
		row.WriteString(lipgloss.NewStyle().Foreground(color).Render(indicator))
		wrotePrefix = true
	}
	if display.ShowTime {
		if wrotePrefix && display.PlatformIndicator != "bar" {
			row.WriteString(" ")
		}
		row.WriteString(lipgloss.NewStyle().Faint(true).Render(message.At.Local().Format("15:04")))
		wrotePrefix = true
	}
	if name != "" {
		if wrotePrefix {
			row.WriteString(" ")
		}
		nameColor := color
		style := lipgloss.NewStyle().Foreground(nameColor).Bold(true)
		if message.Highlighted && !message.Self && !message.LocalEcho {
			style = lipgloss.NewStyle().
				Foreground(lipgloss.Color("#11111a")).
				Background(nameColor).
				Bold(true).
				Padding(0, 1)
		}
		row.WriteString(style.Render(name))
		row.WriteString(lipgloss.NewStyle().Foreground(lipgloss.Color("#edeaf4")).Render(": "))
	}
	row.WriteString(lipgloss.NewStyle().Foreground(lipgloss.Color("#edeaf4")).Render(message.Text))
	if len(message.FailedPlatforms) > 0 {
		platforms := make([]string, 0, len(message.FailedPlatforms))
		for _, platform := range message.FailedPlatforms {
			platforms = append(platforms, platformLabel(platform))
		}
		marker := " (failed on " + strings.Join(platforms, ", ") + ")"
		row.WriteString(lipgloss.NewStyle().Foreground(lipgloss.Color("#ff6262")).Render(marker))
	}
	return lipgloss.NewStyle().Width(max(10, width)).Render(row.String())
}

func platformIndicatorText(mode string, platform chat.Platform) string {
	name := paddedPlatformName(indicatorLabel(platform))
	switch mode {
	case "bar":
		return "┃"
	case "name":
		return name
	case "both":
		return "┃ " + name
	default:
		return ""
	}
}

func paddedPlatformName(name string) string {
	const width = 7 // "YouTube" is the longest platform label.
	if padding := width - lipgloss.Width(name); padding > 0 {
		return name + strings.Repeat(" ", padding)
	}
	return name
}

func chatGapRows(display config.ChatDisplay) int {
	return max(0, min(20, display.ChatGapLines))
}

func formatMessageName(message chat.Message, display config.ChatDisplay, selfName string) string {
	if !display.ShowUsername && !display.ShowDisplayName {
		return ""
	}
	if message.Self || message.LocalEcho {
		if strings.TrimSpace(selfName) == "" {
			return "You"
		}
		return selfName
	}
	displayName := message.DisplayName
	if displayName == "" {
		displayName = message.Username
	}
	username := message.Username
	if username == "" {
		username = displayName
	}
	switch {
	case display.ShowDisplayName && display.ShowUsername:
		if displayName == "" {
			return username
		}
		if username == "" || username == displayName {
			return displayName
		}
		return displayName + "(" + username + ")"
	case display.ShowDisplayName:
		return displayName
	case display.ShowUsername:
		return username
	default:
		return ""
	}
}

func (m model) inputBox() []string {
	return m.inputBoxWithLimit(max(1, m.height-8))
}

func (m model) inputBoxWithLimit(maxInputLines int) []string {
	width := max(12, m.width)
	railGlyph := "┃"
	railWidth := ansi.StringWidth(railGlyph)
	contentWidth := width - railWidth
	background := lipgloss.Color("#1c1c1c")
	accent := targetColor(m.target)
	rail := lipgloss.NewStyle().Foreground(accent).Background(background)
	content := lipgloss.NewStyle().Background(background)
	textStyle := content.Foreground(lipgloss.Color("#f4f0ff"))
	mutedStyle := content.Foreground(lipgloss.Color("#a6a4b1"))

	inputWidth := max(1, contentWidth-2)
	wrapped := ansi.Wrap(m.input, inputWidth, " ")
	inputLines := strings.Split(wrapped, "\n")
	maxInputLines = max(1, maxInputLines)
	if len(inputLines) > maxInputLines {
		inputLines = inputLines[len(inputLines)-maxInputLines:]
	}
	blankRow := rail.Render(railGlyph) + content.Render(strings.Repeat(" ", contentWidth))
	rows := []string{blankRow}
	for _, line := range inputLines {
		input := " " + line + "▏"
		inputPadding := max(0, contentWidth-ansi.StringWidth(input))
		rows = append(rows, rail.Render(railGlyph)+textStyle.Render(input+strings.Repeat(" ", inputPadding)))
	}

	label := " " + targetLabel(m.target) + " "
	hints := " Tab target · Enter send · ? settings · Ctrl+C quit "
	remaining := max(0, contentWidth-lipgloss.Width(label))
	if lipgloss.Width(hints) > remaining {
		hints = " Tab target · Enter send · ? "
	}
	if lipgloss.Width(hints) > remaining {
		hints = ansi.Truncate(hints, remaining, "")
	}
	footerPadding := max(0, remaining-lipgloss.Width(hints))
	footer := rail.Render(railGlyph) + content.Foreground(accent).Bold(true).Render(label) +
		mutedStyle.Render(hints+strings.Repeat(" ", footerPadding))
	rows = append(rows, footer, blankRow)
	return rows
}

func targetLabel(target chat.Platform) string {
	if target == "all" {
		return "All platforms"
	}
	return platformLabel(target)
}

func targetColor(target chat.Platform) lipgloss.Color {
	if target == chat.Twitch {
		return lipgloss.Color("#ae83ff")
	}
	if target == chat.YouTube {
		return lipgloss.Color("#ff6262")
	}
	return lipgloss.Color("#9b8ac4")
}

func renderErrorMarker(status chat.Status) string {
	color := lipgloss.Color("#ff6262")
	if status.QuotaExceeded || chat.IsQuotaExceeded(status.ErrorDetail) || chat.IsQuotaExceeded(status.Text) {
		color = lipgloss.Color("#f2c94c")
	}
	return lipgloss.NewStyle().Foreground(color).Bold(true).Render(" (error)")
}

func (m model) errorTooltip(platform chat.Platform, detail string) string {
	background := lipgloss.Color("#18181b")
	red := lipgloss.Color("#ff6262")
	boxWidth := min(76, max(24, m.width-4))
	contentWidth := max(4, boxWidth-8)
	body := wrapParagraphs(detail, contentWidth)
	maxBody := max(1, m.height-8)
	if len(body) > maxBody {
		body = append(body[:max(1, maxBody-1)], "… details truncated …")
	}
	content := []string{
		lipgloss.NewStyle().Foreground(red).Bold(true).Render(platformLabel(platform) + " error"),
		"",
	}
	content = append(content, body...)
	content = append(content, "", lipgloss.NewStyle().Foreground(lipgloss.Color("#a6a4b1")).Render("Move away to close"))
	box := lipgloss.NewStyle().
		Width(contentWidth).
		Padding(1, 2).
		Foreground(lipgloss.Color("#f4f0ff")).
		Background(background).
		Border(lipgloss.RoundedBorder()).
		BorderForeground(red).
		Render(strings.Join(content, "\n"))
	return box
}

func overlayView(base, overlay string, width, height int) string {
	baseLines := strings.Split(base, "\n")
	for len(baseLines) < height {
		baseLines = append(baseLines, "")
	}
	overlayLines := strings.Split(overlay, "\n")
	boxWidth := 0
	for _, line := range overlayLines {
		boxWidth = max(boxWidth, ansi.StringWidth(line))
	}
	x := max(0, (width-boxWidth)/2)
	y := max(0, (height-len(overlayLines))/2)
	for i, popupLine := range overlayLines {
		rowIndex := y + i
		if rowIndex >= height || rowIndex >= len(baseLines) {
			break
		}
		baseLine := baseLines[rowIndex]
		left := ansi.Cut(baseLine, 0, x)
		leftWidth := ansi.StringWidth(left)
		if leftWidth < x {
			left += strings.Repeat(" ", x-leftWidth)
		}
		right := ansi.Cut(baseLine, x+boxWidth, width)
		baseLines[rowIndex] = left + "\x1b[0m" + popupLine + "\x1b[0m" + right
	}
	return strings.Join(baseLines, "\n")
}

func wrapParagraphs(text string, width int) []string {
	var lines []string
	for _, paragraph := range strings.Split(text, "\n") {
		wrapped := wrapText(paragraph, width)
		if len(wrapped) == 0 {
			lines = append(lines, "")
			continue
		}
		lines = append(lines, wrapped...)
	}
	return lines
}

func indicatorLabel(platform chat.Platform) string {
	if platform == "all" {
		return "All"
	}
	return platformLabel(platform)
}

func backgroundModeLabel(mode string) string {
	switch mode {
	case "full-width":
		return "Full width"
	case "full-screen":
		return "Full screen"
	default:
		return "Fit message"
	}
}

func platformIndicatorLabel(mode string) string {
	switch mode {
	case "bar":
		return "┃"
	case "name":
		return "Name"
	case "both":
		return "┃ + name"
	default:
		return "None"
	}
}

func platformIndicatorStyleLabel(style string) string {
	if style == "square" {
		return "Square rail"
	}
	return "Rounded rail"
}

func stackPositionLabel(position string) string {
	if position == "top" {
		return "Top down"
	}
	return "Bottom up"
}

func animationLabel(animation string) string {
	switch animation {
	case "fade":
		return "Fade"
	case "slide-left":
		return "Slide from left"
	case "slide-right":
		return "Slide from right"
	default:
		return "None"
	}
}

func messageTimeoutLabel(seconds int) string {
	switch {
	case seconds <= 0:
		return "Off"
	case seconds < 60:
		return fmt.Sprintf("%ds", seconds)
	case seconds%60 == 0:
		return fmt.Sprintf("%dm", seconds/60)
	default:
		return fmt.Sprintf("%dm%ds", seconds/60, seconds%60)
	}
}

func timeoutEditValue(seconds int) string {
	if seconds <= 0 {
		return ""
	}
	return messageTimeoutLabel(seconds)
}

func parseTimeoutInput(value string) (int, bool) {
	value = strings.ToLower(strings.TrimSpace(value))
	if value == "" || value == "0" || value == "off" || value == "none" {
		return 0, true
	}
	total, current, sawUnit := 0, "", false
	for _, r := range value {
		switch {
		case r >= '0' && r <= '9':
			current += string(r)
		case r == 's' || r == 'm' || r == 'h':
			if current == "" {
				return 0, false
			}
			n, err := strconv.Atoi(current)
			if err != nil {
				return 0, false
			}
			switch r {
			case 's':
				total += n
			case 'm':
				total += n * 60
			case 'h':
				total += n * 3600
			}
			current = ""
			sawUnit = true
		case r == ' ':
		default:
			return 0, false
		}
	}
	if current != "" {
		n, err := strconv.Atoi(current)
		if err != nil {
			return 0, false
		}
		total += n
	} else if !sawUnit {
		return 0, false
	}
	if total > 3600 {
		return 0, false
	}
	return total, true
}

func toggleLabel(enabled bool) string {
	if enabled {
		return "[x]"
	}
	return "[ ]"
}

func platformLabel(platform chat.Platform) string {
	if platform == chat.YouTube {
		return "YouTube"
	}
	if platform == chat.Twitch {
		return "Twitch"
	}
	return string(platform)
}

func wrapText(text string, width int) []string {
	if width < 1 {
		width = 1
	}
	runes := []rune(text)
	var lines []string
	for len(runes) > width {
		cut := width
		for i := width - 1; i > width*3/4; i-- {
			if runes[i] == ' ' || runes[i] == '\t' {
				cut = i + 1
				break
			}
		}
		lines = append(lines, string(runes[:cut]))
		runes = runes[cut:]
	}
	if len(runes) > 0 {
		lines = append(lines, string(runes))
	}
	return lines
}

func platformColor(platform chat.Platform) lipgloss.Color {
	if platform == chat.YouTube {
		return lipgloss.Color("#ff6262")
	}
	return lipgloss.Color("#ae83ff")
}
