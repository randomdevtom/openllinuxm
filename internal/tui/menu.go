package tui

import (
	"context"
	"fmt"
	"strings"
	"time"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"

	"github.com/randomdevtom/openllinuxm/internal/agent"
	"github.com/randomdevtom/openllinuxm/internal/llm"
)

// ---------------- main menu, settings, resume, prompt caches ----------------

// main menu entries
var menuItems = []string{"New chat", "Resume session", "Settings", "Quit"}

// settings rows (values are drawn by settingValue)
const (
	setEffort = iota
	setThink
	setYolo
	setModel
	setPrecache
	setCaches
	setBack
)

var settingNames = []string{"Harness effort", "Thinking", "Run commands without asking", "Model / server", "Precache system prompts", "Cached system prompts", "Back"}

var effortHelp = map[string]string{
	agent.EffortLow:    "a few sentences: who it is, act, be brief",
	agent.EffortMedium: "core rules for acting, editing and talking (default)",
	agent.EffortHigh:   "adds a workflow, tool tips, when to ask, honesty rule",
	agent.EffortXHigh:  "full do's and don'ts for long multi-step work",
}

// precacheMsg: one effort level's system prompt was read by the server (effort "" and err: gave up)
type precacheMsg struct {
	effort string
	err    error
}

// cachesMsg: Quarry's list of saved prompt prefixes
type cachesMsg struct {
	list []llm.PromptCache
	err  error
}

func (m *model) effort() string {
	if m.agent.Effort == "" {
		return agent.EffortMedium
	}
	return m.agent.Effort
}

func (m *model) openMenu() {
	m.mode, m.menuSel = modeMenu, 0
}

func (m *model) openSettings(from mode) {
	m.mode, m.setSel, m.settingsFrom = modeSettings, 0, from
}

// leave a menu screen: back to the chat when there is one to go back to, else the main menu
func (m *model) menuBack(to mode) {
	m.mode = to
	if to == modeChat {
		m.layout()
	}
}

func (m *model) menuKey(s string) (tea.Model, tea.Cmd) {
	switch m.mode {
	case modeMenu:
		switch s {
		case "ctrl+c", "ctrl+d", "q":
			return m, tea.Quit
		case "up", "k", "ctrl+p":
			m.menuSel = (m.menuSel - 1 + len(menuItems)) % len(menuItems)
		case "down", "j", "ctrl+n", "tab":
			m.menuSel = (m.menuSel + 1) % len(menuItems)
		case "esc":
			if len(m.agent.Messages()) > 1 {
				m.menuBack(modeChat)
			}
		case "enter":
			switch m.menuSel {
			case 0: // new chat
				m.blocks = nil
				m.agent.Reset()
				m.menuBack(modeChat)
				m.refresh(true)
			case 1:
				m.sessions = agent.ListSessions(40)
				m.mode, m.resumeSel = modeResume, 0
			case 2:
				m.openSettings(modeMenu)
			case 3:
				return m, tea.Quit
			}
		}
		return m, nil

	case modeResume:
		switch s {
		case "ctrl+c":
			return m, tea.Quit
		case "esc":
			m.mode = modeMenu
		case "up", "k", "ctrl+p":
			m.resumeSel = max(0, m.resumeSel-1)
		case "down", "j", "ctrl+n", "tab":
			m.resumeSel = min(len(m.sessions)-1, m.resumeSel+1)
		case "enter":
			if m.resumeSel < len(m.sessions) {
				if err := m.agent.Load(m.sessions[m.resumeSel].Path); err != nil {
					m.mode = modeChat
					m.fail("could not resume: " + err.Error())
					m.layout()
					return m, nil
				}
				m.blocks = nil
				m.replay()
				m.menuBack(modeChat)
				m.refresh(true)
			}
		}
		return m, nil

	case modeCaches:
		switch s {
		case "ctrl+c":
			return m, tea.Quit
		case "esc", "enter", "q":
			m.mode = modeSettings
		case "r":
			return m, m.loadCaches()
		}
		return m, nil

	case modeSettings:
		switch s {
		case "ctrl+c":
			return m, tea.Quit
		case "esc":
			m.menuBack(m.settingsFrom)
		case "up", "k", "ctrl+p":
			m.setSel = (m.setSel - 1 + len(settingNames)) % len(settingNames)
		case "down", "j", "ctrl+n", "tab":
			m.setSel = (m.setSel + 1) % len(settingNames)
		case "left", "h":
			if m.setSel == setEffort {
				m.cycleEffort(-1)
			}
		case "right", "l":
			if m.setSel == setEffort {
				m.cycleEffort(1)
			}
		case "enter", " ":
			switch m.setSel {
			case setEffort:
				m.cycleEffort(1)
			case setThink:
				m.agent.Think = !m.agent.Think
				m.cfg.Think = m.agent.Think
				m.cfg.Save()
			case setYolo:
				m.agent.Yolo = !m.agent.Yolo
			case setModel:
				m.mode, m.pickSel, m.pickFilter = modePick, 0, ""
				m.pickBack = modeSettings
				return m, func() tea.Msg {
					ctx, cancel := context.WithTimeout(context.Background(), 4*time.Second)
					defer cancel()
					return serversMsg(llm.Discover(ctx, []string{m.cfg.URL}))
				}
			case setPrecache:
				return m, m.startPrecache()
			case setCaches:
				m.mode, m.caches, m.cachesErr = modeCaches, nil, ""
				return m, m.loadCaches()
			case setBack:
				m.menuBack(m.settingsFrom)
			}
		}
		return m, nil
	}
	return m, nil
}

