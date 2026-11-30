package ui

import (
	tea "charm.land/bubbletea/v2"
	"strings"
	"testing"

	"github.com/charmbracelet/x/ansi"
)

func TestFilterSources(t *testing.T) {
	a := newTestApp(t, 140, 30)
	press(a, "/")
	typeText(a, "TAX") // case doesn't matter
	rows := a.srcRows()
	if len(rows) != 2 || !rows[0].header() || a.sources[rows[1].src].Name != "taxes" {
		t.Fatalf("rows = %+v, want the header and taxes", rows)
	}
	if s, _ := a.selSource(); s.Name != "taxes" || a.snapsFor != sourceKey(s) {
		t.Errorf("selected %q (snapshots for %q), want taxes and its snapshots", s.Name, a.snapsFor)
	}
	press(a, "enter")
	if a.filterTyping || a.srcFilter != "TAX" {
		t.Fatalf("after enter: typing %v, filter %q", a.filterTyping, a.srcFilter)
	}
	press(a, "esc")
	if a.srcFilter != "" || len(a.srcRows()) != 5 {
		t.Errorf("esc: filter %q, %d rows, want none and all 5", a.srcFilter, len(a.srcRows()))
	}
	if s, _ := a.selSource(); s.Name != "taxes" {
		t.Errorf("clearing moved the cursor to %q", s.Name)
	}
}

func TestFilterHostNameShowsItsSources(t *testing.T) {
	a := newTestApp(t, 140, 30)
	press(a, "/")
	typeText(a, "studio")
	if n := len(a.srcRows()); n != 5 {
		t.Errorf("%d rows, want the header and all 4 sources", n)
	}
}

func TestFilterTypingOwnsLetters(t *testing.T) {
	a := newTestApp(t, 140, 30)
	press(a, "/")
	typeText(a, "qaxb")
	if a.modal != nil {
		t.Fatalf("a letter opened %T", a.modal)
	}
	if a.srcFilter != "qaxb" {
		t.Errorf("filter %q, want qaxb", a.srcFilter)
	}
	press(a, "enter")
	if a.srcFilter != "" || !strings.Contains(a.statusMsg, "qaxb") {
		t.Errorf("enter with no matches: filter %q, status %q; want it cleared and said", a.srcFilter, a.statusMsg)
	}
}

func TestFilterSnapshotsKeepsTheFullList(t *testing.T) {
	a := newTestApp(t, 140, 30)
	press(a, "right", "/")
	typeText(a, "refactor") // the pinned one's note
	if a.snapCur.pos != 2 {
		t.Fatalf("cursor on snapshot %d, want 2 (the one with the note)", a.snapCur.pos)
	}
	if len(a.snaps) != 9 {
		t.Errorf("%d snapshots held, want all 9 (Changes reads the one below)", len(a.snaps))
	}
	press(a, "enter", "down")
	if a.snapCur.pos != 2 {
		t.Errorf("down past the only match moved to %d", a.snapCur.pos)
	}
	if !strings.Contains(ansi.Strip(a.renderColumn(colSnapshots, snapshotsWidth, 10)), "/refactor") {
		t.Error("the title doesn't show the filter")
	}
	// Another source's snapshots aren't filtered by it.
	press(a, "left", "down")
	if a.snapFilter != "" {
		t.Errorf("snapshot filter %q survived a new source", a.snapFilter)
	}
}

func TestFilterTreeWalksMatchesAndReachesTheHero(t *testing.T) {
	a := newTestApp(t, 140, 30)
	press(a, "right", "right", "/")
	typeText(a, "go")
	lv := a.levels[0]
	if got := lv.entries[lv.cur.pos].Name; got != "go.mod" {
		t.Fatalf("cursor on %q, want go.mod, the first match", got)
	}
	press(a, "down")
	if got := lv.entries[a.levels[0].cur.pos].Name; got != "main.go" {
		t.Errorf("down: %q, want main.go", got)
	}
	press(a, "enter", "up", "up")
	if a.area != areaHero {
		t.Error("up from the first match didn't reach the hero")
	}
	rendered := ansi.Strip(a.renderColumn(colTree, 30, 10))
	if strings.Contains(rendered, "AGENTS.md") || !strings.Contains(rendered, "main.go") {
		t.Errorf("rendered column:\n%s", rendered)
	}
}

func TestFilterFrameFits(t *testing.T) {
	a := newTestApp(t, 100, 26)
	press(a, "right", "/")
	typeText(a, strings.Repeat("x", 60))
	for i, line := range strings.Split(a.View().Content, "\n") {
		if w := ansi.StringWidth(line); w > 100 {
			t.Errorf("line %d is %d wide", i, w)
		}
	}
}

func TestFilterBackspaceOnEmptyLeaves(t *testing.T) {
	a := newTestApp(t, 140, 30)
	press(a, "/")
	typeText(a, "t")
	press(a, "backspace")
	if !a.filterTyping {
		t.Fatal("backspace deleting the last character left the filter")
	}
	press(a, "backspace")
	if a.filterTyping || a.srcFilter != "" {
		t.Errorf("backspace on an empty filter: typing %v, filter %q; want it closed", a.filterTyping, a.srcFilter)
	}
}

func TestFilterCursorNeverRestsOnAHiddenRow(t *testing.T) {
	a := newTestApp(t, 140, 30)
	press(a, "right", "/")
	typeText(a, "Nov") // every snapshot's date
	press(a, "enter", "down")
	// Its note changes so it no longer matches a note filter: the cursor
	// leaves it.
	press(a, "/")
	press(a, "backspace", "backspace", "backspace")
	typeText(a, "refactor")
	press(a, "enter")
	s := a.snaps[a.snapCur.pos]
	s.Note = "changed"
	drain(a, func() tea.Msg { return snapshotSetMsg{snap: s, what: "noted"} })
	if a.snapFilter != "" {
		t.Errorf("filter %q kept with nothing matching, cursor on a hidden row", a.snapFilter)
	}
}

func TestFilterLeavingASourceDropsItsSnapshotFilterAtOnce(t *testing.T) {
	a := newTestApp(t, 140, 30)
	press(a, "right", "/")
	typeText(a, "refactor")
	press(a, "enter", "left")
	_, cmd := a.Update(tea.KeyPressMsg{Code: tea.KeyDown}) // the reply isn't run
	_ = cmd
	if a.snapFilter != "" {
		t.Errorf("snapshot filter %q still set while the next source's load", a.snapFilter)
	}
}

func TestGoToSourceClearsAFilterHidingIt(t *testing.T) {
	a := newTestApp(t, 140, 30)
	press(a, "/")
	typeText(a, "taxes")
	press(a, "enter")
	s := a.sources[0]
	drain(a, a.goToSource(s.Host, s.ID))
	if got, _ := a.selSource(); got.ID != s.ID || a.srcFilter != "" {
		t.Errorf("selected %q, filter %q; want %q and no filter", got.Name, a.srcFilter, s.Name)
	}
}
