// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

package agent

import (
	"cmp"
	"fmt"
	"image/color"
	"slices"
	"strings"
	"time"
	"unicode"

	"github.com/dagucloud/dagu/v2/internal/cmn/stringutil"
	"github.com/dagucloud/dagu/v2/internal/ir"
	"github.com/mattn/go-runewidth"
)

const (
	// regionReportListed bounds the sub-DAG runs listed under a step and the
	// failed steps' logs in the final report, so hundreds of sub-DAG runs
	// print a screenful.
	regionReportListed = 5
	// regionReportDepth is the deepest indent of a row in the final report.
	regionReportDepth = 8
)

// Reported reports whether the display printed its final report, the run's
// whole summary on the terminal.
func (p *RegionProgressDisplay) Reported() bool {
	return p.reported.Load()
}

// printFinal replaces the region with the run's report, which scrolls like
// any output and so is not cut to the region's rows.
func (p *RegionProgressDisplay) printFinal() {
	s := p.state(time.Now())
	cols, rows := p.size()
	p.draw(p.report(p.finalReport(s), max(cols-1, 20)), cols, rows)
	p.drawn = nil
	p.reported.Store(true)
}

// finalReport copies what the final report shows.
func (p *RegionProgressDisplay) finalReport(s regionState) *runReport {
	p.mu.Lock()
	defer p.mu.Unlock()

	r := &runReport{
		steps:         slices.Clone(p.steps),
		nodes:         make(map[string]*regionNode, len(p.nodes)),
		subRuns:       p.subRuns,
		subRunOrder:   p.subRunOrder,
		runID:         p.dagRunID,
		params:        p.params,
		status:        p.status,
		elapsed:       s.elapsed,
		focus:         s.focus,
		log:           p.schedulerLog,
		webURL:        p.webURL,
		statusCommand: p.statusCommand,
	}
	if p.dag != nil {
		r.name = p.dag.Name
	}
	for key, n := range p.nodes {
		c := *n
		c.lines = slices.Clone(n.lines)
		r.nodes[key] = &c
	}
	return r
}

// runReport is what a run's report shows. nodes is keyed as in the region:
// the DAG's own steps by name, a sub-DAG run's steps by subRunKey.
type runReport struct {
	steps       []string
	nodes       map[string]*regionNode
	subRuns     map[string]regionSubRun
	subRunOrder []string

	name, runID, params string
	status              ir.Status
	elapsed             time.Duration
	// started is when the run started; the totals print it when set.
	started time.Time
	// focus is the step whose output the pane shows when no step failed,
	// or while the run is active.
	focus string
	// tail reads the last lines of a step's output from elsewhere, such as
	// its log, when lines holds none.
	tail func(*regionNode) []string

	log, webURL, statusCommand string
}

// reportRow is a line of the report's step list: a step, a sub-DAG run, or
// a note for the sub-DAG runs left out.
type reportRow struct {
	depth  int
	status ir.NodeStatus
	ran    bool
	name   string
	// right is the step's duration, or why it has none.
	right string
	note  bool
}

// report renders r. A run that did not succeed shows the pane of the step
// that failed first.
func (pt painter) report(r *runReport, width int) []string {
	bySubRun := make(map[string][]string)
	var handlers, failed []string
	for key, n := range r.nodes {
		switch {
		case n.runID != "":
			bySubRun[n.runID] = append(bySubRun[n.runID], key)
		case !slices.Contains(r.steps, key):
			handlers = append(handlers, key)
		}
		if n.ran && n.status.IsDone() && !n.status.IsSuccess() && n.status != ir.NodeSkipped {
			failed = append(failed, key)
		}
	}
	for _, keys := range bySubRun {
		r.sortByStart(keys)
	}
	r.sortByStart(handlers)
	// The step that failed first is the cause: a step that started a
	// failed sub-DAG run fails after the sub-DAG's step.
	slices.SortStableFunc(failed, func(a, b string) int {
		return cmp.Or(r.nodes[a].finished.Compare(r.nodes[b].finished), strings.Compare(a, b))
	})

	statuses := make([]ir.NodeStatus, 0, len(r.steps))
	var rows []reportRow
	for _, name := range r.steps {
		statuses = append(statuses, r.nodes[name].status)
		rows = r.appendRows(rows, name, 0, bySubRun)
	}
	for _, key := range handlers {
		rows = r.appendRows(rows, key, 0, bySubRun)
	}

	lines := []string{pt.header(r.name, r.runID, r.params, r.elapsed, width), pt.barLine(statuses, width)}
	lines = append(lines, pt.stepRows(rows, width)...)
	if !r.status.IsSuccess() {
		cause := r.focus
		if len(failed) > 0 && !r.status.IsActive() {
			cause = failed[0]
		}
		if n, ok := r.nodes[cause]; ok {
			pane := *n
			if pane.lines == nil && pane.partial == "" && r.tail != nil {
				pane.lines = r.tail(n)
			}
			lines = append(lines, pt.pane(pane, r.label(cause), "", regionWindowLines, width)...)
		}
	}
	lines = append(lines, pt.paint(statusColorOf(r.status), fit(r.totals(), width)))
	lines = append(lines, pt.logs(r, failed, width)...)
	return append(lines, pt.seeLines(r)...)
}

