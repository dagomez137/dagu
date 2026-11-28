// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

package agent

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"image/color"
	"io"
	"os"
	"os/signal"
	"runtime"
	"slices"
	"strings"
	"syscall"
	"time"

	"github.com/charmbracelet/colorprofile"
	"github.com/dagucloud/dagu/v2/internal/cmn/stringutil"
	"github.com/dagucloud/dagu/v2/internal/ir"
	"github.com/mattn/go-runewidth"
	"golang.org/x/term"
)

// browseLogBytes is how much of the end of a log the browser reads.
const browseLogBytes = 4 << 20

// BrowseRun reads a run for the browser.
type BrowseRun struct {
	// Load reads the run's status, again each second while the run is
	// active.
	Load func() (*ir.DAGRunStatus, error)
	// SubRun reads the status of a sub-DAG run of the run.
	SubRun SubRunStatus
}

// BrowseOptions says what RunBrowser shows and where.
type BrowseOptions struct {
	// Run is the run it opens on. Without one it opens on the list of
	// Runs.
	Run BrowseRun
	// Runs lists runs without their steps, those of one DAG or of every
	// DAG, and Open reads one of them. Without them the browser stays on
	// Run.
	Runs func() ([]*ir.DAGRunStatus, error)
	Open func(dagName, dagRunID string) (BrowseRun, error)
	// In is the terminal read for keys, and Out the one written to.
	In, Out *os.File
	Profile colorprofile.Profile
}

// RunBrowser shows a run on the whole terminal until q is pressed: the tree
// of its steps, which the arrow keys walk and fold, beside the log of the
// step the cursor is on. It follows a run that is active.
func RunBrowser(ctx context.Context, opts BrowseOptions) error {
	if runtime.GOOS == "windows" {
		// Its console takes the screen's escape sequences only when told
		// to, which nothing here does.
		return fmt.Errorf("the browser is not available on Windows")
	}
	b := newRunBrowser(painter{profile: opts.Profile})
	b.run, b.runs, b.open = opts.Run, opts.Runs, opts.Open
	if b.run.Load != nil {
		if err := b.reload(time.Now()); err != nil {
			return err
		}
	}
	b.listRuns()
	if b.root == nil {
		if len(b.history) == 0 {
			return errors.New(cmp.Or(b.notice, "no runs to browse"))
		}
		b.picking = true
	}
	// A signal that ends the process must leave the terminal as it was.
	ctx, stop := signal.NotifyContext(ctx, os.Interrupt, syscall.SIGTERM, syscall.SIGHUP)
	defer stop()
	fd, out := int(opts.In.Fd()), opts.Out
	old, err := term.MakeRaw(fd)
	if err != nil {
		return fmt.Errorf("the browser needs a terminal: %w", err)
	}
	// The alternate screen, without a cursor.
	_, _ = io.WriteString(out, "\x1b[?1049h\x1b[?25l")
	defer func() {
		_, _ = io.WriteString(out, "\x1b[?25h\x1b[?1049l")
		_ = term.Restore(fd, old)
	}()

	// The read of a terminal cannot be interrupted, so the reader ends
	// with the process; what it read after the browser ended is dropped.
	keys := make(chan []byte)
	go func() {
		buf := make([]byte, 64)
		for {
			n, err := opts.In.Read(buf)
			if err != nil || n == 0 {
				close(keys)
				return
			}
			select {
			case keys <- append([]byte(nil), buf[:n]...):
			case <-ctx.Done():
				return
			}
		}
	}()
	tick := time.NewTicker(time.Second)
	defer tick.Stop()
	for {
		cols, rows, err := term.GetSize(int(out.Fd()))
		if err != nil || cols < 20 || rows < 5 {
			cols, rows = max(cols, 20), max(rows, 5)
		}
		var frame strings.Builder
		frame.WriteString("\x1b[H")
		for _, line := range b.view(cols, rows) {
			frame.WriteString(line + "\x1b[K\r\n")
		}
		// The last line stays on the last row: a newline after it would
		// scroll the screen.
		text := strings.TrimSuffix(frame.String(), "\r\n")
		_, _ = io.WriteString(out, text+"\x1b[J")

		select {
		case <-ctx.Done():
			return nil
		case input, ok := <-keys:
			if !ok {
				return nil
			}
			for _, key := range decodeKeys(input) {
				if b.key(key, rows) {
					return nil
				}
			}
		case now := <-tick.C:
			if !b.active {
				continue
			}
			// A reading that fails leaves the last one on screen.
			_ = b.reload(now)
		}
	}
}

