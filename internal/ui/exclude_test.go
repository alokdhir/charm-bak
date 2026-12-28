package ui

import (
	"slices"
	"strings"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"

	"github.com/charmbracelet/x/ansi"

	"charm-bak/internal/backup"
	"charm-bak/internal/protocol"
)

// x on a folder in the tree asks, then leaves it out of the source from
// then on, as unticking it in the picker would; the source keeps its
// other excludes.
func TestExcludeFromTree(t *testing.T) {
	a := newTestApp(t, 160, 40)
	src := selSrc(t, a)
	press(a, "right", "right") // into the tree
	n, ok := a.selectedEntry()
	if !ok {
		t.Fatal("no tree selection")
	}
	if !strings.Contains(actionLabels(a), "Exclude") {
		t.Fatalf("actions %q", actionLabels(a))
	}
	press(a, "x")
	if _, ok := a.modal.(*confirm); !ok {
		t.Fatalf("modal %T", a.modal)
	}
	_, cmd := a.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	drain(a, cmd)
	var got []string
	for _, s := range a.sources {
		if s.ID == src.ID {
			got = s.Excludes
		}
	}
	if !slices.Contains(got, n.path) {
		t.Errorf("excludes %v lack %s", got, n.path)
	}
	for _, e := range src.Excludes {
		if !slices.Contains(got, e) {
			t.Errorf("lost exclude %q: %v", e, got)
		}
	}
	if !strings.Contains(a.statusMsg, "Excluded") {
		t.Errorf("status %q", a.statusMsg)
	}
	// Again: it's excluded already, so x goes straight to the past.
	press(a, "x")
	pumpEvents(a, 20*time.Millisecond)
	if c, ok := a.modal.(*confirm); !ok || c.title != "Remove from past snapshots" || c.pick != 1 {
		t.Errorf("again: modal %T, status %q", a.modal, a.statusMsg)
	}
}

// "Also from past snapshots" excludes it, counts the snapshots that have
// it, and asks again (Cancel preselected) before the rewrite job.
func TestExcludeFromPastSnapshots(t *testing.T) {
	f := backup.NewFake(testNow)
	a := NewApp(f, func() time.Time { return testNow })
	a.Update(tea.WindowSizeMsg{Width: 160, Height: 40})
	drain(a, a.Init())
	press(a, "right", "right")
	n, _ := a.selectedEntry()
	press(a, "x", "right")
	_, cmd := a.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	drain(a, cmd)
	if a.modal != nil || !strings.Contains(a.statusMsg, "counting") {
		t.Fatalf("while it counts: modal %T, status %q", a.modal, a.statusMsg)
	}
	pumpEvents(a, 20*time.Millisecond)
	c, ok := a.modal.(*confirm)
	if !ok || !strings.Contains(c.body, "about 4–9 minutes") || c.pick != 1 || !strings.Contains(c.body, "snapshot") {
		t.Fatalf("second confirm: %T %+v", a.modal, c)
	}
	if len(f.Rewrites) != 0 {
		t.Fatal("rewrote before the second yes")
	}
	press(a, "left")
	_, cmd = a.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	drain(a, cmd)
	if len(f.Rewrites) != 1 || !slices.Equal(f.Rewrites[0].Excludes, []string{n.path}) {
		t.Fatalf("rewrites %+v", f.Rewrites)
	}
	if !strings.Contains(a.statusMsg, "Removing") {
		t.Errorf("status %q", a.statusMsg)
	}
}

