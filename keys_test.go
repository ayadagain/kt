package main

import (
	"context"
	"testing"

	tea "github.com/charmbracelet/bubbletea"
)

func key(s string) tea.KeyMsg {
	switch s {
	case "down":
		return tea.KeyMsg{Type: tea.KeyDown}
	case "up":
		return tea.KeyMsg{Type: tea.KeyUp}
	}
	return tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune(s)}
}

// Regression: with no forwards, down then x used to index fwds[-1] and panic.
func TestForwardsScreenWithNoForwards(t *testing.T) {
	m := newModel(scope{})
	m.mode = modeForwards
	for _, k := range []string{"down", "j", "j", "x", "d", "up", "k", "x"} {
		m.fwdKey(key(k))
		if m.fwdCur < 0 {
			t.Fatalf("cursor went negative after %q: %d", k, m.fwdCur)
		}
	}
}

func TestForwardsScreenStopsSelected(t *testing.T) {
	m := newModel(scope{})
	m.mode = modeForwards
	stopped := 0
	for i := 0; i < 3; i++ {
		_, cancel := context.WithCancel(context.Background())
		m.fwds = append(m.fwds, &forward{target: "svc/a", cancel: func() { stopped++; cancel() }})
	}
	m.fwdKey(key("down"))
	m.fwdKey(key("x"))
	if len(m.fwds) != 2 || stopped != 1 {
		t.Fatalf("want 2 forwards left and 1 stopped, got %d / %d", len(m.fwds), stopped)
	}
	for i := 0; i < 5; i++ {
		m.fwdKey(key("x"))
	}
	if len(m.fwds) != 0 || m.fwdCur != 0 {
		t.Fatalf("want empty list and cursor 0, got %d / %d", len(m.fwds), m.fwdCur)
	}
}