// decodeKeys names the keys in what a terminal sent: a letter by itself,
// and up, down, left, right, pgup, pgdn, home, end, enter, esc or quit.
func decodeKeys(input []byte) []string {
	var keys []string
	for i := 0; i < len(input); i++ {
		c := input[i]
		switch {
		case c == 0x1b && i+2 < len(input) && (input[i+1] == '[' || input[i+1] == 'O'):
			j := i + 2
			for j < len(input) && (input[j] < 0x40 || input[j] > 0x7e) {
				j++
			}
			if j == len(input) {
				return keys
			}
			if name, ok := map[string]string{
				"A": "up", "B": "down", "C": "right", "D": "left", "H": "home", "F": "end",
				"5~": "pgup", "6~": "pgdn", "1~": "home", "4~": "end",
			}[string(input[i+2:j+1])]; ok {
				keys = append(keys, name)
			}
			i = j
		case c == 0x1b:
			keys = append(keys, "esc")
		case c == 3 || c == 4:
			keys = append(keys, "quit")
		case c == '\r' || c == '\n':
			keys = append(keys, "enter")
		case c >= 0x20 && c < 0x7f:
			keys = append(keys, string(c))
		}
	}
	return keys
}

// runBrowser is what RunBrowser shows: the tree with the nodes that are
// folded, the cursor, and the place in the log of the node under it.
type runBrowser struct {
	pt   painter
	root *treeNode
	// folded says of a node, by id, whether its children are hidden. A node
	// it does not hold is folded unless it needs attention.
	folded map[string]bool
	cursor string
	// top is the first row of the tree on screen.
	top int
	// logTop is the first line of the log on screen, unless tail is set,
	// which keeps its end there.
	logTop int
	tail   bool
	// follow keeps the cursor on the step that runs, until a key moves it.
	follow bool
	// zoom gives the log the whole width, and wrap shows a line of it
	// longer than that on as many rows as it takes.
	zoom bool
	wrap bool
	help bool

	name, runID, params string
	runStatus           ir.Status
	active              bool
	elapsed             time.Duration

	log   browseLog
	cache *treeCache

	// run reads the run on screen. runs lists the runs to choose from and
	// open reads one of them; both are nil for a browser of one run.
	run  BrowseRun
	runs func() ([]*ir.DAGRunStatus, error)
	open func(dagName, dagRunID string) (BrowseRun, error)
	// history is the runs as last listed, the latest first, and
	// picking shows them in place of the tree, with pick the one to open.
	history []*ir.DAGRunStatus
	picking bool
	pick    int
	// notice is said once on the last line, such as why a run did not open.
	notice string
}

func newRunBrowser(pt painter) *runBrowser {
	return &runBrowser{pt: pt, folded: map[string]bool{}, tail: true, follow: true, cache: newTreeCache()}
}

// reload reads the run on screen again.
func (b *runBrowser) reload(now time.Time) error {
	status, err := b.run.Load()
	if err != nil {
		return err
	}
	b.load(status, b.run.SubRun, now)
	return nil
}

// listRuns lists the runs again, the latest first.
func (b *runBrowser) listRuns() {
	if b.runs == nil {
		return
	}
	runs, err := b.runs()
	if err != nil {
		b.notice = "cannot list the runs: " + err.Error()
		return
	}
	started := func(s *ir.DAGRunStatus) time.Time {
		return parseTimeOr(cmp.Or(s.StartedAt, s.QueuedAt), time.Time{})
	}
	slices.SortStableFunc(runs, func(x, y *ir.DAGRunStatus) int { return started(y).Compare(started(x)) })
	b.history = runs
}

// place is where the run on screen is in history, or -1.
func (b *runBrowser) place() int {
	return slices.IndexFunc(b.history, func(s *ir.DAGRunStatus) bool {
		return s.DAGRunID == b.runID && s.Name == b.name
	})
}