// A running count shows in ^T and the footer beside the host's job; its
// notification or ^N opens the question, unless it's been removed since.
func TestCountInTasksAndNotices(t *testing.T) {
	f := backup.NewFake(testNow)
	a := NewApp(f, func() time.Time { return testNow })
	a.Update(tea.WindowSizeMsg{Width: 160, Height: 40})
	drain(a, a.Init())
	src := a.sources[0]
	paths := []string{"/Volumes/x/Games"}
	job := protocol.Job{ID: "j-n", Kind: protocol.KindCount, Source: &src.ID, Started: testNow.Add(-42 * time.Second), Excludes: paths}
	a.handleEvent(protocol.Event{Name: protocol.EventJobStarted, JobStarted: &protocol.JobStartedEvent{Job: job}})
	if a.job != nil {
		t.Error("a count became the host's job")
	}
	foot := ansi.Strip(a.renderFooter())
	if !strings.Contains(foot, "counting "+src.Name+"'s snapshots with /Volumes/x/Games, 42s so far") {
		t.Errorf("footer %q", foot)
	}
	run := protocol.Run{Job: "j-n", Kind: protocol.KindCount, Source: &src.ID, Started: job.Started, Ended: testNow, Status: protocol.RunOK, Excludes: paths, Snapshots: 54, About: 360}
	f.AddRun(run)

	// Finished while a popup is open: the question waits, asked once.
	a.modal = &noticeList{}
	done := protocol.Event{Name: protocol.EventJobFinished, JobFinished: &protocol.JobFinishedEvent{Run: run}}
	a.handleEvent(done)
	a.handleEvent(done)
	if len(a.tasks()) != 0 || len(a.waiting) != 1 {
		t.Fatalf("tasks %v, waiting %d", a.tasks(), len(a.waiting))
	}
	// A rewrite of the same thing started elsewhere answers it.
	rw := protocol.Job{ID: "j-r", Kind: protocol.KindRewrite, Source: &src.ID, Started: testNow, Excludes: paths, Step: protocol.StepRewrite, About: 230}
	a.handleEvent(protocol.Event{Name: protocol.EventJobStarted, JobStarted: &protocol.JobStartedEvent{Job: rw}})
	if len(a.waiting) != 0 {
		t.Error("still waiting to ask")
	}
	if foot := ansi.Strip(a.renderFooter()); !strings.Contains(foot, "removing /Volumes/x/Games from "+src.Name+", about 4m left") {
		t.Errorf("footer %q", foot)
	}

	// From its notification, in a TUI that never heard the event.
	a.job, a.modal = nil, nil
	f.Notice = &protocol.Notice{Job: "j-n"}
	drain(a, a.takeNotice())
	c, ok := a.modal.(*confirm)
	if !ok || c.count == nil || c.count.run.Job != "j-n" {
		t.Fatalf("clicked: %T", a.modal)
	}
	press(a, "esc")
	f.AddRun(protocol.Run{Job: "j-r", Kind: protocol.KindRewrite, Source: &src.ID, Started: testNow, Ended: testNow.Add(time.Minute), Status: protocol.RunOK, Excludes: paths})
	f.Notice = &protocol.Notice{Job: "j-n"}
	drain(a, a.takeNotice())
	if _, ok := a.modal.(*diffView); !ok {
		t.Errorf("removed since: %T", a.modal)
	}
}

// A folder that can't be read during a cleanup says so in its pane, not
// as an error, and is read again when the cleanup ends. A rewritten
// snapshot keeps the cursor though its ID changed.
func TestBrowsingDuringRewrite(t *testing.T) {
	a := newTestApp(t, 160, 40)
	press(a, "right", "down")
	src := selSrc(t, a)
	want, _ := a.wantEntry(0)
	job := protocol.Job{ID: "j-r", Kind: protocol.KindRewrite, Source: &src.ID, Started: testNow, Excludes: []string{"/x/Games"}, Step: protocol.StepRewrite, About: 230}
	a.job, a.levels = &job, nil
	a.Update(dirMsg{level: 0, dir: want, err: &protocol.Error{Code: protocol.ErrBusy, Message: "busy"}})
	view := strings.Join(strings.Fields(ansi.Strip(a.renderColumns())), " ")
	if a.err != nil || !strings.Contains(view, "Can't be read while") || !strings.Contains(view, "about 4m left") {
		t.Errorf("err %v, pane:\n%s", a.err, view)
	}
	run := protocol.Run{Job: "j-r", Kind: protocol.KindPrune, Ended: testNow, Status: protocol.RunOK}
	drain(a, a.readAgain(src.Host, run))
	if a.busyDir != "" || len(a.levels) == 0 {
		t.Error("not read again")
	}

	pos := a.snapCur.pos
	replaced := slices.Clone(a.snaps)
	for i := range replaced {
		replaced[i].ID = "new" + replaced[i].ID
	}
	a.Update(snapshotsMsg{source: a.snapsFor, snaps: replaced})
	if pos == 0 || a.snapCur.pos != pos {
		t.Errorf("cursor moved from %d to %d", pos, a.snapCur.pos)
	}
}

func TestAboutRange(t *testing.T) {
	for secs, want := range map[int64]string{20: "about a minute", 60: "about 1–2 minutes", 360: "about 4–9 minutes"} {
		if got := aboutRange(secs); got != want {
			t.Errorf("%d: %q, want %q", secs, got, want)
		}
	}
}
