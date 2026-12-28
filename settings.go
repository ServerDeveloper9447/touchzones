//go:build linux

package main

import (
	"bufio"
	"fmt"
	"log"
	"os"
	"strings"
	"syscall"

	"github.com/charmbracelet/bubbles/textinput"
	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"
)

type configEntry struct {
	key   string
	value string
}

func isModeKey(key string) bool {
	return key == "left_mode" || key == "right_mode" || key == "top_mode"
}

func nextModeValue(current string) string {
	if current == "after_swipe" {
		return "while_swiping"
	}
	return "after_swipe"
}

func readConfigEntries(configPath string) ([]configEntry, error) {
	data, err := os.ReadFile(configPath)
	if err != nil {
		return nil, err
	}
	var entries []configEntry
	scn := bufio.NewScanner(strings.NewReader(string(data)))
	for scn.Scan() {
		if key, val, ok := parseConfigLine(scn.Text()); ok {
			entries = append(entries, configEntry{key: key, value: val})
		}
	}
	return entries, scn.Err()
}

func updateConfigEntry(configPath, key, newValue string) error {
	data, err := os.ReadFile(configPath)
	if err != nil {
		return err
	}
	lines := strings.Split(string(data), "\n")
	updated := false
	formatted := key + " ="
	if newValue != "" {
		formatted = fmt.Sprintf("%s = %s", key, newValue)
	}
	for i, line := range lines {
		if k, _, ok := parseConfigLine(line); ok && k == key {
			lines[i] = formatted
			updated = true
			break
		}
	}
	if !updated {
		if len(lines) > 0 && lines[len(lines)-1] == "" {
			lines[len(lines)-1] = formatted
			lines = append(lines, "")
		} else {
			lines = append(lines, formatted)
		}
	}
	return os.WriteFile(configPath, []byte(strings.Join(lines, "\n")), 0644)
}

var (
	titleStyle    = lipgloss.NewStyle().Bold(true).Foreground(lipgloss.Color("6"))
	subtitleStyle = lipgloss.NewStyle().Foreground(lipgloss.Color("8"))
	cursorStyle   = lipgloss.NewStyle().Bold(true).Foreground(lipgloss.Color("6"))
	keyStyle      = lipgloss.NewStyle().Foreground(lipgloss.Color("7"))
	selectedStyle = lipgloss.NewStyle().Bold(true).Foreground(lipgloss.Color("15"))
	valueStyle    = lipgloss.NewStyle().Foreground(lipgloss.Color("7"))
	modeStyle     = lipgloss.NewStyle().Foreground(lipgloss.Color("3"))
	emptyStyle    = lipgloss.NewStyle().Foreground(lipgloss.Color("8")).Italic(true)
	savedStyle    = lipgloss.NewStyle().Foreground(lipgloss.Color("2"))
	errStyle      = lipgloss.NewStyle().Foreground(lipgloss.Color("1"))
	helpStyle     = lipgloss.NewStyle().Foreground(lipgloss.Color("8"))
)

type settingsModel struct {
	configPath string
	entries    []configEntry
	cursor     int
	offset     int
	width      int
	height     int
	editing    bool
	input      textinput.Model
	status     string
	statusErr  bool
	changed    bool
	maxKeyLen  int
}

func newSettingsModel(configPath string, entries []configEntry) settingsModel {
	ti := textinput.New()
	ti.Prompt = ""
	ti.CharLimit = 512

	maxKeyLen := 0
	for _, e := range entries {
		if len(e.key) > maxKeyLen {
			maxKeyLen = len(e.key)
		}
	}

	return settingsModel{
		configPath: configPath,
		entries:    entries,
		input:      ti,
		maxKeyLen:  maxKeyLen,
	}
}

func (m settingsModel) Init() tea.Cmd {
	return nil
}

