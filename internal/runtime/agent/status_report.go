// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

package agent

import (
	"cmp"
	"errors"
	"fmt"
	"io"
	"os"
	"slices"
	"strings"
	"time"

	"github.com/charmbracelet/colorprofile"
	"github.com/dagucloud/dagu/v2/internal/ir"
)

// statusTailBytes is how much of the end of a step's log is read for the
// pane, which shows regionWindowLines of it.
const statusTailBytes = 64 << 10

// SubRunStatus reads the status of a sub-DAG run of the run a StatusReport
// shows.
type SubRunStatus func(dagRunID string) (*ir.DAGRunStatus, error)

// ReportOptions says how a StatusReport is written. The report prints
// StatusCommand followed by --step <step>.
type ReportOptions struct {
	Width         int
	Profile       colorprofile.Profile
	WebURL        string
	StatusCommand string
}

// StatusReport is a stored run shown as the report dagu start ends with,
// so a run watched and one looked up later read the same.
type StatusReport struct {
	report *runReport
	// raw is each step's stored node by key, read for its stderr log.
	raw map[string]*ir.Node
}

// NewStatusReport builds the report of status at now. subRun, when not
// nil, reads the sub-DAG runs listed under the steps that started them;
// one it cannot read is listed as the step that started it.
func NewStatusReport(status *ir.DAGRunStatus, subRun SubRunStatus, now time.Time) *StatusReport {
	r := &runReport{
		nodes:   make(map[string]*regionNode),
		subRuns: make(map[string]regionSubRun),
		name:    status.Name,
		runID:   status.DAGRunID,
		params:  status.Params,
		status:  status.Status,
		log:     status.Log,
		tail:    logTail,
	}
	if started := parseTimeOr(status.StartedAt, time.Time{}); !started.IsZero() {
		end := parseTimeOr(status.FinishedAt, now)
		if status.Status.IsActive() {
			end = now
		}
		r.started, r.elapsed = started, end.Sub(started)
	}
	s := &StatusReport{report: r, raw: make(map[string]*ir.Node)}
	for _, node := range status.Nodes {
		r.steps = append(r.steps, node.Step.Name)
		s.add(node.Step.Name, "", node, subRun, 0)
	}
	for _, node := range handlersRun(status) {
		s.add(node.Step.Name, "", node, subRun, 0)
	}
	// The pane of a running run shows the step that started last.
	var latest time.Time
	for key, n := range r.nodes {
		if isRunning(n.status) && !n.started.Before(latest) {
			r.focus, latest = key, n.started
		}
	}
	return s
}

// handlersRun returns the handlers of status that started.
func handlersRun(status *ir.DAGRunStatus) []*ir.Node {
	var nodes []*ir.Node
	for _, n := range []*ir.Node{status.OnInit, status.OnWait, status.OnSuccess, status.OnFailure, status.OnAbort, status.OnExit} {
		if n != nil && n.Status != ir.NodeNotStarted {
			nodes = append(nodes, n)
		}
	}
	return nodes
}

func (s *StatusReport) add(key, runID string, node *ir.Node, subRun SubRunStatus, depth int) {
	r := s.report
	started := parseTimeOr(node.StartedAt, time.Time{})
	n := &regionNode{
		name:    node.Step.Name,
		runID:   runID,
		status:  node.Status,
		started: started,
		log:     node.Stdout,
		ran:     !started.IsZero(),
	}
	if !isRunning(node.Status) {
		n.finished = parseTimeOr(node.FinishedAt, started)
	}
	r.nodes[key], s.raw[key] = n, node
	// Each sub-DAG level takes two of the report's indents.
	if subRun == nil || 2*(depth+1) > regionReportDepth {
		return
	}
	for _, sub := range node.SubRuns {
		if _, ok := r.subRuns[sub.DAGRunID]; ok {
			continue
		}
		r.subRuns[sub.DAGRunID] = regionSubRun{parent: key, item: cmp.Or(strings.Trim(sub.ParallelItem, `"`), sub.Node), dag: sub.DAGName}
		r.subRunOrder = append(r.subRunOrder, sub.DAGRunID)
		child, err := subRun(sub.DAGRunID)
		if err != nil || child == nil {
			continue
		}
		for _, cn := range append(slices.Clone(child.Nodes), handlersRun(child)...) {
			s.add(subRunKey(sub.DAGRunID, cn.Step.Name), sub.DAGRunID, cn, subRun, depth+1)
		}
	}
}

// Write writes the report.
func (s *StatusReport) Write(w io.Writer, opts ReportOptions) error {
	r := *s.report
	r.webURL, r.statusCommand = opts.WebURL, opts.StatusCommand
	lines := painter{profile: opts.Profile}.report(&r, opts.Width)
	_, err := io.WriteString(w, strings.Join(lines, "\n")+"\n")
	return err
}