func (m *model) cycleEffort(d int) {
	i := 0
	for j, e := range agent.Efforts {
		if e == m.effort() {
			i = j
		}
	}
	e := agent.Efforts[(i+d+len(agent.Efforts))%len(agent.Efforts)]
	m.setEffort(e)
}

// setEffort saves the level; it applies now if the chat is empty, else from the next chat
func (m *model) setEffort(e string) bool {
	now := m.agent.SetEffort(e)
	m.cfg.Effort = e
	m.cfg.Save()
	return now
}

func (m *model) startPrecache() tea.Cmd {
	if m.busy || m.precaching {
		m.precacheNote = "busy: try again when the current reply is done"
		return nil
	}
	if m.agent.Srv == nil || m.agent.Srv.Kind != "quarry" {
		m.precacheNote = "precaching needs Quarry"
		return nil
	}
	m.precaching, m.precacheDone, m.precacheNote = true, nil, "reading the system prompts…"
	a := m.agent
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Minute)
		defer cancel()
		a.Precache(ctx, func(e string, err error) { a.Send(precacheMsg{e, err}) })
		a.Send(precacheMsg{"", nil}) // finished
	}()
	return nil
}

func (m *model) onPrecache(msg precacheMsg) {
	if msg.effort == "" {
		m.precaching = false
		if msg.err != nil {
			m.precacheNote = "failed: " + msg.err.Error()
		} else {
			m.precacheNote = fmt.Sprintf("done: %s", strings.Join(m.precacheDone, ", "))
		}
		return
	}
	if msg.err != nil {
		m.precacheNote = msg.effort + " failed: " + msg.err.Error()
		return
	}
	m.precacheDone = append(m.precacheDone, msg.effort)
	m.precacheNote = fmt.Sprintf("cached %d/%d: %s", len(m.precacheDone), len(agent.Efforts), strings.Join(m.precacheDone, ", "))
}

func (m *model) loadCaches() tea.Cmd {
	srv := m.agent.Srv
	return func() tea.Msg {
		if srv == nil || srv.Kind != "quarry" {
			return cachesMsg{nil, fmt.Errorf("the prompt cache list needs Quarry")}
		}
		ctx, cancel := context.WithTimeout(context.Background(), 4*time.Second)
		defer cancel()
		l, err := srv.PromptCaches(ctx)
		return cachesMsg{l, err}
	}
}

// ---------------- drawing ----------------

func (m *model) menuBox(rows []string) string {
	return lipgloss.Place(m.w, m.h, lipgloss.Center, lipgloss.Center,
		lipgloss.NewStyle().Border(lipgloss.RoundedBorder()).BorderForeground(cAccent).Padding(1, 3).Width(min(m.w-2, 84)).
			Render(strings.Join(rows, "\n")))
}

func (m *model) menuLine(sel bool, text, note string) string {
	if sel {
		l := lipgloss.NewStyle().Foreground(cAccent).Render("❯ " + text)
		if note != "" {
			l += "  " + sText.Render(note)
		}
		return l
	}
	l := "  " + sText.Render(text)
	if note != "" {
		l += "  " + sDim.Render(note)
	}
	return l
}

func (m *model) mainMenu() string {
	tux := []string{"    .--.    ", "   |o_o |   ", "   |:_/ |   ", "  //   \\ \\  ", " (|     | ) ", "/'\\_   _/`\\", "\\___)=(___/ "}
	var art []string
	for i, l := range tux {
		art = append(art, lipgloss.NewStyle().Foreground(lipgloss.Color(palette[i%len(palette)])).Render(l))
	}
	head := lipgloss.JoinHorizontal(lipgloss.Center, strings.Join(art, "\n"), "   ",
		lipgloss.JoinVertical(lipgloss.Left,
			gradient("openLLinuxM", true)+sDim.Render("  v"+Version),
			sDim.Render("local AI · Linux soul"),
			"",
			sDim.Render("model  ")+m.modelLabel(),
			sDim.Render("effort ")+sText.Render(m.effort()),
		))
	rows := []string{head, ""}
	for i, it := range menuItems {
		rows = append(rows, m.menuLine(i == m.menuSel, it, ""))
	}
	hint := "↑↓ move · enter select"
	if len(m.agent.Messages()) > 1 {
		hint += " · esc back to the chat"
	}
	rows = append(rows, "", sFaint.Render(hint))
	return m.menuBox(rows)
}

