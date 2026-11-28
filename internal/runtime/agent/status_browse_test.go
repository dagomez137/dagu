// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

package agent

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/charmbracelet/colorprofile"
	"github.com/dagucloud/dagu/v2/internal/cmn/logpath"
	"github.com/dagucloud/dagu/v2/internal/ir"
	"github.com/mattn/go-runewidth"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// browseRun writes the logs and foreach records of a run under dir and
// returns its status and what reads its sub-DAG runs: build succeeded, and
// checks went on over the failure of the check of its second item, a
// sub-DAG run.
func browseRun(t *testing.T, dir string) (*ir.DAGRunStatus, SubRunStatus) {
	t.Helper()
	write := func(path, text string) string {
		t.Helper()
		require.NoError(t, os.MkdirAll(filepath.Dir(path), 0o750))
		require.NoError(t, os.WriteFile(path, []byte(text), 0o600))
		return path
	}
	writeJSON := func(path string, v any) {
		t.Helper()
		data, err := json.Marshal(v)
		require.NoError(t, err)
		write(path, string(data))
	}
	const start, end = "2026-11-26T10:00:00+01:00", "2026-11-26T10:00:05+01:00"

	checks := write(filepath.Join(dir, "checks.out"), "{}\n")
	items := logpath.ForeachStepDir(dir, "checks", nil)
	writeJSON(filepath.Join(items, logpath.ForeachItemsFile), ir.ForeachItems{Total: 2, Items: []ir.ForeachItemRef{
		{Index: 0, Key: "0", Label: "core.o"},
		{Index: 1, Key: "1", Label: "blk-mq.o"},
	}})
	for i, status := range []ir.NodeStatus{ir.NodeSucceeded, ir.NodeFailed} {
		itemDir := filepath.Join(items, string(rune('0'+i)))
		runID := "sub-" + string(rune('0'+i))
		write(filepath.Join(itemDir, "sparse.out"), "{}\n")
		writeJSON(filepath.Join(itemDir, logpath.ForeachItemStatusFile), ir.ForeachItemStatus{
			Index: i, Key: string(rune('0' + i)), Status: status, StartedAt: start, FinishedAt: end,
			Steps: []ir.ForeachBodyStepStatus{{Name: "sparse", Status: status, StartedAt: start, FinishedAt: end, Stdout: "sparse.out",
				SubRuns: []ir.SubDAGRun{{DAGRunID: runID, DAGName: "check-file", Params: "file=x"}}}},
		})
	}

	status := &ir.DAGRunStatus{
		Name: "series", DAGRunID: "run-1", Status: ir.PartiallySucceeded, StartedAt: start, FinishedAt: end,
		Nodes: []*ir.Node{
			{Step: ir.Step{Name: "build", Commands: []ir.CommandEntry{{Command: "make", Args: []string{"-j8"}, CmdWithArgs: "make -j8"}}},
				Status: ir.NodeSucceeded, StartedAt: start, FinishedAt: end,
				Stdout: write(filepath.Join(dir, "build.out"), "CC a.o\nCC b.o\n")},
			{Step: ir.Step{Name: "checks", ExecutorConfig: ir.ExecutorConfig{Type: ir.ExecutorTypeForeach},
				Foreach: &ir.ForeachConfig{Steps: []ir.Step{{Name: "sparse", Script: "sparse ${foreach.object}\nsort"}}}},
				Status: ir.NodePartiallySucceeded, StartedAt: start, FinishedAt: end, Stdout: checks},
		},
	}
	subRun := func(runID string) (*ir.DAGRunStatus, error) {
		check := &ir.Node{Step: ir.Step{Name: "check"}, Status: ir.NodeSucceeded, StartedAt: start, FinishedAt: end,
			Stdout: write(filepath.Join(dir, runID+".out"), "checking\n")}
		switch runID {
		case "sub-0":
		case "sub-1":
			check.Status, check.Error = ir.NodeFailed, "exit status 1"
			check.Stderr = write(filepath.Join(dir, runID+".err"), "blk-mq.c:7: warning: bad\n")
		default:
			return nil, errors.New("no such run")
		}
		return &ir.DAGRunStatus{Name: "check-file", DAGRunID: runID, Status: ir.Succeeded, Nodes: []*ir.Node{check}}, nil
	}
	return status, subRun
}

