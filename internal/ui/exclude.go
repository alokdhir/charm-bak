package ui

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"time"

	tea "charm.land/bubbletea/v2"

	"charm-bak/internal/backup"
	"charm-bak/internal/protocol"
)

// startExclude asks whether to leave the selected file or folder out of
// its source's backups from the next run on, as if unticked in the
// source's picker. Snapshots already taken keep it, unless it's taken out
// of them too: the daemon then counts the ones that have it, as a
// background job (^T), and its result asks the second question
// (askRewrite), here, from its notification or from ^N.
func (a *App) startExclude() tea.Cmd {
	src, ok := a.selSource()
	if !ok {
		return nil
	}
	n, ok := a.selectedEntry()
	if !ok || n.path == "" {
		return nil
	}
	sel, patterns := backup.FromSource(src.Paths, src.Excludes)
	shown := shortPath(a.homeFor(src.Host), n.path)
	if n.IsDir() {
		shown += "/"
	}
	repo := a.srcRepo()
	count := protocol.SourceRewriteParams{ID: src.ID, Excludes: []string{n.path}, DryRun: true, Background: true}
	if !sel.Included(n.path) {
		// Excluded already: what's left is taking it out of the past.
		return func() tea.Msg {
			res, err := repo.RewriteSource(context.Background(), count)
			return excludedMsg{source: src, shown: shown, already: true, past: true, count: res.Job, countErr: err}
		}
	}
	sel.Exclude(n.path) // not Toggle: a folder with something already excluded inside would come wholly back in
	paths, excludes := sel.Compile()
	if len(paths) == 0 {
		a.statusMsg = "That's everything " + src.Name + " backs up; remove the source instead (x in Sources)"
		return nil
	}
	excludes = append(excludes, patterns...)
	a.modal = &confirm{
		title:   "Exclude from " + src.Name,
		body:    "Leave " + shown + " out of " + src.Name + "'s backups from the next run on (e on the source undoes it).\n\nSnapshots already taken keep it, unless you also remove it from them: that frees the space, and it can't be restored afterwards. They're counted first, which can take minutes on a big source; it asks again before removing anything.",
		answers: []string{"From now on", "Also from past snapshots", "Cancel"},
		act: func(a *App, answer int) tea.Cmd {
			if answer == 2 {
				return nil
			}
			p := protocol.SourceSetParams{ID: src.ID, Paths: paths, Excludes: &excludes}
			past := answer == 1
			return func() tea.Msg {
				s, err := repo.SetSource(context.Background(), p)
				msg := excludedMsg{source: s, shown: shown, err: err, past: past}
				if err == nil && past {
					res, err := repo.RewriteSource(context.Background(), count)
					msg.count, msg.countErr = res.Job, err
				}
				return msg
			}
		},
	}
	return nil
}

type excludedMsg struct {
	source protocol.Source
	shown  string
	err    error

	already  bool          // it was excluded before: only the past was asked about
	past     bool          // also from past snapshots: count is counting them
	count    *protocol.Job // nil when it couldn't start (countErr)
	countErr error
}

type rewriteStartedMsg struct {
	source string
	shown  string
	count  int
	err    error
}

func (a *App) excluded(msg excludedMsg) tea.Cmd {
	if msg.err != nil {
		a.statusMsg = "Couldn't exclude " + msg.shown + ": " + strings.TrimSpace(msg.err.Error())
		return nil
	}
	a.statusMsg = "Excluded " + msg.shown + " from " + msg.source.Name + " from the next run on"
	if msg.already {
		a.statusMsg = msg.shown + " is already excluded from " + msg.source.Name
	}
	switch {
	case !msg.past:
	case msg.countErr != nil:
		a.statusMsg += "; couldn't count its past snapshots: " + strings.TrimSpace(msg.countErr.Error())
	default:
		a.statusMsg += "; counting the past snapshots that have it, then it asks"
	}
	return a.loadSources()
}

// countFinished is a finished count, on any host: it asks the second
// question, or says there's nothing to ask.
func (a *App) countFinished(host string, run protocol.Run) {
	shown := a.pathsText(host, run.Excludes)
	name := a.sourceName(host, run.Source)
	switch {
	case run.Status == protocol.RunCancelled:
		a.statusMsg = "Stopped counting " + name + "'s snapshots; nothing was removed from them"
	case run.Status != protocol.RunOK:
		a.statusMsg = "Couldn't count " + name + "'s snapshots with " + shown + ": " + run.Error
	case run.Snapshots == 0:
		a.statusMsg = "No past snapshot of " + name + " has " + shown
	default:
		a.askRewrite(host, run)
	}
}

