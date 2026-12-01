package ui

import (
	"strconv"
	"strings"

	tea "charm.land/bubbletea/v2"
)

// versioned is a Repo that knows both versions: its own (the TUI's, said
// in hello) and the daemon's from the latest hello (the socket client;
// not the fixture data).
type versioned interface {
	ClientVersion() string
	AppVersion() string
}

// offerRestart asks to restart the TUI once the daemon it reconnected to
// is a newer version than itself: the menu bar app updated charm-bak
// underneath it, and this binary is still the old one. Asked once per
// version; it waits behind any popup that's open.
func (a *App) offerRestart() {
	v, ok := a.repo.(versioned)
	if !ok {
		return
	}
	ours, theirs := v.ClientVersion(), v.AppVersion()
	if theirs == a.updateAsked || !versionNewer(theirs, ours) {
		return
	}
	a.updateAsked = theirs
	a.ask(&confirm{
		title:   "charm-bak was updated to " + theirs,
		body:    "This TUI is still " + ours + ". Restart it to use the new version: it starts again right here, in this window.",
		answers: []string{"Restart TUI", "Later"},
		act: func(a *App, answer int) tea.Cmd {
			if answer != 0 {
				return nil
			}
			a.restart = true
			return tea.Quit
		},
	})
}

// versionNewer says whether a ("0.10.0") is a later version than b
// ("0.9.1"); anything that isn't dotted numbers is never newer.
func versionNewer(a, b string) bool {
	parse := func(s string) []int {
		var out []int
		for _, p := range strings.Split(s, ".") {
			n, err := strconv.Atoi(p)
			if err != nil {
				return nil
			}
			out = append(out, n)
		}
		return out
	}
	x, y := parse(a), parse(b)
	if x == nil || y == nil {
		return false
	}
	for i := range max(len(x), len(y)) {
		var l, r int
		if i < len(x) {
			l = x[i]
		}
		if i < len(y) {
			r = y[i]
		}
		if l != r {
			return l > r
		}
	}
	return false
}