func browseScreen(b *runBrowser, cols, rows int) string {
	return strings.Join(b.view(cols, rows), "\n")
}

// treeID is the id of the node at path, the names from the root down.
func treeID(path ...string) string {
	return strings.Join(path, treeIDSep)
}

func TestRunTreeHoldsForeachItemsAndSubRuns(t *testing.T) {
	t.Parallel()

	status, subRun := browseRun(t, t.TempDir())
	root := newRunTree(status, subRun)

	var paths []string
	root.walk(0, func(n *treeNode, _ int) bool {
		paths = append(paths, strings.ReplaceAll(n.id, treeIDSep, "/"))
		return true
	})
	assert.Equal(t, []string{
		"series",
		"series/build",
		"series/checks",
		"series/checks/core.o",
		"series/checks/core.o/sparse",
		"series/checks/core.o/sparse/check",
		"series/checks/blk-mq.o",
		"series/checks/blk-mq.o/sparse",
		"series/checks/blk-mq.o/sparse/check",
	}, paths)

	assert.Equal(t, ir.NodePartiallySucceeded, root.status)
	assert.True(t, root.attention())
	assert.False(t, root.children[0].attention(), "build succeeded")
	sparse := root.children[1].children[1].children[0]
	assert.Equal(t, "check-file", sparse.dag)
	assert.Equal(t, "file=x", sparse.params)
	assert.Equal(t, "checks › blk-mq.o › sparse › check", sparse.children[0].label())
}

func TestBrowserOpensOnTheFailedStepWithItsLog(t *testing.T) {
	t.Parallel()

	status, subRun := browseRun(t, t.TempDir())
	b := newRunBrowser(painter{profile: colorprofile.Ascii})
	b.load(status, subRun, time.Now())

	assert.Equal(t, treeID("series", "checks", "blk-mq.o", "sparse", "check"), b.cursor)
	screen := browseScreen(b, 120, 20)
	// What succeeded is folded, and what failed is open down to the step.
	assert.NotContains(t, screen, "core.o/")
	assert.Contains(t, screen, "▸ ✓ core.o")
	assert.Contains(t, screen, "▾ ✗ blk-mq.o")
	assert.Contains(t, screen, "! checks")
	assert.Contains(t, screen, ">")
	// The pane holds the step's output, then its stderr.
	assert.Contains(t, screen, "[FAILED] checks › blk-mq.o › sparse › check")
	assert.Contains(t, screen, "error exit status 1")
	assert.Less(t, strings.Index(screen, "checking"), strings.Index(screen, "blk-mq.c:7: warning: bad"))
	for line := range strings.SplitSeq(screen, "\n") {
		assert.LessOrEqual(t, len([]rune(line)), 120, line)
	}
}

func TestBrowserKeysWalkAndFoldTheTree(t *testing.T) {
	t.Parallel()

	status, subRun := browseRun(t, t.TempDir())
	b := newRunBrowser(painter{profile: colorprofile.Ascii})
	b.load(status, subRun, time.Now())
	press := func(keys ...string) {
		for _, key := range keys {
			require.False(t, b.key(key, 20))
		}
	}

	press("g", "down")
	assert.Equal(t, treeID("series", "build"), b.cursor)
	screen := browseScreen(b, 120, 20)
	assert.Contains(t, screen, "CC b.o")
	// The pane says what the step ran, before where its log is.
	assert.Less(t, strings.Index(screen, "run make -j8"), strings.Index(screen, "log "))

	// Left on a leaf goes to its parent, and again folds it.
	press("left")
	assert.Equal(t, treeID("series"), b.cursor)
	press("left")
	assert.NotContains(t, browseScreen(b, 120, 20), "build")
	press("right", "right")
	assert.Equal(t, treeID("series", "build"), b.cursor)

	// e opens every node, c folds all but the way to what failed.
	press("e")
	assert.Contains(t, browseScreen(b, 120, 20), "▾ ✓ core.o")
	press("c")
	assert.Contains(t, browseScreen(b, 120, 20), "▸ ✓ core.o")

	press("n")
	assert.Equal(t, treeID("series", "checks", "blk-mq.o", "sparse", "check"), b.cursor)

	// The log alone takes the whole width.
	press("enter")
	assert.NotContains(t, browseScreen(b, 120, 20), "│")
	press("z", "?")
	assert.Contains(t, browseScreen(b, 120, 20), "follow the step that runs")

	assert.True(t, b.key("q", 20))
}