func (r *runReport) sortByStart(keys []string) {
	slices.SortFunc(keys, func(a, b string) int {
		return cmp.Or(r.nodes[a].started.Compare(r.nodes[b].started), strings.Compare(a, b))
	})
}

func (r *runReport) label(key string) string {
	return stepLabel(r.nodes, r.subRuns, key)
}

// stepLabel names the step under key by its path from the run's own steps,
// such as sections › xfs_bs4k_ss4k › start.
func stepLabel(nodes map[string]*regionNode, subRuns map[string]regionSubRun, key string) string {
	var parts []string
	for range 16 {
		n, ok := nodes[key]
		if !ok {
			break
		}
		parts = append(parts, printable(stringutil.StripANSI(n.name)))
		if n.runID == "" {
			break
		}
		sub, ok := subRuns[n.runID]
		if !ok {
			break
		}
		if sub.item != "" {
			parts = append(parts, printable(stringutil.StripANSI(sub.item)))
		}
		key = sub.parent
	}
	slices.Reverse(parts)
	return strings.Join(parts, " › ")
}

// appendRows appends the row of the step under key and, indented under it,
// the sub-DAG runs it started with their steps. A step that started more
// than regionReportListed sub-DAG runs lists only those that did not
// succeed, up to regionReportListed, and a count for the rest.
func (r *runReport) appendRows(rows []reportRow, key string, depth int, bySubRun map[string][]string) []reportRow {
	rows = append(rows, nodeRow(r.nodes[key], depth))
	if depth >= regionReportDepth {
		return rows
	}
	var runs []string
	for _, id := range r.subRunOrder {
		if r.subRuns[id].parent == key {
			runs = append(runs, id)
		}
	}
	all := len(runs) <= regionReportListed
	succeeded, hidden, listed := 0, 0, 0
	for _, id := range runs {
		status := r.subRunStatus(id, bySubRun[id])
		if !all && (status.IsSuccess() || status == ir.NodeSkipped) {
			succeeded++
			continue
		}
		if listed == regionReportListed {
			hidden++
			continue
		}
		listed++
		sub := r.subRuns[id]
		name := cmp.Or(sub.item, sub.dag, id)
		rows = append(rows, reportRow{depth: depth + 1, status: status, ran: true, name: printable(stringutil.StripANSI(name))})
		for _, step := range bySubRun[id] {
			rows = r.appendRows(rows, step, depth+2, bySubRun)
		}
	}
	if succeeded > 0 {
		rows = append(rows, reportRow{depth: depth + 1, status: ir.NodeSucceeded, ran: true, note: true,
			name: fmt.Sprintf("%d %s succeeded", succeeded, plural(succeeded, "sub-DAG run"))})
	}
	if hidden > 0 {
		rows = append(rows, reportRow{depth: depth + 1, status: ir.NodeFailed, ran: true, note: true,
			name: fmt.Sprintf("%d more %s did not succeed", hidden, plural(hidden, "sub-DAG run"))})
	}
	return rows
}

// subRunStatus is the status that matters most among the steps of the
// sub-DAG run id, as on the bar. A run none of whose steps is known, as one
// a worker ran, is as the step that started it.
func (r *runReport) subRunStatus(id string, keys []string) ir.NodeStatus {
	if parent, ok := r.nodes[r.subRuns[id].parent]; ok && len(keys) == 0 {
		return parent.status
	}
	for _, s := range barRank {
		for _, key := range keys {
			if r.nodes[key].status == s {
				return s
			}
		}
	}
	return ir.NodeSucceeded
}

func nodeRow(n *regionNode, depth int) reportRow {
	row := reportRow{depth: depth, status: n.status, ran: n.ran, name: printable(stringutil.StripANSI(n.name))}
	if (!n.ran && !n.status.IsSuccess()) || n.status == ir.NodeSkipped {
		row.ran = false
		row.right = strings.ReplaceAll(n.status.String(), "_", " ")
		return row
	}
	end := n.finished
	if end.IsZero() {
		end = time.Now()
	}
	row.right = stringutil.FormatDuration(end.Sub(n.started).Truncate(100 * time.Millisecond))
	return row
}

