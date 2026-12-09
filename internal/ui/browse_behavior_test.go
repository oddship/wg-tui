package ui

import (
	"errors"
	"os/exec"
	"testing"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/oddship/wg-tui/internal/api"
	"github.com/oddship/wg-tui/internal/cache"
	cfgpkg "github.com/oddship/wg-tui/internal/config"
	sshpkg "github.com/oddship/wg-tui/internal/ssh"
)

func TestSearchFocusedOnStartup(t *testing.T) {
	snapshot := cache.Snapshot{Targets: []api.Target{{Name: "alpha"}, {Name: "beta"}}}
	next, _ := New("test").handleLoaded(loadedMsg{cfg: cfgpkg.Default(), snapshot: snapshot})
	m := next.(Model)
	if !m.searchFocused {
		t.Fatal("search should be focused on startup")
	}
	m = pressKey(t, m, tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("q")})
	if m.searchBox.Value() != "q" {
		t.Fatalf("typed key should reach search, got %q", m.searchBox.Value())
	}
}

func TestCtrlJKMoveSelectionWhileSearching(t *testing.T) {
	m := newPagingModel(t, 5)
	m.focusSearch("")
	m.selected = 0
	m = pressKey(t, m, tea.KeyMsg{Type: tea.KeyCtrlJ})
	m = pressKey(t, m, tea.KeyMsg{Type: tea.KeyCtrlJ})
	if m.selected != 2 {
		t.Fatalf("ctrl+j should move down, selected=%d", m.selected)
	}
	m = pressKey(t, m, tea.KeyMsg{Type: tea.KeyCtrlK})
	if m.selected != 1 {
		t.Fatalf("ctrl+k should move up, selected=%d", m.selected)
	}
	if !m.searchFocused || m.searchBox.Value() != "" {
		t.Fatal("ctrl+j/k should not leave or edit search")
	}
}

func TestQuitAfterSSH(t *testing.T) {
	failed := exec.Command("sh", "-c", "exit 255").Run()
	remoteFailed := exec.Command("sh", "-c", "exit 1").Run()
	for _, tc := range []struct {
		name     string
		enabled  bool
		err      error
		wantQuit bool
	}{
		{"disabled", false, nil, false},
		{"clean logout", true, nil, true},
		{"remote non-zero exit", true, remoteFailed, true},
		{"ssh failure", true, failed, false},
		{"launch failure", true, errors.New("no tty"), false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			m := newPagingModel(t, 1)
			m.cfg.UI.QuitAfterSSH = tc.enabled
			_, cmd := m.handleSSHFinished(sshpkg.ExecFinishedMsg{Err: tc.err})
			quit := false
			if cmd != nil {
				_, quit = cmd().(tea.QuitMsg)
			}
			if quit != tc.wantQuit {
				t.Fatalf("quit=%v, want %v", quit, tc.wantQuit)
			}
		})
	}
}