// show opens the run at place i of history: its tree, folded and followed
// as a run first opened is.
func (b *runBrowser) show(i int, now time.Time) {
	if b.open == nil || i < 0 || i >= len(b.history) {
		return
	}
	id := b.history[i].DAGRunID
	if i == b.place() {
		return
	}
	run, err := b.open(b.history[i].Name, id)
	if err == nil {
		var status *ir.DAGRunStatus
		if status, err = run.Load(); err == nil {
			b.run, b.cache, b.folded = run, newTreeCache(), map[string]bool{}
			b.cursor, b.top, b.logTop, b.tail, b.follow = "", 0, 0, true, true
			b.load(status, run.SubRun, now)
			return
		}
	}
	b.notice = "cannot open run " + id + ": " + err.Error()
}

// load takes a new reading of the run, and keeps the cursor and the folds.
// The first reading puts the cursor on the step that runs, or else on the
// first that failed.
func (b *runBrowser) load(status *ir.DAGRunStatus, subRun SubRunStatus, now time.Time) {
	b.root = b.cache.tree(status, subRun)
	b.name, b.runID, b.params = status.Name, status.DAGRunID, status.Params
	b.runStatus, b.active = status.Status, status.Status.IsActive()
	if !b.root.started.IsZero() {
		end := b.root.finished
		if b.active || end.IsZero() {
			end = now
		}
		b.elapsed = max(end.Sub(b.root.started), 0)
	}
	at := b.find(b.cursor)
	if b.follow {
		if latest := b.latestRunning(); latest != nil {
			b.reveal(latest)
			return
		}
	}
	// Between two steps of an active run none runs: keep following. Once
	// the run ended, the cursor stays on the step followed to its end.
	b.follow = b.follow && b.active
	if at != nil {
		// A node above the cursor that was open for what ran under it
		// stays open now that it succeeded.
		b.reveal(at)
		return
	}
	b.cursor = b.root.id
	if !b.active {
		b.jump(failed, true)
	}
}

// latestRunning is the running step that started last.
func (b *runBrowser) latestRunning() *treeNode {
	var latest *treeNode
	b.root.walk(0, func(n *treeNode, _ int) bool {
		if len(n.children) == 0 && isRunning(n.status) && (latest == nil || !n.started.Before(latest.started)) {
			latest = n
		}
		return true
	})
	return latest
}

// reveal moves the cursor to n and opens the nodes above it.
func (b *runBrowser) reveal(n *treeNode) {
	for p := n.parent; p != nil; p = p.parent {
		b.folded[p.id] = false
	}
	b.moveTo(n.id)
}

func failed(n *treeNode) bool {
	return n.ran && !n.status.IsSuccess() && !isRunning(n.status) &&
		n.status != ir.NodeSkipped && n.status != ir.NodeNotStarted && n.status != ir.NodeWaiting
}

func (b *runBrowser) find(id string) *treeNode {
	var found *treeNode
	if id == "" || b.root == nil {
		return nil
	}
	b.root.walk(0, func(n *treeNode, _ int) bool {
		if n.id == id {
			found = n
		}
		return found == nil
	})
	return found
}

func (b *runBrowser) isFolded(n *treeNode) bool {
	if len(n.children) == 0 {
		return false
	}
	if folded, ok := b.folded[n.id]; ok {
		return folded
	}
	return n.parent != nil && !n.attention()
}

type browseRow struct {
	node  *treeNode
	depth int
}

// rows lists the nodes that are not under a folded one.
func (b *runBrowser) rows() []browseRow {
	var rows []browseRow
	b.root.walk(0, func(n *treeNode, depth int) bool {
		rows = append(rows, browseRow{n, depth})
		return !b.isFolded(n)
	})
	return rows
}