func TestBrowserFollowsTheRunningStep(t *testing.T) {
	t.Parallel()

	const start = "2026-11-26T10:00:00+01:00"
	status := &ir.DAGRunStatus{Name: "series", DAGRunID: "run-1", Status: ir.Running, StartedAt: start, Nodes: []*ir.Node{
		{Step: ir.Step{Name: "build"}, Status: ir.NodeRunning, StartedAt: start},
		{Step: ir.Step{Name: "test"}, Status: ir.NodeNotStarted},
	}}
	b := newRunBrowser(painter{profile: colorprofile.Ascii})
	b.load(status, nil, time.Now())
	assert.Equal(t, treeID("series", "build"), b.cursor)

	status.Nodes[0].Status, status.Nodes[0].FinishedAt = ir.NodeSucceeded, start
	status.Nodes[1].Status, status.Nodes[1].StartedAt = ir.NodeRunning, start
	b.load(status, nil, time.Now())
	assert.Equal(t, treeID("series", "test"), b.cursor)

	// Between two steps none runs: the cursor waits for the next.
	status.Nodes[1].Status, status.Nodes[1].FinishedAt = ir.NodeSucceeded, start
	status.Nodes = append(status.Nodes, &ir.Node{Step: ir.Step{Name: "report"}, Status: ir.NodeNotStarted})
	b.load(status, nil, time.Now())
	assert.Equal(t, treeID("series", "test"), b.cursor)
	assert.Contains(t, browseScreen(b, 100, 10), "following")
	status.Nodes[2].Status, status.Nodes[2].StartedAt = ir.NodeRunning, start
	b.load(status, nil, time.Now())
	assert.Equal(t, treeID("series", "report"), b.cursor)
	status.Nodes = status.Nodes[:2]
	status.Nodes[1].Status = ir.NodeRunning
	b.load(status, nil, time.Now())

	// A key that moves the cursor keeps it where it was put.
	b.key("up", 20)
	b.load(status, nil, time.Now())
	assert.Equal(t, treeID("series", "build"), b.cursor)
	b.key("r", 20)
	assert.Equal(t, treeID("series", "test"), b.cursor)
}

func TestBrowserScrollsALongLog(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	var text strings.Builder
	for i := range 100 {
		text.WriteString("line " + string(rune('a'+i%26)) + " " + strings.Repeat("x", i) + "\n")
	}
	out := filepath.Join(dir, "build.out")
	require.NoError(t, os.WriteFile(out, []byte(text.String()), 0o600))
	const start = "2026-11-26T10:00:00+01:00"
	status := &ir.DAGRunStatus{Name: "series", DAGRunID: "run-1", Status: ir.Failed, StartedAt: start, FinishedAt: start, Nodes: []*ir.Node{
		{Step: ir.Step{Name: "build"}, Status: ir.NodeFailed, StartedAt: start, FinishedAt: start, Stdout: out},
	}}
	b := newRunBrowser(painter{profile: colorprofile.Ascii})
	b.load(status, nil, time.Now())

	// It opens at the end of the log.
	screen := browseScreen(b, 60, 12)
	assert.Contains(t, screen, "line v "+strings.Repeat("x", 30))
	assert.NotContains(t, screen, "more lines")

	b.key("t", 12)
	screen = browseScreen(b, 60, 12)
	assert.Contains(t, screen, "line a \n")
	assert.Contains(t, screen, "more lines")

	b.key("pgdn", 12)
	assert.NotContains(t, browseScreen(b, 60, 12), "line a \n")
	b.key("T", 12)
	assert.NotContains(t, browseScreen(b, 60, 12), "more lines")
}

func TestDecodeKeys(t *testing.T) {
	t.Parallel()

	assert.Equal(t, []string{"up", "down", "j", "pgdn", "enter", "home", "quit"},
		decodeKeys([]byte("\x1b[A\x1bOBj\x1b[6~\r\x1b[1~\x03")))
	// An unknown sequence is dropped, and an escape by itself is a key.
	assert.Equal(t, []string{"q"}, decodeKeys([]byte("\x1b[1;5Zq")))
	assert.Equal(t, []string{"esc"}, decodeKeys([]byte("\x1b")))
}

