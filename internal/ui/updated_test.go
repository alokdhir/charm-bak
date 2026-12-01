package ui

import (
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"

	"charm-bak/internal/backup"
)

func TestVersionNewer(t *testing.T) {
	for _, c := range []struct {
		a, b string
		want bool
	}{
		{"0.9.0", "0.8.0", true},
		{"0.10.0", "0.9.1", true},
		{"1.0", "0.99.99", true},
		{"0.8.1", "0.8", true},
		{"0.8.0", "0.8.0", false},
		{"0.8", "0.8.0", false},
		{"0.7.9", "0.8.0", false},
		{"dev", "0.8.0", false},
		{"0.9.0", "dev", false},
		{"", "0.8.0", false},
	} {
		if got := versionNewer(c.a, c.b); got != c.want {
			t.Errorf("versionNewer(%q, %q) = %v, want %v", c.a, c.b, got, c.want)
		}
	}
}

// versionedFake is the fixture repo with the socket client's versions.
type versionedFake struct {
	*backup.Fake
	ours, theirs string
}

func (v *versionedFake) ClientVersion() string { return v.ours }
func (v *versionedFake) AppVersion() string    { return v.theirs }

func TestRestartOfferedOncePerNewerDaemon(t *testing.T) {
	repo := &versionedFake{Fake: backup.NewFake(testNow), ours: "0.8.0", theirs: "0.8.0"}
	a := NewApp(repo, func() time.Time { return testNow })
	a.Update(tea.WindowSizeMsg{Width: 140, Height: 40})
	drain(a, a.Init())
	if c, ok := a.modal.(*confirm); ok && c.answers[0] == "Restart TUI" {
		t.Fatal("asked to restart with the daemon on the TUI's own version")
	}

	// The app was updated underneath: the next status (after the
	// reconnect) brings the question.
	repo.theirs = "0.9.0"
	drain(a, a.loadStatus())
	c, ok := a.modal.(*confirm)
	if !ok || c.answers[0] != "Restart TUI" {
		t.Fatalf("modal %T, want the restart question", a.modal)
	}
	// Later: not asked again for the same version.
	a.Update(tea.KeyPressMsg{Code: tea.KeyEscape})
	drain(a, a.loadStatus())
	if c, ok := a.modal.(*confirm); ok && c.answers[0] == "Restart TUI" {
		t.Fatal("asked again for 0.9.0 after Later")
	}
	if a.restart {
		t.Fatal("Later set restart")
	}

	// A later version asks again; Restart quits to start over.
	repo.theirs = "0.9.1"
	drain(a, a.loadStatus())
	c, ok = a.modal.(*confirm)
	if !ok || c.answers[0] != "Restart TUI" {
		t.Fatalf("modal %T, want the restart question for 0.9.1", a.modal)
	}
	_, cmd := a.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	if !a.restart || cmd == nil {
		t.Fatal("Restart TUI didn't quit to restart")
	}
	if _, ok := cmd().(tea.QuitMsg); !ok {
		t.Fatal("Restart TUI's command isn't Quit")
	}

	// An older daemon (the TUI came from a newer build) never asks.
	repo.theirs, a.updateAsked, a.modal = "0.7.0", "", nil
	drain(a, a.loadStatus())
	if c, ok := a.modal.(*confirm); ok && c.answers[0] == "Restart TUI" {
		t.Fatal("asked to restart for an older daemon")
	}
}