// jump moves the cursor to the next leaf that match holds for, in the
// order of the tree and around its end, opening the nodes above it. With
// first it takes the first such leaf of the tree.
func (b *runBrowser) jump(match func(*treeNode) bool, first bool) bool {
	var leaves []*treeNode
	at := -1
	b.root.walk(0, func(n *treeNode, _ int) bool {
		if n.id == b.cursor {
			at = len(leaves) - 1
		}
		if len(n.children) == 0 && match(n) {
			leaves = append(leaves, n)
		}
		return true
	})
	if len(leaves) == 0 {
		return false
	}
	next := leaves[0]
	if !first {
		next = leaves[(at+1)%len(leaves)]
	}
	b.reveal(next)
	return true
}

func (b *runBrowser) moveTo(id string) {
	if id != b.cursor {
		b.cursor, b.logTop, b.tail = id, 0, true
	}
}

// key acts on a key, and returns whether it ends the browser.
func (b *runBrowser) key(key string, screenRows int) bool {
	b.notice = ""
	if b.picking {
		return b.pickKey(key, max(screenRows-4, 1))
	}
	rows := b.rows()
	at := 0
	for i, r := range rows {
		if r.node.id == b.cursor {
			at = i
		}
	}
	node := rows[at].node
	page := max(screenRows-4, 1)
	switch key {
	case "up", "k", "down", "j", "home", "g", "end", "G", "left", "h", "right", "l", "n":
		b.follow = false
	}
	switch key {
	case "q", "quit":
		return true
	case "?":
		b.help = !b.help
	case "up", "k":
		b.moveTo(rows[max(at-1, 0)].node.id)
	case "down", "j":
		b.moveTo(rows[min(at+1, len(rows)-1)].node.id)
	case "home", "g":
		b.moveTo(rows[0].node.id)
	case "end", "G":
		b.moveTo(rows[len(rows)-1].node.id)
	case "right", "l":
		if b.isFolded(node) {
			b.folded[node.id] = false
		} else if len(node.children) > 0 {
			b.moveTo(node.children[0].id)
		}
	case "left", "h":
		if len(node.children) > 0 && !b.isFolded(node) {
			b.folded[node.id] = true
		} else if node.parent != nil {
			b.moveTo(node.parent.id)
		}
	case " ":
		if len(node.children) > 0 {
			b.folded[node.id] = !b.isFolded(node)
		}
	case "enter":
		if len(node.children) > 0 && !b.zoom {
			b.folded[node.id] = !b.isFolded(node)
		} else {
			b.zoom = !b.zoom
		}
	case "z":
		b.zoom = !b.zoom
	case "w":
		b.wrap = !b.wrap
	case "esc":
		// One step back: from the keys or the log alone to the tree, and
		// from the tree to the runs.
		switch {
		case b.help:
			b.help = false
		case b.zoom:
			b.zoom = false
		default:
			b.pickRun()
		}
	case "e":
		b.root.walk(0, func(n *treeNode, _ int) bool {
			b.folded[n.id] = false
			return true
		})
	case "c":
		b.folded = map[string]bool{}
		for p := node.parent; p != nil; p = p.parent {
			if b.isFolded(p) {
				b.moveTo(p.id)
			}
		}
	case "n":
		b.jump(failed, false)
	case "r":
		// The step that runs, and after it each step that runs next.
		b.follow = true
		if latest := b.latestRunning(); latest != nil {
			b.reveal(latest)
		}
	case "pgup", "u", "b":
		b.scrollLog(-page)
	case "pgdn", "d", "f":
		b.scrollLog(page)
	case "K":
		b.scrollLog(-1)
	case "J":
		b.scrollLog(1)
	case "[", "]":
		// The run before this one, the run after it.
		b.listRuns()
		at := b.place()
		switch {
		case b.open == nil:
			b.notice = "this is the one run to browse"
		case at < 0:
			b.notice = "the run is not among the listed runs"
		case key == "[" && at == len(b.history)-1:
			b.notice = "this is the first run listed"
		case key == "]" && at == 0:
			b.notice = "this is the latest run"
		case key == "[":
			b.show(at+1, time.Now())
		default:
			b.show(at-1, time.Now())
		}
	case "R":
		b.pickRun()
	case "t":
		b.logTop, b.tail = 0, false
	case "T":
		b.tail = true
	}
	return false
}