func (m *model) settingValue(i int) string {
	onoff := map[bool]string{true: "on", false: "off"}
	switch i {
	case setEffort:
		return "‹ " + m.effort() + " ›  " + effortHelp[m.effort()]
	case setThink:
		return onoff[m.agent.Think]
	case setYolo:
		return onoff[m.agent.Yolo]
	case setModel:
		if m.agent.Srv == nil {
			return "none"
		}
		return strings.TrimSuffix(m.agent.Model, ".gguf") + " @ " + m.agent.Srv.Name
	case setPrecache:
		if m.precacheNote != "" {
			return m.precacheNote
		}
		return "all 4 effort levels, current model"
	case setCaches:
		return "which models have one saved"
	}
	return ""
}

func (m *model) settingsView() string {
	rows := []string{gradient("◆ Settings", true), ""}
	for i, n := range settingNames {
		rows = append(rows, m.menuLine(i == m.setSel, fmt.Sprintf("%-28s", n), m.settingValue(i)))
	}
	note := "effort changes apply to new chats (a started chat keeps its prompt)"
	rows = append(rows, "", sFaint.Render(note), sFaint.Render("↑↓ move · enter change · ←→ effort · esc back"))
	return m.menuBox(rows)
}

func (m *model) resumeView() string {
	rows := []string{gradient("◆ Resume a session", true), ""}
	if len(m.sessions) == 0 {
		rows = append(rows, sDim.Render("no saved sessions"))
	}
	// one line per session, never wrapped: the box is at most 84 wide (border 2, padding 6)
	inner := min(m.w-2, 84) - 8
	// rows that fit: screen height minus box border/padding, title, blank lines and footer
	vis := max(3, min(len(m.sessions), m.h-12))
	start := 0
	if m.resumeSel >= vis {
		start = m.resumeSel - vis + 1
	}
	for i := start; i < len(m.sessions) && i < start+vis; i++ {
		s := m.sessions[i]
		note := fmt.Sprintf("%s · %d msgs", s.Saved.Format("Jan 2 15:04"), s.N)
		if dir := agent.Tildify(s.Dir); len(note)+3+len(dir) <= inner/2 {
			note += " · " + dir
		}
		title := truncate(s.Title, max(10, inner-4-len([]rune(note))))
		rows = append(rows, m.menuLine(i == m.resumeSel, title, note))
	}
	foot := "↑↓ move · enter resume · esc back"
	if len(m.sessions) > vis {
		foot = fmt.Sprintf("%d/%d · ", m.resumeSel+1, len(m.sessions)) + foot
	}
	rows = append(rows, "", sFaint.Render(foot))
	return m.menuBox(rows)
}

func (m *model) cachesView() string {
	rows := []string{gradient("◆ Cached system prompts", true), sDim.Render("saved by Quarry on disk; pinned ones are never dropped"), ""}
	switch {
	case m.cachesErr != "":
		rows = append(rows, sWarnText.Render(m.cachesErr))
	case m.caches == nil:
		rows = append(rows, sDim.Render("loading…"))
	default:
		// one line per model: pinned system prompts (count, sizes) and other saved chats
		type agg struct {
			current      bool
			pins, others int
			pinTok       []string
			mb           float64
			newest       float64
		}
		order := []string{}
		by := map[string]*agg{}
		for _, c := range m.caches {
			a := by[c.Model]
			if a == nil {
				a = &agg{newest: c.AgeS}
				by[c.Model] = a
				order = append(order, c.Model)
			}
			a.current = a.current || c.Current
			a.mb += c.MB
			if c.AgeS < a.newest {
				a.newest = c.AgeS
			}
			if c.Pinned {
				a.pins++
				a.pinTok = append(a.pinTok, kfmt(c.Tokens))
			} else {
				a.others++
			}
		}
		if len(order) == 0 {
			rows = append(rows, sDim.Render("nothing saved yet"))
		}
		for _, name := range order {
			a := by[name]
			label := strings.TrimSuffix(name, ".gguf")
			if a.current {
				label += " (running)"
			}
			rows = append(rows, sText.Render(truncate(label, 70)))
			sys := "no system prompt cached"
			if a.pins > 0 {
				sys = fmt.Sprintf("%d system prompt(s): %s tokens", a.pins, strings.Join(a.pinTok, ", "))
			}
			rows = append(rows, sDim.Render(fmt.Sprintf("    %s · %d saved chat(s) · %.0f MB · newest %s ago",
				sys, a.others, a.mb, (time.Duration(a.newest)*time.Second).Round(time.Minute))))
		}
	}
	rows = append(rows, "", sFaint.Render("r refresh · esc back"))
	return m.menuBox(rows)
}