// askRewrite asks whether to take out of past snapshots what a count
// found in them, once however many times it's called for that count.
func (a *App) askRewrite(host string, run protocol.Run) {
	if run.Source == nil || a.asking(run.Job) {
		return
	}
	repo := a.repo
	if host != a.localHost() {
		repo = a.repo.ForHost(host)
	}
	id, excludes, n := *run.Source, run.Excludes, run.Snapshots
	name, shown := a.sourceName(host, run.Source), a.pathsText(host, excludes)
	long := ""
	if run.About > 0 {
		long = "It takes " + aboutRange(run.About) + ". "
	}
	a.ask(&confirm{
		title: "Remove from past snapshots",
		body: "Remove " + shown + " from " + pluralize(n, "snapshot") + " of " + name + "? It's deleted from those backups for good, and the space is freed right after.\n\n" +
			long + "Meanwhile " + host + "'s backups wait. You can keep browsing them, but " + name + "'s snapshots are replaced one by one, and some files may not open until it's done. A notification says when it is.",
		answers: []string{"Remove from " + pluralize(n, "snapshot"), "Cancel"},
		pick:    1,
		danger:  map[int]bool{0: true},
		count:   &notice{host: host, run: run},
		act: func(a *App, answer int) tea.Cmd {
			if answer != 0 {
				a.statusMsg = "Past snapshots of " + name + " keep " + shown + " (^N asks again)"
				return nil
			}
			return func() tea.Msg {
				_, err := repo.RewriteSource(context.Background(), protocol.SourceRewriteParams{ID: id, Excludes: excludes})
				return rewriteStartedMsg{name, shown, n, err}
			}
		},
	})
}

// asking reports whether the question for that count is open or waiting.
func (a *App) asking(job string) bool {
	is := func(m modal) bool {
		c, ok := m.(*confirm)
		return ok && c.count != nil && c.count.run.Job == job
	}
	return is(a.modal) || slices.ContainsFunc(a.waiting, is)
}

// rewriteBegan closes the question a rewrite answers: another TUI, or an
// earlier count for the same thing, got the yes.
func (a *App) rewriteBegan(host string, job protocol.Job) {
	if job.Kind != protocol.KindRewrite || job.Source == nil {
		return
	}
	answered := func(m modal) bool {
		c, ok := m.(*confirm)
		return ok && c.count != nil && c.count.host == host && *c.count.run.Source == *job.Source && slices.Equal(c.count.run.Excludes, job.Excludes)
	}
	a.waiting = slices.DeleteFunc(a.waiting, answered)
	if a.modal != nil && answered(a.modal) {
		a.modal = nil
	}
}

func (a *App) rewriteStarted(msg rewriteStartedMsg) tea.Cmd {
	if msg.err != nil {
		a.statusMsg = "Couldn't remove " + msg.shown + " from " + msg.source + "'s snapshots: " + strings.TrimSpace(msg.err.Error())
		return nil
	}
	a.statusMsg = "Removing " + msg.shown + " from " + pluralize(msg.count, "snapshot") + " of " + msg.source + "; a notification says when it's done"
	return nil
}

// sourceName is host's source by name; its id if it isn't loaded.
func (a *App) sourceName(host string, id *string) string {
	if id == nil {
		return "the repository"
	}
	if s, ok := a.hostSource(host, *id); ok {
		return s.Name
	}
	return *id
}

// pathsText names a rewrite's or a count's paths on host: "~/Games", or
// "~/Games and 2 more".
func (a *App) pathsText(host string, paths []string) string {
	if len(paths) == 0 {
		return "what was excluded"
	}
	s := shortPath(a.homeFor(host), paths[0])
	if len(paths) > 1 {
		s += fmt.Sprintf(" and %d more", len(paths)-1)
	}
	return s
}

// aboutRange is an expected length as a range, since it's a guess until
// the job runs: "about 4–9 minutes".
func aboutRange(secs int64) string {
	low, high := max(secs*3/4/60, 1), max((secs*3/2+59)/60, 1)
	switch {
	case high == 1:
		return "about a minute"
	case low == high:
		return fmt.Sprintf("about %d minutes", low)
	}
	return fmt.Sprintf("about %d–%d minutes", low, high)
}

// jobTime is how long a running count or rewrite has gone on or has
// left: "42s so far", "about 4m left"; "" for other jobs, which report a
// percentage or are short.
func jobTime(now time.Time, j protocol.Job) string {
	switch {
	case j.Kind == protocol.KindCount, j.Kind == protocol.KindRewrite && j.About == 0:
		return max(now.Sub(j.Started), 0).Round(time.Second).String() + " so far"
	case j.Kind != protocol.KindRewrite:
		return ""
	}
	left := j.Started.Add(time.Duration(j.About) * time.Second).Sub(now)
	switch {
	case left <= 0:
		return "taking longer than expected"
	case left <= time.Minute:
		return "under a minute left"
	}
	return fmt.Sprintf("about %dm left", int((left+time.Minute-1)/time.Minute))
}

// jobWords is what a job is doing: "backing up home", "removing ~/Games
// from home", then "freeing the space ~/Games took".
func (a *App) jobWords(host string, j protocol.Job) string {
	name := ""
	if j.Source != nil {
		if s, ok := a.hostSource(host, *j.Source); ok {
			name = s.Name
		}
	}
	if len(j.Excludes) > 0 {
		paths, of := a.pathsText(host, j.Excludes), a.sourceName(host, j.Source)
		switch {
		case j.Kind == protocol.KindCount:
			return "counting " + of + "'s snapshots with " + paths
		case j.Step == protocol.StepPrune:
			return "freeing the space " + paths + " took"
		case j.Kind == protocol.KindRewrite:
			return "removing " + paths + " from " + of
		}
	}
	return strings.TrimSpace(jobKindText(j.Kind) + " " + name)
}