// pickRun lists the runs in place of the tree.
func (b *runBrowser) pickRun() {
	b.listRuns()
	if len(b.history) == 0 {
		b.notice = cmp.Or(b.notice, "no runs to choose from")
		return
	}
	b.picking, b.pick, b.zoom, b.help = true, max(b.place(), 0), false, false
}

// pickKey acts on a key while the runs are listed.
func (b *runBrowser) pickKey(key string, page int) bool {
	last := len(b.history) - 1
	switch key {
	case "q", "quit":
		return true
	case "esc", "R", "left", "h":
		// A browser opened on the list has no run to go back to yet.
		b.picking = b.root == nil
	case "up", "k":
		b.pick = max(b.pick-1, 0)
	case "down", "j":
		b.pick = min(b.pick+1, last)
	case "pgup":
		b.pick = max(b.pick-page, 0)
	case "pgdn":
		b.pick = min(b.pick+page, last)
	case "home", "g":
		b.pick = 0
	case "end", "G":
		b.pick = last
	case "enter", "right", "l":
		b.show(b.pick, time.Now())
		b.picking = b.root == nil
	}
	return false
}

func (b *runBrowser) scrollLog(by int) {
	if b.tail {
		// view set logTop to where the end of the log put it.
		b.tail = false
	}
	b.logTop = max(b.logTop+by, 0)
}

const (
	browseKeys = " ↑↓ move  ←→ fold  n next failed  r follow  PgUp/PgDn log  w wrap  esc back  R runs  ? keys  q quit"
	pickKeys   = " ↑↓ move  enter open  esc back  q quit"
)

var browseHelp = []string{
	"",
	"  ↑ ↓  k j      move in the tree",
	"  ← →  h l      fold or leave a node, open or enter it",
	"  space         fold or open the node",
	"  e  c          open every node, fold all but what needs a look",
	"  n             the next step that failed",
	"  r             follow the step that runs",
	"  g  G          the first and the last line of the tree",
	"",
	"  PgUp PgDn     a page of the log up or down (also u d, b f)",
	"  K  J          a line of the log up or down",
	"  t  T          the top of the log, its end (and follow it)",
	"  enter  z      the log alone, the tree again",
	"  w             wrap the lines too long for the pane, or cut them",
	"",
	"  [  ]          the run before this one, the run after it",
	"  R             list the runs, to open one",
	"  esc           back: to the tree, and from the tree to the runs",
	"",
	"  ?             these keys",
	"  q             quit",
}

// view renders the browser for a terminal of cols by rows.
func (b *runBrowser) view(cols, rows int) []string {
	width := cols - 1
	if b.root == nil {
		lines := []string{b.pt.paint(colorFaint, fit(fmt.Sprintf(" %d runs, the latest first", len(b.history)), width))}
		lines = append(lines, b.pickLines(max(rows-2, 1), width)...)
		foot := b.pt.paint(colorFaint, fit(pickKeys, width))
		if b.notice != "" {
			foot = b.pt.paint(colorWait, fit(" "+cleanLine(b.notice), width))
		}
		return append(lines, foot)
	}
	// Which of the listed runs this is, and when it started.
	where := b.params
	if at := b.place(); at >= 0 && len(b.history) > 1 {
		where = fmt.Sprintf("run %d of %d", len(b.history)-at, len(b.history))
		if !b.root.started.IsZero() {
			where += ", " + startedText(b.root.started)
		}
		where = strings.TrimRight(where+"  "+b.params, " ")
	}
	lines := []string{b.pt.header(b.name, b.runID, where, b.elapsed, width)}
	body := max(rows-2, 1)
	if b.picking {
		lines = append(lines, b.pickLines(body, width)...)
		return append(lines, b.pt.paint(colorFaint, fit(pickKeys, width)))
	}

	// A terminal too narrow for both shows the tree, or with enter the log.
	narrow := width < browseMinTree+3+browseMinPane
	treeWidth := 0
	var tree []string
	if !b.zoom {
		tree, treeWidth = b.treeLines(body, width, narrow)
	}
	paneWidth := width - treeWidth
	if treeWidth > 0 {
		paneWidth -= 3
	}
	var pane []string
	switch {
	case narrow && !b.zoom:
	case b.help:
		for _, line := range browseHelp {
			pane = append(pane, fit(line, paneWidth))
		}
	default:
		pane = b.paneLines(body, paneWidth)
	}
	for i := range body {
		var line string
		if treeWidth > 0 {
			if i < len(tree) {
				line = tree[i]
			} else {
				line = strings.Repeat(" ", treeWidth)
			}
			if !narrow {
				line += b.pt.paint(colorFaint, " │ ")
			}
		}
		if i < len(pane) {
			line += pane[i]
		}
		lines = append(lines, line)
	}
	status := strings.ReplaceAll(b.runStatus.String(), "_", " ")
	if b.follow && b.active {
		status += ", following"
	}
	if b.notice != "" {
		return append(lines, b.pt.paint(colorWait, fit(" "+cleanLine(b.notice), width)))
	}
	foot := fit(" "+status+" ·"+browseKeys, width)
	return append(lines, b.pt.paint(colorFaint, foot))
}