// A node that was open for the step running under it stays open around the
// cursor when that step, and so the node, succeeds.
func TestBrowserKeepsTheCursorInSight(t *testing.T) {
	t.Parallel()

	const start = "2026-11-26T10:00:00+01:00"
	child := &ir.DAGRunStatus{Name: "kernel", DAGRunID: "sub", Status: ir.Running, StartedAt: start, Nodes: []*ir.Node{
		{Step: ir.Step{Name: "build"}, Status: ir.NodeRunning, StartedAt: start},
	}}
	status := &ir.DAGRunStatus{Name: "series", DAGRunID: "run-1", Status: ir.Running, StartedAt: start, Nodes: []*ir.Node{
		{Step: ir.Step{Name: "kernel"}, Status: ir.NodeRunning, StartedAt: start, SubRuns: []ir.SubDAGRun{{DAGRunID: "sub", DAGName: "kernel"}}},
		{Step: ir.Step{Name: "test"}, Status: ir.NodeNotStarted},
	}}
	subRun := func(string) (*ir.DAGRunStatus, error) { return child, nil }
	b := newRunBrowser(painter{profile: colorprofile.Ascii})
	b.load(status, subRun, time.Now())
	b.key("g", 20)
	b.key("down", 20)
	b.key("down", 20)
	require.Equal(t, treeID("series", "kernel", "build"), b.cursor)

	child.Status, child.Nodes[0].Status, child.Nodes[0].FinishedAt = ir.Succeeded, ir.NodeSucceeded, start
	status.Nodes[0].Status, status.Nodes[0].FinishedAt = ir.NodeSucceeded, start
	status.Nodes[1].Status, status.Nodes[1].StartedAt = ir.NodeRunning, start
	b.load(status, subRun, time.Now())
	assert.Equal(t, treeID("series", "kernel", "build"), b.cursor)
	assert.Contains(t, browseScreen(b, 100, 10), ">      ✓ build")
}

func TestRunTreeTakesARunsOwnStatus(t *testing.T) {
	t.Parallel()

	// A run aborted before a step started is not one that was skipped.
	root := newRunTree(&ir.DAGRunStatus{Name: "series", DAGRunID: "run-1", Status: ir.Aborted, Nodes: []*ir.Node{
		{Step: ir.Step{Name: "build"}, Status: ir.NodeAborted},
	}}, nil)
	assert.Equal(t, ir.NodeAborted, root.status)
	assert.Equal(t, "⊘", treeIcon(root.children[0]))
	assert.False(t, failed(root.children[0]))

	// Of several sub-DAG runs, one that failed before a step shows as
	// failed, one that is queued as not started, as does one not read.
	status := &ir.DAGRunStatus{Name: "series", DAGRunID: "run-1", Status: ir.Running, Nodes: []*ir.Node{
		{Step: ir.Step{Name: "machines"}, Status: ir.NodeRunning, SubRuns: []ir.SubDAGRun{
			{DAGRunID: "a", ParallelItem: "a"}, {DAGRunID: "b", ParallelItem: "b"}, {DAGRunID: "c", ParallelItem: "c"},
		}},
	}}
	root = newRunTree(status, func(runID string) (*ir.DAGRunStatus, error) {
		switch runID {
		case "a":
			return &ir.DAGRunStatus{Name: "machine", DAGRunID: "a", Status: ir.Failed}, nil
		case "b":
			return &ir.DAGRunStatus{Name: "machine", DAGRunID: "b", Status: ir.Queued}, nil
		default:
			return nil, errors.New("not written yet")
		}
	})
	runs := root.children[0].children
	require.Len(t, runs, 3)
	assert.Equal(t, ir.NodeFailed, runs[0].status)
	assert.Equal(t, ir.NodeNotStarted, runs[1].status)
	assert.Equal(t, ir.NodeNotStarted, runs[2].status)
	assert.True(t, root.children[0].attention())
}

