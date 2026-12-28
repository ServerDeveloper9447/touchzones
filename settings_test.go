//go:build linux

package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	tea "github.com/charmbracelet/bubbletea"
)

func keyMsg(k string) tea.KeyMsg {
	switch k {
	case "enter":
		return tea.KeyMsg{Type: tea.KeyEnter}
	case "esc":
		return tea.KeyMsg{Type: tea.KeyEsc}
	case "up":
		return tea.KeyMsg{Type: tea.KeyUp}
	case "down":
		return tea.KeyMsg{Type: tea.KeyDown}
	case "left":
		return tea.KeyMsg{Type: tea.KeyLeft}
	case "right":
		return tea.KeyMsg{Type: tea.KeyRight}
	case " ":
		return tea.KeyMsg{Type: tea.KeySpace, Runes: []rune{' '}}
	case "ctrl+c":
		return tea.KeyMsg{Type: tea.KeyCtrlC}
	default:
		return tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune(k)}
	}
}

func TestSettingsModelNavigationAndToggleMode(t *testing.T) {
	tempDir := t.TempDir()
	cfgPath := filepath.Join(tempDir, "touchzones.conf")
	initial := "edge = 0.06\nleft_mode = while_swiping\ntap_4 =\n"
	if err := os.WriteFile(cfgPath, []byte(initial), 0644); err != nil {
		t.Fatalf("write failed: %v", err)
	}

	entries, err := readConfigEntries(cfgPath)
	if err != nil {
		t.Fatalf("readConfigEntries failed: %v", err)
	}

	m := newSettingsModel(cfgPath, entries)

	// Move down to left_mode
	next, _ := m.Update(keyMsg("j"))
	m = next.(settingsModel)
	if m.cursor != 1 {
		t.Fatalf("expected cursor 1, got %d", m.cursor)
	}

	// Toggle mode with enter
	next, _ = m.Update(keyMsg("enter"))
	m = next.(settingsModel)
	if m.entries[1].value != "after_swipe" {
		t.Fatalf("expected after_swipe, got %q", m.entries[1].value)
	}
	if !m.changed {
		t.Fatalf("expected changed=true after toggling mode")
	}

	// Toggle back with space
	next, _ = m.Update(keyMsg(" "))
	m = next.(settingsModel)
	if m.entries[1].value != "while_swiping" {
		t.Fatalf("expected while_swiping, got %q", m.entries[1].value)
	}

	// Toggle again with right arrow and verify persisted to disk
	next, _ = m.Update(keyMsg("right"))
	m = next.(settingsModel)
	data, err := os.ReadFile(cfgPath)
	if err != nil {
		t.Fatalf("read failed: %v", err)
	}
	if !strings.Contains(string(data), "left_mode = after_swipe\n") {
		t.Fatalf("expected updated mode on disk, got:\n%s", string(data))
	}
}

func TestSettingsModelInlineEditAndCancel(t *testing.T) {
	tempDir := t.TempDir()
	cfgPath := filepath.Join(tempDir, "touchzones.conf")
	initial := "edge = 0.06\ntap_4 =\n"
	if err := os.WriteFile(cfgPath, []byte(initial), 0644); err != nil {
		t.Fatalf("write failed: %v", err)
	}

	entries, err := readConfigEntries(cfgPath)
	if err != nil {
		t.Fatalf("readConfigEntries failed: %v", err)
	}

	m := newSettingsModel(cfgPath, entries)

	// Start editing edge, modify, then cancel with esc
	next, _ := m.Update(keyMsg("enter"))
	m = next.(settingsModel)
	if !m.editing {
		t.Fatalf("expected editing=true")
	}
	m.input.SetValue("0.10")
	next, _ = m.Update(keyMsg("esc"))
	m = next.(settingsModel)
	if m.editing {
		t.Fatalf("expected editing=false after esc")
	}
	if m.entries[0].value != "0.06" || m.changed {
		t.Fatalf("expected unchanged value after cancel, got %q changed=%v", m.entries[0].value, m.changed)
	}

	// Edit edge and save with enter
	next, _ = m.Update(keyMsg("enter"))
	m = next.(settingsModel)
	m.input.SetValue("0.09")
	next, _ = m.Update(keyMsg("enter"))
	m = next.(settingsModel)
	if m.editing {
		t.Fatalf("expected editing=false after save")
	}
	if m.entries[0].value != "0.09" || !m.changed {
		t.Fatalf("expected saved value 0.09 and changed=true, got %q changed=%v", m.entries[0].value, m.changed)
	}

	data, err := os.ReadFile(cfgPath)
	if err != nil {
		t.Fatalf("read failed: %v", err)
	}
	if !strings.Contains(string(data), "edge = 0.09\n") {
		t.Fatalf("expected updated edge on disk, got:\n%s", string(data))
	}
}

func TestSettingsModelQuitAndEmpty(t *testing.T) {
	m := newSettingsModel("/tmp/touchzones.conf", nil)
	view := m.View()
	if !strings.Contains(view, "No configuration options found.") {
		t.Fatalf("expected empty state message, got:\n%s", view)
	}

	_, cmd := m.Update(keyMsg("q"))
	if cmd == nil {
		t.Fatalf("expected quit cmd on 'q'")
	}
	if _, ok := cmd().(tea.QuitMsg); !ok {
		t.Fatalf("expected tea.QuitMsg")
	}
}

func TestSettingsModelScrollsOnSmallWindow(t *testing.T) {
	entries := []configEntry{
		{key: "k1", value: "v1"},
		{key: "k2", value: "v2"},
		{key: "k3", value: "v3"},
		{key: "k4", value: "v4"},
		{key: "k5", value: "v5"},
	}
	m := newSettingsModel("/tmp/touchzones.conf", entries)
	next, _ := m.Update(tea.WindowSizeMsg{Width: 60, Height: 10}) // visibleRows = 3
	m = next.(settingsModel)

	for range 4 {
		next, _ = m.Update(keyMsg("down"))
		m = next.(settingsModel)
	}
	if m.cursor != 4 {
		t.Fatalf("expected cursor 4, got %d", m.cursor)
	}
	if m.offset != 2 {
		t.Fatalf("expected offset 2, got %d", m.offset)
	}
	view := m.View()
	if !strings.Contains(view, "k5") || strings.Contains(view, "k1") {
		t.Fatalf("expected scrolled view showing k3-k5, got:\n%s", view)
	}
}