// pickLines lists the runs, the latest first, scrolled to keep the one to
// open on screen: when each started, how it ended, how long it took and
// what it was given, after its DAG when the runs are of several.
func (b *runBrowser) pickLines(height, width int) []string {
	names := 0
	for _, run := range b.history {
		if run.Name != b.history[0].Name {
			names = max(names, runewidth.StringWidth(run.Name), runewidth.StringWidth(b.history[0].Name))
		}
	}
	names = min(names, 32)
	top := max(min(b.pick-height/2, len(b.history)-height), 0)
	lines := make([]string, 0, height)
	for i := top; i < len(b.history) && i < top+height; i++ {
		run := b.history[i]
		status := runNodeStatus(run.Status)
		started := parseTimeOr(cmp.Or(run.StartedAt, run.QueuedAt), time.Time{})
		when, took := "not started", ""
		if !started.IsZero() {
			when = startedText(started)
			if end := parseTimeOr(run.FinishedAt, time.Time{}); !end.Before(started) {
				took = stringutil.FormatDuration(end.Sub(started).Truncate(100 * time.Millisecond))
			}
		}
		mark := " "
		if run.DAGRunID == b.runID && run.Name == b.name {
			mark = "*"
		}
		text := fmt.Sprintf(" %s %4d  ", mark, len(b.history)-i)
		if names > 0 {
			text += runewidth.FillRight(fit(cleanLine(run.Name), names), names) + "  "
		}
		text += fmt.Sprintf("%-19s  %-19s  %8s  %s  %s", when,
			strings.ReplaceAll(run.Status.String(), "_", " "), took, run.DAGRunID, cleanLine(run.Params))
		text = fit(text, width)
		switch {
		case i == b.pick && b.pt.profile > colorprofile.Ascii:
			text = "\x1b[7m" + text + "\x1b[27m"
		case i == b.pick:
			text = ">" + text[1:]
		default:
			text = b.pt.paint(statusColor(status), text)
		}
		lines = append(lines, text)
	}
	for len(lines) < height {
		lines = append(lines, "")
	}
	return lines
}

// browseMinTree and browseMinPane are the least columns the tree and the
// pane are shown in side by side.
const (
	browseMinTree = 24
	browseMinPane = 20
)