// A finished sub-DAG run and a finished item are read once however often
// the run is.
func TestBrowserReadsWhatFinishedOnce(t *testing.T) {
	t.Parallel()

	status, subRun := browseRun(t, t.TempDir())
	reads := map[string]int{}
	counted := func(runID string) (*ir.DAGRunStatus, error) {
		reads[runID]++
		return subRun(runID)
	}
	b := newRunBrowser(painter{profile: colorprofile.Ascii})
	for range 3 {
		b.load(status, counted, time.Now())
	}
	assert.Equal(t, map[string]int{"sub-0": 1, "sub-1": 1}, reads)
	assert.Len(t, b.cache.items, 2)
}

func TestBrowserFitsEveryLine(t *testing.T) {
	t.Parallel()

	status, subRun := browseRun(t, t.TempDir())
	b := newRunBrowser(painter{profile: colorprofile.Ascii})
	b.load(status, subRun, time.Now())
	for _, keys := range [][]string{nil, {"?"}, {"?", "enter"}} {
		for _, key := range keys {
			b.key(key, 20)
		}
		for _, cols := range []int{30, 44, 80, 200} {
			for _, line := range b.view(cols, 20) {
				assert.LessOrEqual(t, runewidth.StringWidth(line), cols-1, "%d columns after %v: %q", cols, keys, line)
			}
		}
	}
}

func TestBrowseLogReadsAChangedFileAgain(t *testing.T) {
	t.Parallel()

	out := filepath.Join(t.TempDir(), "step.out")
	require.NoError(t, os.WriteFile(out, []byte("aaaa\n"), 0o600))
	var log browseLog
	assert.Equal(t, []string{"aaaa"}, log.read(out, ""))

	// The same size, written later.
	require.NoError(t, os.WriteFile(out, []byte("bbbb\n"), 0o600))
	require.NoError(t, os.Chtimes(out, time.Now(), time.Now().Add(time.Second)))
	assert.Equal(t, []string{"bbbb"}, log.read(out, ""))
}

// A body step of a foreach item shows what the workflow has it run.
func TestRunTreeGivesBodyStepsTheirCommands(t *testing.T) {
	t.Parallel()

	status, subRun := browseRun(t, t.TempDir())
	root := newRunTree(status, subRun)
	sparse := root.children[1].children[1].children[0]
	assert.Equal(t, []string{"sparse ${foreach.object}", "sort"}, sparse.commands)
	assert.Equal(t, []string{"make -j8"}, root.children[0].commands)
}

// A step that ran shows its command with the values it was given, which
// the run keeps beside the line the workflow writes.
func TestStepCommandsHaveTheirValues(t *testing.T) {
	t.Parallel()

	assert.Equal(t, []string{"bin/work 'kernel/sources base' 0.3"}, stepCommands(ir.Step{Commands: []ir.CommandEntry{{
		Command: "bin/work", Args: []string{"kernel/sources base", "0.3"}, CmdWithArgs: `bin/work "kernel/sources ${tree}" 0.3`,
	}}}))
	// A line the run could not split is shown as written.
	assert.Equal(t, []string{"echo ${x} | wc"}, stepCommands(ir.Step{Commands: []ir.CommandEntry{{CmdWithArgs: "echo ${x} | wc"}}}))
	assert.Equal(t, []string{"make", "set -e", "make install"}, stepCommands(ir.Step{Command: "make", Script: "set -e\nmake install\n"}))

	// An item's record has what its body step ran for that item.
	dir := t.TempDir()
	status, subRun := browseRun(t, dir)
	itemDir := filepath.Join(logpath.ForeachStepDir(dir, "checks", nil), "1")
	data, err := json.Marshal(ir.ForeachItemStatus{Index: 1, Key: "1", Status: ir.NodeSucceeded, Steps: []ir.ForeachBodyStepStatus{{
		Name: "sparse", Status: ir.NodeSucceeded,
		Commands: []ir.CommandEntry{{Command: "sparse", Args: []string{"blk-mq.o"}, CmdWithArgs: "sparse ${foreach.object}"}},
	}}})
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(filepath.Join(itemDir, logpath.ForeachItemStatusFile), data, 0o600))
	root := newRunTree(status, subRun)
	assert.Equal(t, []string{"sparse blk-mq.o"}, root.children[1].children[1].children[0].commands)
}