func (m settingsModel) visibleRows() int {
	if m.height <= 0 {
		return len(m.entries)
	}
	// Reserve lines for header (2), blank (1), status (1), blank (1), help (1), padding (1).
	rows := m.height - 7
	if rows < 3 {
		rows = 3
	}
	if len(m.entries) > 0 && rows > len(m.entries) {
		rows = len(m.entries)
	}
	return rows
}

func (m *settingsModel) ensureVisible() {
	rows := m.visibleRows()
	if rows <= 0 {
		m.offset = 0
		return
	}
	if m.cursor < m.offset {
		m.offset = m.cursor
	}
	if m.cursor >= m.offset+rows {
		m.offset = m.cursor - rows + 1
	}
	if m.offset < 0 {
		m.offset = 0
	}
	maxOffset := max(len(m.entries)-rows, 0)
	if m.offset > maxOffset {
		m.offset = maxOffset
	}
}

func (m *settingsModel) saveEntry(idx int, newVal string) {
	entry := &m.entries[idx]
	if newVal == entry.value {
		m.status = ""
		m.statusErr = false
		return
	}
	if err := updateConfigEntry(m.configPath, entry.key, newVal); err != nil {
		m.status = fmt.Sprintf("Error saving %s: %v", entry.key, err)
		m.statusErr = true
		return
	}
	entry.value = newVal
	m.changed = true
	if newVal == "" {
		m.status = fmt.Sprintf("Cleared %s", entry.key)
	} else {
		m.status = fmt.Sprintf("Saved %s = %s", entry.key, newVal)
	}
	m.statusErr = false
}

func (m settingsModel) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	switch msg := msg.(type) {
	case tea.WindowSizeMsg:
		m.width = msg.Width
		m.height = msg.Height
		if m.width > 0 {
			inputWidth := m.width - m.maxKeyLen - 8
			if inputWidth < 20 {
				inputWidth = 20
			}
			m.input.Width = inputWidth
		}
		m.ensureVisible()
		return m, nil

	case tea.KeyMsg:
		if m.editing {
			switch msg.String() {
			case "ctrl+c":
				return m, tea.Quit
			case "esc":
				m.editing = false
				m.input.Blur()
				m.status = ""
				m.statusErr = false
				return m, nil
			case "enter":
				newVal := strings.TrimSpace(m.input.Value())
				m.saveEntry(m.cursor, newVal)
				m.editing = false
				m.input.Blur()
				return m, nil
			}
			var cmd tea.Cmd
			m.input, cmd = m.input.Update(msg)
			return m, cmd
		}

		switch msg.String() {
		case "ctrl+c", "q", "esc":
			return m, tea.Quit
		case "up", "k":
			if m.cursor > 0 {
				m.cursor--
				m.ensureVisible()
			}
		case "down", "j":
			if m.cursor < len(m.entries)-1 {
				m.cursor++
				m.ensureVisible()
			}
		case "home", "g":
			m.cursor = 0
			m.ensureVisible()
		case "end", "G":
			if len(m.entries) > 0 {
				m.cursor = len(m.entries) - 1
				m.ensureVisible()
			}
		case "left", "right", "h", "l", " ":
			if len(m.entries) == 0 {
				return m, nil
			}
			entry := m.entries[m.cursor]
			if isModeKey(entry.key) {
				m.saveEntry(m.cursor, nextModeValue(entry.value))
			}
		case "enter":
			if len(m.entries) == 0 {
				return m, nil
			}
			entry := m.entries[m.cursor]
			if isModeKey(entry.key) {
				m.saveEntry(m.cursor, nextModeValue(entry.value))
				return m, nil
			}
			m.editing = true
			m.status = ""
			m.statusErr = false
			m.input.SetValue(entry.value)
			m.input.CursorEnd()
			return m, m.input.Focus()
		}
	}

	if m.editing {
		var cmd tea.Cmd
		m.input, cmd = m.input.Update(msg)
		return m, cmd
	}
	return m, nil
}