// treeLines renders the rows of the tree that fit height, scrolled to keep
// the cursor on screen, each padded to the width it returns: what the tree
// needs of the left half, or all of width when whole is set.
func (b *runBrowser) treeLines(height, width int, whole bool) ([]string, int) {
	rows := b.rows()
	at := 0
	type cell struct{ left, right string }
	cells := make([]cell, len(rows))
	leftCol, rightCol := 0, 0
	for i, r := range rows {
		n := r.node
		if n.id == b.cursor {
			at = i
		}
		fold := "  "
		if len(n.children) > 0 {
			fold = "▾ "
			if b.isFolded(n) {
				fold = "▸ "
			}
		}
		cells[i].left = strings.Repeat("  ", r.depth) + fold + treeIcon(n) + " " + cleanLine(n.name)
		cells[i].right = b.took(n)
		leftCol = max(leftCol, runewidth.StringWidth(cells[i].left))
		rightCol = max(rightCol, runewidth.StringWidth(cells[i].right))
	}
	total := min(leftCol+2+rightCol+1, max(width/2, browseMinTree))
	if whole {
		total = width
	}
	leftCol = max(total-2-rightCol-1, 1)

	if at < b.top {
		b.top = at
	}
	if at >= b.top+height {
		b.top = at - height + 1
	}
	b.top = max(min(b.top, len(rows)-height), 0)

	var lines []string
	for i := b.top; i < len(rows) && i < b.top+height; i++ {
		n := rows[i].node
		left := fit(cells[i].left, leftCol)
		left += strings.Repeat(" ", leftCol-runewidth.StringWidth(left))
		right := strings.Repeat(" ", rightCol-runewidth.StringWidth(cells[i].right)) + cells[i].right
		text := " " + left + "  " + right
		switch {
		case n.id == b.cursor && b.pt.profile > colorprofile.Ascii:
			text = "\x1b[7m" + text + "\x1b[27m"
		case n.id == b.cursor:
			text = ">" + text[1:]
		case !n.ran && !n.status.IsSuccess():
			text = b.pt.paint(colorFaint, text)
		default:
			// Color the icon and the time; the name stays as the
			// terminal prints text.
			icon := treeIcon(n)
			if j := strings.Index(left, icon); j >= 0 {
				left = left[:j] + b.pt.paint(treeColor(n), icon) + left[j+len(icon):]
			}
			text = " " + left + "  " + b.pt.paint(treeColor(n), right)
		}
		lines = append(lines, text)
	}
	return lines, total
}

func treeIcon(n *treeNode) string {
	switch {
	case isRunning(n.status):
		return "●"
	case n.status == ir.NodeWaiting:
		return "⏸"
	case n.status == ir.NodeSkipped:
		return "⊘"
	case !n.ran && n.status == ir.NodeNotStarted:
		return "·"
	case !n.ran && !n.status.IsSuccess():
		// It was aborted or rejected before its turn.
		return "⊘"
	case failed(n):
		return "✗"
	case n.attention():
		// It succeeded, or was let to, over something that failed.
		return "!"
	default:
		return "✓"
	}
}

func treeColor(n *treeNode) color.Color {
	if !failed(n) && !isRunning(n.status) && n.status != ir.NodeWaiting && n.attention() {
		return colorWait
	}
	return statusColor(n.status)
}

// took is how long the node ran, or why it did not.
func (b *runBrowser) took(n *treeNode) string {
	if n.status == ir.NodeSkipped || (!n.ran && !n.status.IsSuccess()) {
		return strings.ReplaceAll(n.status.String(), "_", " ")
	}
	if n.started.IsZero() {
		return ""
	}
	end := n.finished
	if end.IsZero() || end.Before(n.started) {
		end = n.started.Add(b.elapsed - n.started.Sub(b.root.started))
		if end.Before(n.started) {
			end = n.started
		}
	}
	return stringutil.FormatDuration(end.Sub(n.started).Truncate(100 * time.Millisecond))
}