// browseHistory is a browser of the last of three runs of a DAG, with what
// lists them and opens one.
func browseHistory(t *testing.T) *runBrowser {
	t.Helper()
	run := func(id, start string, status ir.Status) *ir.DAGRunStatus {
		return &ir.DAGRunStatus{Name: "series", DAGRunID: id, Status: status, StartedAt: start, FinishedAt: start, Params: "ref=" + id,
			Nodes: []*ir.Node{{Step: ir.Step{Name: "build-" + id}, Status: ir.NodeSucceeded, StartedAt: start, FinishedAt: start}}}
	}
	runs := map[string]*ir.DAGRunStatus{
		"r1": run("r1", "2026-11-24T10:00:00+01:00", ir.Succeeded),
		"r2": run("r2", "2026-11-25T10:00:00+01:00", ir.Failed),
		"r3": run("r3", "2026-11-26T10:00:00+01:00", ir.Succeeded),
	}
	open := func(_, id string) (BrowseRun, error) {
		status, ok := runs[id]
		if !ok {
			return BrowseRun{}, errors.New("no such run")
		}
		return BrowseRun{Load: func() (*ir.DAGRunStatus, error) { return status, nil }}, nil
	}
	b := newRunBrowser(painter{profile: colorprofile.Ascii})
	// The list comes in no order.
	b.runs = func() ([]*ir.DAGRunStatus, error) {
		return []*ir.DAGRunStatus{runs["r2"], runs["r3"], runs["r1"]}, nil
	}
	b.open = open
	var err error
	b.run, err = open("demo", "r3")
	require.NoError(t, err)
	require.NoError(t, b.reload(time.Now()))
	b.listRuns()
	return b
}

func TestBrowserMovesBetweenRuns(t *testing.T) {
	t.Parallel()

	b := browseHistory(t)
	screen := browseScreen(b, 120, 10)
	assert.Contains(t, screen, "run 3 of 3, ")
	assert.Contains(t, screen, "build-r3")

	b.key("[", 10)
	screen = browseScreen(b, 120, 10)
	assert.Contains(t, screen, "run 2 of 3, ")
	assert.Contains(t, screen, "build-r2")
	assert.NotContains(t, screen, "build-r3")

	b.key("[", 10)
	b.key("[", 10)
	screen = browseScreen(b, 120, 10)
	assert.Contains(t, screen, "build-r1")
	assert.Contains(t, screen, "this is the first run listed")

	b.key("]", 10)
	b.key("]", 10)
	b.key("]", 10)
	screen = browseScreen(b, 120, 10)
	assert.Contains(t, screen, "build-r3")
	assert.Contains(t, screen, "this is the latest run")
	// The next key takes the notice away.
	b.key("up", 10)
	assert.NotContains(t, browseScreen(b, 120, 10), "this is the latest run")
}

func TestBrowserListsRunsToOpen(t *testing.T) {
	t.Parallel()

	b := browseHistory(t)
	b.key("R", 10)
	lines := b.view(120, 10)
	// The latest first, the one on screen marked and under the cursor.
	assert.Contains(t, lines[1], ">*    3 ")
	assert.Contains(t, lines[1], "succeeded")
	assert.Contains(t, lines[1], "ref=r3")
	assert.Contains(t, lines[2], "     2 ")
	assert.Contains(t, lines[2], "failed")
	assert.Contains(t, lines[3], "     1 ")
	for _, line := range lines {
		assert.LessOrEqual(t, runewidth.StringWidth(line), 119, line)
	}

	b.key("down", 10)
	b.key("down", 10)
	b.key("down", 10)
	b.key("enter", 10)
	screen := browseScreen(b, 120, 10)
	assert.Contains(t, screen, "run 1 of 3, ")
	assert.Contains(t, screen, "build-r1")

	// esc leaves the list and the run as they were.
	b.key("R", 10)
	b.key("up", 10)
	b.key("esc", 10)
	assert.Contains(t, browseScreen(b, 120, 10), "build-r1")
}

// A browser given one run says so and stays on it.
func TestBrowserOfOneRunHasNoOtherRuns(t *testing.T) {
	t.Parallel()

	status, subRun := browseRun(t, t.TempDir())
	b := newRunBrowser(painter{profile: colorprofile.Ascii})
	b.load(status, subRun, time.Now())
	b.key("[", 20)
	assert.Contains(t, browseScreen(b, 120, 20), "this is the one run to browse")
	b.key("R", 20)
	assert.Contains(t, browseScreen(b, 120, 20), "no runs to choose from")
}