// ErrUnknownStep is returned for a step the run does not have.
var ErrUnknownStep = errors.New("unknown step")

// WriteStep writes the report's line for the step at path with its log's
// path, then the step's stdout log and, under a heading, its stderr log when
// that is a separate, non-empty file. A sub-DAG run's step is at
// parent/item/step, where item is the parallel item or the sub-DAG's name.
func (s *StatusReport) WriteStep(w io.Writer, path string, opts ReportOptions) error {
	r := s.report
	key, ok := "", false
	for k := range r.nodes {
		if r.stepPath(k) == path {
			key, ok = k, true
			break
		}
	}
	if !ok {
		names := slices.Clone(r.steps)
		var handlers []string
		for k, n := range r.nodes {
			if n.runID == "" && !slices.Contains(r.steps, k) {
				handlers = append(handlers, k)
			}
		}
		r.sortByStart(handlers)
		names = append(names, handlers...)
		return fmt.Errorf("%w %q; the run's steps are %s, and a sub-DAG run's step is parent/item/step",
			ErrUnknownStep, path, strings.Join(names, ", "))
	}

	pt := painter{profile: opts.Profile}
	n, raw := r.nodes[key], s.raw[key]
	row := nodeRow(n, 0)
	row.name = path
	line := pt.stepRows([]reportRow{row}, opts.Width)[0]
	if n.log != "" {
		line += "  " + pt.paint(colorFaint, n.log)
	}
	if _, err := io.WriteString(w, line+"\n"); err != nil {
		return err
	}
	if err := copyLog(w, n.log); err != nil {
		return err
	}
	if raw.Stderr == "" || raw.Stderr == raw.Stdout {
		return nil
	}
	if info, err := os.Stat(raw.Stderr); err != nil || info.Size() == 0 {
		return nil
	}
	if _, err := io.WriteString(w, pt.paint(colorFaint, "stderr: "+raw.Stderr)+"\n"); err != nil {
		return err
	}
	return copyLog(w, raw.Stderr)
}

// copyLog copies the log at path to w as the step wrote it.
func copyLog(w io.Writer, path string) error {
	if path == "" {
		return nil
	}
	f, err := os.Open(path) //nolint:gosec // a log of the run
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	defer func() { _ = f.Close() }()
	_, err = io.Copy(w, f)
	return err
}

// stepPath names the step under key as --step takes it: parent/item/step,
// with each sub-DAG run named by its parallel item or its DAG.
func (r *runReport) stepPath(key string) string {
	var parts []string
	for range 16 {
		n, ok := r.nodes[key]
		if !ok {
			break
		}
		parts = append(parts, n.name)
		if n.runID == "" {
			break
		}
		sub, ok := r.subRuns[n.runID]
		if !ok {
			break
		}
		parts = append(parts, cmp.Or(sub.item, sub.dag, n.runID))
		key = sub.parent
	}
	slices.Reverse(parts)
	return strings.Join(parts, "/")
}

// logTail returns the last regionWindowLines lines of n's log, cleaned as
// the region cleans a step's output.
func logTail(n *regionNode) []string {
	all, _ := logEnd(n.log, statusTailBytes)
	all = all[max(len(all)-regionWindowLines, 0):]
	lines := make([]string, len(all))
	for i, line := range all {
		lines[i] = cleanLine(line)
	}
	return lines
}

// logEnd reads the whole lines in the last limit bytes of the log at path,
// and says whether the log holds more before them.
func logEnd(path string, limit int64) (lines []string, cut bool) {
	if path == "" {
		return nil, false
	}
	f, err := os.Open(path) //nolint:gosec // a log of the run
	if err != nil {
		return nil, false
	}
	defer func() { _ = f.Close() }()
	info, err := f.Stat()
	if err != nil || info.IsDir() {
		return nil, false
	}
	offset := max(info.Size()-limit, 0)
	buf := make([]byte, info.Size()-offset)
	if _, err := f.ReadAt(buf, offset); err != nil && !errors.Is(err, io.EOF) {
		return nil, false
	}
	text := strings.TrimRight(string(buf), "\n")
	if text == "" {
		return nil, false
	}
	all := strings.Split(text, "\n")
	if offset > 0 && len(all) > 1 {
		// The first line read may be the end of a longer one.
		all = all[1:]
	}
	return all, offset > 0
}

// startedText formats t as dagu shows times.
func startedText(t time.Time) string {
	return t.Local().Format("2006-01-02 15:04:05")
}
