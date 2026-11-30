package ui

import (
	"slices"
	"strings"

	"charm.land/bubbles/v2/textinput"
	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
)

// Filtering a column (/): typing narrows the focused column to rows whose
// text contains what's typed, ignoring case; Enter keeps the filter and
// gives the keys back, Esc clears it (Alok, 2026-11-29: substring, one
// column at a time, no search across snapshots).
//
// Sources filters srcRows itself (its cursor already indexes a derived
// list). Snapshots and tree columns keep their full lists, because other
// code reads neighbours there (Changes compares with the snapshot below):
// the cursor still indexes the full list and only lands on matching rows,
// and rendering shows only those.
//
// Each column's filter lives with what it filters: Sources' for the
// session, Snapshots' until another source is selected, a tree column's
// with that folder's listing.

// startFilter puts the keys into the focused column's filter.
func (a *App) startFilter() tea.Cmd {
	if a.col != colSources && a.col != colSnapshots && a.col-colTree >= len(a.levels) {
		return nil
	}
	a.area = areaColumns
	a.filterTyping, a.filterCol = true, a.col
	a.filterInput = newTextField(a.filterOf(a.col), "")
	st := a.filterInput.Styles()
	st.Cursor.Blink = false // a blink needs ticks routed here; a still cursor doesn't
	a.filterInput.SetStyles(st)
	a.filterInput.CursorEnd()
	return a.filterInput.Focus()
}

// filterKey handles a key while the filter is being typed.
func (a *App) filterKey(msg tea.KeyPressMsg) tea.Cmd {
	if a.col != a.filterCol {
		a.filterTyping = false // focus was moved from under it
		return nil
	}
	switch msg.String() {
	case "enter":
		a.filterTyping = false
		if f := a.filterOf(a.col); f != "" && a.colEmpty(a.col) {
			a.statusMsg = "Nothing matches “" + f + "”"
			return a.setFilter(a.col, "")
		}
		return nil
	case "backspace":
		if a.filterInput.Value() != "" {
			break // deletes a character
		}
		fallthrough // with nothing left to delete, it leaves like Esc
	case "esc":
		a.filterTyping = false
		return a.setFilter(a.col, "")
	// Arrows (not j/k, which are letters to type) walk the matches.
	case "up":
		return a.moveCursor(-1)
	case "down":
		return a.moveCursor(1)
	case "pgup":
		return a.moveCursor(-a.listHeight())
	case "pgdown":
		return a.moveCursor(a.listHeight())
	}
	var cmd tea.Cmd
	a.filterInput, cmd = a.filterInput.Update(msg)
	if v := a.filterInput.Value(); v != a.filterOf(a.col) {
		return tea.Batch(cmd, a.setFilter(a.col, v))
	}
	return cmd
}

// filterOf is column col's filter, "" for none.
func (a *App) filterOf(col int) string {
	switch {
	case col == colSources:
		return a.srcFilter
	case col == colSnapshots:
		return a.snapFilter
	case col-colTree < len(a.levels):
		return a.levels[col-colTree].filter
	}
	return ""
}

// setFilter changes column col's filter and keeps its cursor on a row
// that's showing: the same one if it still matches, else the first match.
// A cursor that moves reloads what's right of it, as any move does.
func (a *App) setFilter(col int, f string) tea.Cmd {
	if col == colSources {
		was := a.selectedRowKey()
		a.srcFilter = f
		rows := a.srcRows()
		pos := a.rowIndex(was)
		if pos < 0 {
			// The first source, rather than its host's header.
			pos = max(slices.IndexFunc(rows, func(r srcRow) bool { return !r.header() }), 0)
		}
		a.srcCur = cursor{pos: pos}
		a.srcCur.move(0, len(rows), a.listHeight())
		if a.selectedRowKey() == was {
			return nil
		}
		return a.selectionMoved(col)
	}
	c := a.cursorOf(col)
	if c == nil {
		return nil
	}
	if col == colSnapshots {
		a.snapFilter = f
	} else {
		a.levels[col-colTree].filter = f
	}
	before := c.pos
	if vis, ok := a.visibleRows(col); ok && !slices.Contains(vis, c.pos) && len(vis) > 0 {
		c.pos = vis[0]
	}
	c.off = 0
	a.keepVisible(col)
	if c.pos == before {
		return nil
	}
	return a.selectionMoved(col)
}