// A browser given no run opens on the runs of every DAG, each named by its
// DAG, and goes back to them with esc.
func TestBrowserOpensOnTheRunsOfEveryDAG(t *testing.T) {
	t.Parallel()

	run := func(name, id, start string) *ir.DAGRunStatus {
		return &ir.DAGRunStatus{Name: name, DAGRunID: id, Status: ir.Succeeded, StartedAt: start, FinishedAt: start,
			Nodes: []*ir.Node{{Step: ir.Step{Name: "step-of-" + name}, Status: ir.NodeSucceeded, StartedAt: start, FinishedAt: start}}}
	}
	// Two DAGs may give their runs the same id.
	runs := []*ir.DAGRunStatus{
		run("kernel", "r1", "2026-11-24T10:00:00+01:00"),
		run("blktests", "r1", "2026-11-25T10:00:00+01:00"),
	}
	b := newRunBrowser(painter{profile: colorprofile.Ascii})
	b.runs = func() ([]*ir.DAGRunStatus, error) { return runs, nil }
	b.open = func(name, id string) (BrowseRun, error) {
		for _, r := range runs {
			if r.Name == name && r.DAGRunID == id {
				return BrowseRun{Load: func() (*ir.DAGRunStatus, error) { return r, nil }}, nil
			}
		}
		return BrowseRun{}, errors.New("no such run")
	}
	b.listRuns()
	b.picking = true

	lines := b.view(120, 10)
	assert.Contains(t, lines[0], "2 runs")
	assert.Contains(t, lines[1], "blktests")
	assert.Contains(t, lines[2], "kernel  ")
	// With no run behind the list, esc stays on it.
	b.key("esc", 10)
	assert.True(t, b.picking)

	b.key("down", 10)
	b.key("enter", 10)
	screen := browseScreen(b, 120, 10)
	assert.Contains(t, screen, "step-of-kernel")
	assert.Contains(t, screen, "run 1 of 2, ")

	b.key("esc", 10)
	lines = b.view(120, 10)
	assert.Contains(t, lines[2], ">*    1  kernel")
	b.key("up", 10)
	b.key("enter", 10)
	assert.Contains(t, browseScreen(b, 120, 10), "step-of-blktests")
}

// w shows a line longer than the pane whole, on the rows it takes.
func TestBrowserWrapsLongLines(t *testing.T) {
	t.Parallel()

	out := filepath.Join(t.TempDir(), "long.out")
	long := "$ systemd-run " + strings.Repeat("--option=value ", 20) + "END-OF-COMMAND"
	require.NoError(t, os.WriteFile(out, []byte("first\n"+long+"\nlast\n"), 0o600))
	start := "2026-11-24T10:00:00+01:00"
	status := &ir.DAGRunStatus{Name: "demo", DAGRunID: "r1", Status: ir.Succeeded, StartedAt: start, FinishedAt: start,
		Nodes: []*ir.Node{{Step: ir.Step{Name: "start"}, Status: ir.NodeSucceeded, StartedAt: start, FinishedAt: start, Stdout: out}}}
	b := newRunBrowser(painter{profile: colorprofile.Ascii})
	b.load(status, nil, time.Now())
	b.key("down", 30)

	assert.NotContains(t, browseScreen(b, 100, 30), "-COMMAND")
	b.key("w", 30)
	lines := b.view(100, 30)
	screen := strings.Join(lines, "\n")
	// Its last piece, and the pieces put together again.
	assert.Contains(t, screen, "-COMMAND")
	assert.Contains(t, strings.Join(b.log.wrapped(40), ""), long)
	assert.Contains(t, screen, "last")
	for _, line := range lines {
		assert.LessOrEqual(t, runewidth.StringWidth(line), 99, line)
	}
	b.key("w", 30)
	assert.NotContains(t, browseScreen(b, 100, 30), "-COMMAND")
}

// esc leaves the log alone for the tree.
func TestBrowserEscLeavesTheLogAlone(t *testing.T) {
	t.Parallel()

	b := browseHistory(t)
	b.key("z", 10)
	require.True(t, b.zoom)
	b.key("esc", 10)
	assert.False(t, b.zoom)
	assert.False(t, b.picking)
	b.key("esc", 10)
	assert.True(t, b.picking)
}