// stepRows renders rows with the names in a column as wide as the longest,
// cut to fit width, and the durations right-aligned after it.
func (pt painter) stepRows(rows []reportRow, width int) []string {
	nameCol, rightCol := 0, 0
	for _, r := range rows {
		if !r.note {
			nameCol = max(nameCol, 2*r.depth+runewidth.StringWidth(r.name))
		}
		rightCol = max(rightCol, runewidth.StringWidth(r.right))
	}
	// Two columns of margin, the icon and a space, two spaces before right.
	nameCol = min(nameCol, max(width-4-2-rightCol, 1))
	lines := make([]string, 0, len(rows))
	for _, r := range rows {
		indent := strings.Repeat("  ", r.depth)
		icon, c := reportIcon(r), statusColor(r.status)
		if !r.ran {
			c = colorFaint
		}
		if r.right == "" {
			lines = append(lines, "  "+indent+pt.paint(c, icon)+" "+fit(r.name, width-4-len(indent)))
			continue
		}
		if r.note {
			lines = append(lines, "  "+indent+pt.paint(c, icon)+" "+pt.paint(colorFaint, fit(r.name, width-4-len(indent))))
			continue
		}
		name := fit(r.name, max(nameCol-len(indent), 1))
		pad := strings.Repeat(" ", max(nameCol-len(indent)-runewidth.StringWidth(name), 0))
		right := strings.Repeat(" ", rightCol-runewidth.StringWidth(r.right)) + r.right
		if !r.ran {
			lines = append(lines, pt.paint(c, "  "+indent+icon+" "+name+pad+"  "+right))
			continue
		}
		lines = append(lines, "  "+indent+pt.paint(c, icon)+" "+name+pad+"  "+pt.paint(c, right))
	}
	return lines
}

func reportIcon(r reportRow) string {
	switch {
	case !r.ran:
		return "⊘"
	case r.status.IsSuccess():
		return "✓"
	case isRunning(r.status):
		return "●"
	case r.status == ir.NodeWaiting:
		return "⏸"
	default:
		return "✗"
	}
}

// totals is the line with the run's status, counts and time. It counts the
// DAG's own steps, as the bar does: ran those that ran and succeeded,
// failed those that ran and did not, skipped those that never ran, and
// pending those an active run has yet to run.
func (r *runReport) totals() string {
	ran, failed, skipped, pending := 0, 0, 0, 0
	for _, name := range r.steps {
		switch n := r.nodes[name]; {
		case n.status == ir.NodeNotStarted && r.status.IsActive(),
			isRunning(n.status), n.status == ir.NodeWaiting:
			pending++
		case !n.ran && !n.status.IsSuccess(), n.status == ir.NodeSkipped:
			skipped++
		case n.status.IsSuccess():
			ran++
		default:
			failed++
		}
	}
	word := []rune(strings.ReplaceAll(r.status.String(), "_", " "))
	word[0] = unicode.ToUpper(word[0])
	line := fmt.Sprintf("%s: %d ran", string(word), ran)
	if failed > 0 {
		line += fmt.Sprintf(", %d failed", failed)
	}
	if skipped > 0 {
		line += fmt.Sprintf(", %d skipped", skipped)
	}
	if pending > 0 {
		line += fmt.Sprintf(", %d pending", pending)
	}
	line += " in " + stringutil.FormatDuration(r.elapsed.Truncate(100*time.Millisecond))
	if !r.started.IsZero() {
		line += ", started " + startedText(r.started)
	}
	return line
}

// logs names the run's log and the failed steps' logs, each whole, folded
// over as many lines as it needs.
func (pt painter) logs(r *runReport, failed []string, width int) []string {
	if r.log == "" && len(failed) == 0 {
		return nil
	}
	const label, indent = "Log: ", "     "
	lines := []string{pt.paint(colorFaint, label)}
	for i, piece := range fold(r.log, width-len(label), width-len(indent)) {
		if i == 0 {
			lines[0] += piece
		} else {
			lines = append(lines, indent+piece)
		}
	}
	listed := 0
	for i, key := range failed {
		n := r.nodes[key]
		if n.log == "" {
			continue
		}
		if listed == regionReportListed {
			more := len(failed) - i
			lines = append(lines, pt.paint(colorFaint, fit(fmt.Sprintf("  … %d more failed %s", more, plural(more, "step")), width)))
			break
		}
		listed++
		prefix := "  " + fit(r.label(key), width/2) + ": "
		room := width - runewidth.StringWidth(prefix)
		for j, piece := range fold(n.log, room, width-len(indent)) {
			if j == 0 {
				lines = append(lines, pt.paint(colorFaint, prefix)+piece)
			} else {
				lines = append(lines, indent+piece)
			}
		}
	}
	return lines
}

// seeLines names the run's page in the web UI and its status command, which
// works without a server and, with a step in place of <step>, prints that
// step's whole output. Neither is cut to width: the terminal wraps them, so
// each copies as one line.
func (pt painter) seeLines(r *runReport) []string {
	var lines []string
	if r.webURL != "" {
		lines = append(lines, pt.paint(colorFaint, "Web: "+printable(r.webURL)))
	}
	if r.statusCommand != "" {
		lines = append(lines, pt.paint(colorFaint, "See: "+printable(r.statusCommand)+" --step <step>"))
	}
	return lines
}

func plural(n int, noun string) string {
	if n == 1 {
		return noun
	}
	return noun + "s"
}

func statusColorOf(s ir.Status) color.Color {
	if s == ir.Succeeded || s == ir.PartiallySucceeded {
		return colorDone
	}
	if s == ir.Failed || s == ir.Aborted {
		return colorFail
	}
	return colorText
}