func truncateText(s string, maxLen int) string {
	if maxLen <= 0 {
		return s
	}
	r := []rune(s)
	if len(r) <= maxLen {
		return s
	}
	if maxLen <= 3 {
		return string(r[:maxLen])
	}
	return string(r[:maxLen-3]) + "..."
}

func (m settingsModel) View() string {
	var b strings.Builder

	b.WriteString(titleStyle.Render("touchzones Settings"))
	b.WriteByte('\n')
	b.WriteString(subtitleStyle.Render(m.configPath))
	b.WriteString("\n\n")

	if len(m.entries) == 0 {
		b.WriteString(emptyStyle.Render("No configuration options found."))
		b.WriteString("\n\n")
		b.WriteString(helpStyle.Render("q: quit"))
		b.WriteByte('\n')
		return b.String()
	}

	rows := m.visibleRows()
	end := min(m.offset+rows, len(m.entries))
	maxValWidth := 0
	if m.width > 0 {
		maxValWidth = m.width - m.maxKeyLen - 6
		if maxValWidth < 10 {
			maxValWidth = 10
		}
	}

	for i := m.offset; i < end; i++ {
		e := m.entries[i]
		paddedKey := e.key + strings.Repeat(" ", m.maxKeyLen-len(e.key))

		if i == m.cursor {
			b.WriteString(cursorStyle.Render("> "))
			b.WriteString(selectedStyle.Render(paddedKey))
			b.WriteString("  ")
			if m.editing {
				b.WriteString(m.input.View())
			} else if e.value == "" {
				b.WriteString(emptyStyle.Render("(unset)"))
			} else if isModeKey(e.key) {
				b.WriteString(modeStyle.Render(e.value))
			} else {
				b.WriteString(selectedStyle.Render(truncateText(e.value, maxValWidth)))
			}
		} else {
			b.WriteString("  ")
			b.WriteString(keyStyle.Render(paddedKey))
			b.WriteString("  ")
			if e.value == "" {
				b.WriteString(emptyStyle.Render("(unset)"))
			} else if isModeKey(e.key) {
				b.WriteString(modeStyle.Render(e.value))
			} else {
				b.WriteString(valueStyle.Render(truncateText(e.value, maxValWidth)))
			}
		}
		b.WriteByte('\n')
	}

	if m.offset > 0 || end < len(m.entries) {
		b.WriteString(subtitleStyle.Render(fmt.Sprintf("  (%d-%d of %d)", m.offset+1, end, len(m.entries))))
		b.WriteByte('\n')
	}

	b.WriteByte('\n')
	if m.status != "" {
		if m.statusErr {
			b.WriteString(errStyle.Render(m.status))
		} else {
			b.WriteString(savedStyle.Render(m.status))
		}
		b.WriteByte('\n')
	}

	if m.editing {
		b.WriteString(helpStyle.Render("enter: save  •  esc: cancel  •  ctrl+c: quit"))
	} else {
		b.WriteString(helpStyle.Render("↑/↓ or j/k: navigate  •  enter: edit / toggle mode  •  q: quit"))
	}
	b.WriteByte('\n')

	return b.String()
}

func runSettings(configPath string) error {
	if _, _, err := initConfig(configPath); err != nil {
		return fmt.Errorf("preparing config: %w", err)
	}

	entries, err := readConfigEntries(configPath)
	if err != nil {
		return fmt.Errorf("reading config: %w", err)
	}

	p := tea.NewProgram(newSettingsModel(configPath, entries), tea.WithAltScreen())
	finalModel, err := p.Run()
	if err != nil {
		return fmt.Errorf("running settings UI: %w", err)
	}

	if m, ok := finalModel.(settingsModel); ok && m.changed {
		if pid, err := getRunningPID(configDir); err == nil {
			if err := syscall.Kill(pid, syscall.SIGHUP); err != nil {
				log.Printf("Warning: failed to send reload signal to PID %d: %v\n", pid, err)
			} else {
				fmt.Printf("Sent reload signal to touchzones (PID %d)\n", pid)
			}
		}
	}
	return nil
}