// paneLines renders the node under the cursor: what it is, where its log
// is, and as much of the log as fits.
func (b *runBrowser) paneLines(height, width int) []string {
	n := b.find(b.cursor)
	if n == nil {
		return nil
	}
	pt := b.pt
	took := b.took(n)
	// The end of a long path says which step it is.
	label := n.label()
	if over := runewidth.StringWidth(label) - max(width-12-runewidth.StringWidth(took), 1); over > 0 {
		label = runewidth.TruncateLeft(label, over+1, "…")
	}
	title := pt.pill(n.status) + " " + label
	if took != "" {
		title += pt.paint(colorFaint, "  "+took)
	}
	lines := []string{title}
	note := func(label, text string) {
		if text == "" {
			return
		}
		for i, piece := range fold(cleanLine(text), width-len(label), width-len(label)) {
			if i == 0 {
				lines = append(lines, pt.paint(colorFaint, label)+piece)
			} else {
				lines = append(lines, strings.Repeat(" ", len(label))+piece)
			}
		}
	}
	if n.dag != "" && n.dag != n.name {
		note("  dag ", n.dag)
	}
	note(" with ", n.params)
	// A script of many lines shows its first few.
	const shown = 6
	for i, command := range n.commands {
		if i == shown {
			note("      ", fmt.Sprintf("… %d more lines", len(n.commands)-shown))
			break
		}
		label := "      "
		if i == 0 {
			label = "  run "
		}
		note(label, command)
	}
	note("  log ", n.stdout)
	for i, line := range strings.Split(strings.TrimSpace(n.errText), "\n") {
		if line == "" {
			continue
		}
		label := "      "
		if i == 0 {
			label = "error "
		}
		lines = append(lines, pt.paint(colorFail, label+fit(cleanLine(line), width-6)))
	}
	lines = append(lines, pt.paint(colorFaint, strings.Repeat("─", width)))

	room := max(height-len(lines), 1)
	text := b.log.read(n.stdout, n.stderr)
	if b.wrap {
		text = b.log.wrapped(width)
	}
	if len(text) == 0 {
		return append(lines, pt.paint(colorFaint, " no output"))
	}
	last := max(len(text)-room, 0)
	if b.tail || b.logTop > last {
		b.logTop = last
	}
	if b.logTop == last {
		// At the end of a log, stay there as it grows.
		b.tail = true
	}
	for _, line := range text[b.logTop:min(b.logTop+room, len(text))] {
		switch line {
		case browseStderrMark:
			lines = append(lines, pt.paint(colorFaint, fit("── stderr "+strings.Repeat("─", width), width)))
			continue
		case browseCutMark:
			lines = append(lines, pt.paint(colorFaint, fit("… the log file holds what came before", width)))
			continue
		}
		lines = append(lines, fit(line, width))
	}
	if b.logTop < last {
		more := fmt.Sprintf(" %d more lines ↓", len(text)-b.logTop-room)
		lines[len(lines)-1] = pt.paint(colorFaint, fit(more, width))
	}
	return lines
}

// browseStderrMark is the line a browseLog puts between a step's stdout
// and its stderr.
const browseStderrMark = "\x00stderr"

// browseCutMark is the line a browseLog begins a log with whose start it
// did not read.
const browseCutMark = "\x00cut"

// browseLog holds the lines last read of a step's logs, and reads them
// again when a file changed.
type browseLog struct {
	stdout, stderr string
	stamp          [2]logStamp
	lines          []string
	// folded is lines wrapped at foldedAt columns, until lines are read
	// again.
	folded   []string
	foldedAt int
}

// wrapped returns the lines last read, each longer than width on as many
// lines as it takes.
func (l *browseLog) wrapped(width int) []string {
	if l.foldedAt == width && l.folded != nil {
		return l.folded
	}
	l.folded, l.foldedAt = make([]string, 0, len(l.lines)), width
	for _, line := range l.lines {
		if runewidth.StringWidth(line) <= width {
			l.folded = append(l.folded, line)
			continue
		}
		l.folded = append(l.folded, fold(line, width, width)...)
	}
	return l.folded
}

type logStamp struct {
	size    int64
	changed time.Time
}

// read returns the cleaned lines of the end of the log at stdout, then,
// after browseStderrMark, those of stderr when it is another file that
// holds something.
func (l *browseLog) read(stdout, stderr string) []string {
	if stderr == stdout {
		stderr = ""
	}
	var stamp [2]logStamp
	for i, path := range []string{stdout, stderr} {
		if info, err := os.Stat(path); path != "" && err == nil {
			stamp[i] = logStamp{info.Size(), info.ModTime()}
		}
	}
	if l.stdout == stdout && l.stderr == stderr && l.stamp == stamp {
		return l.lines
	}
	l.stdout, l.stderr, l.stamp = stdout, stderr, stamp
	l.lines, l.folded = nil, nil
	for i, path := range []string{stdout, stderr} {
		lines, cut := logEnd(path, browseLogBytes)
		if len(lines) == 0 {
			continue
		}
		if i == 1 {
			l.lines = append(l.lines, browseStderrMark)
		}
		if cut {
			l.lines = append(l.lines, browseCutMark)
		}
		for _, line := range lines {
			l.lines = append(l.lines, cleanLine(line))
		}
	}
	return l.lines
}