// fitFilter moves column col's cursor onto the nearest match when its row
// stopped matching (a reload, a changed note), so keys never act on a row
// that isn't showing; with no match left, the filter goes.
func (a *App) fitFilter(col int) tea.Cmd {
	c := a.cursorOf(col)
	vis, ok := a.visibleRows(col)
	if c == nil || !ok || slices.Contains(vis, c.pos) {
		return nil
	}
	if len(vis) == 0 {
		return a.setFilter(col, "")
	}
	a.moveFiltered(c, vis, 0)
	return a.selectionMoved(col)
}

// dropSnapshots empties the Snapshots column and everything right of it,
// filter included, for another source's snapshots to load.
func (a *App) dropSnapshots() {
	a.snaps, a.snapsFor, a.levels, a.snapFilter = nil, "", nil, ""
}

// rowMatches reports whether s contains f, ignoring case.
func rowMatches(s, f string) bool {
	return strings.Contains(strings.ToLower(s), strings.ToLower(f))
}

// visibleRows lists the full-list indexes a filtered Snapshots or tree
// column shows; ok is false when col isn't filtered (every row shows).
// Sources is never "filtered" here: srcRows already is.
func (a *App) visibleRows(col int) (vis []int, ok bool) {
	f := a.filterOf(col)
	if f == "" || col == colSources {
		return nil, false
	}
	vis = []int{}
	switch {
	case col == colSnapshots:
		now := a.now()
		for i, s := range a.snaps {
			// What the row shows, plus the note behind it.
			if rowMatches(stamp(now, s.Time)+"\x00"+s.Note, f) {
				vis = append(vis, i)
			}
		}
	default:
		for i, e := range a.levels[col-colTree].entries {
			if rowMatches(e.Name, f) {
				vis = append(vis, i)
			}
		}
	}
	return vis, true
}

// colEmpty reports whether column col shows no rows.
func (a *App) colEmpty(col int) bool {
	if vis, ok := a.visibleRows(col); ok {
		return len(vis) == 0
	}
	return a.colLen(col) == 0
}

// visPos is the cursor's place among the rows column col shows, -1 if
// its row is filtered out.
func (a *App) visPos(col int) int {
	c := a.cursorOf(col)
	if c == nil {
		return -1
	}
	if vis, ok := a.visibleRows(col); ok {
		return slices.Index(vis, c.pos)
	}
	return c.pos
}

// moveFiltered steps a filtered column's cursor by delta matching rows;
// its scroll offset counts shown rows.
func (a *App) moveFiltered(c *cursor, vis []int, delta int) {
	if len(vis) == 0 {
		return
	}
	vi := slices.Index(vis, c.pos)
	if vi < 0 {
		// Off the list (a reload): onto the nearest match below it.
		vi, _ = slices.BinarySearch(vis, c.pos)
		vi = min(vi, len(vis)-1)
		if delta > 0 {
			delta--
		}
	}
	vc := cursor{pos: vi, off: c.off}
	vc.move(delta, len(vis), a.listHeight())
	c.pos, c.off = vis[vc.pos], vc.off
}

// keepVisible scrolls column col so its cursor shows, in shown rows.
func (a *App) keepVisible(col int) {
	c := a.cursorOf(col)
	if c == nil {
		return
	}
	vis, ok := a.visibleRows(col)
	if !ok {
		c.keep(a.listHeight())
		return
	}
	if vi := slices.Index(vis, c.pos); vi >= 0 {
		vc := cursor{pos: vi, off: c.off}
		vc.keep(a.listHeight())
		c.off = vc.off
	}
}

// filterTitle is the right end of column i's title row: the filter, or
// the input while it's typed, in at most width cells.
func (a *App) filterTitle(i, width int) string {
	if a.filterTyping && i == a.filterCol {
		in := a.filterInput // a copy: rendering never changes state
		in.SetWidth(max(width-2, 1))
		return "/" + in.View()
	}
	f := a.filterOf(i)
	if f == "" {
		return ""
	}
	if lipgloss.Width(f)+1 > width {
		return "/…" + tailCells(f, width-2)
	}
	return "/" + f
}

// tailCells is the end of s in at most n cells.
func tailCells(s string, n int) string {
	r := []rune(s)
	for len(r) > 0 && lipgloss.Width(string(r)) > n {
		r = r[1:]
	}
	return string(r)
}

// filterInputState is the App's part of filtering.
type filterInputState struct {
	filterTyping bool // keys go to filterInput
	filterCol    int  // the column being filtered
	filterInput  textinput.Model
	srcFilter    string // Sources' filter
	snapFilter   string // Snapshots'; cleared when another source is selected
}
