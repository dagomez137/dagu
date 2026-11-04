// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

package agent

import (
	"bytes"
	"fmt"
	"io"
	"strings"
	"sync"
	"testing"
	"time"

	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/colorprofile"
	"github.com/dagucloud/dagu/v2/internal/ir"
	"github.com/dagucloud/dagu/v2/internal/runtime"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// syncBuffer is a bytes.Buffer safe to read while the display writes to it.
type syncBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *syncBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *syncBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

func newTestRegion(t *testing.T, names ...string) (*RegionProgressDisplay, *syncBuffer) {
	t.Helper()
	dag := &ir.DAG{Name: "test"}
	for _, name := range names {
		dag.Steps = append(dag.Steps, ir.Step{Name: name})
	}
	p := NewRegionProgressDisplay(dag)
	out := &syncBuffer{}
	p.out = out
	p.tty = false
	p.keys = false
	p.profile = colorprofile.Ascii
	p.size = func() (int, int) { return 50, 20 }
	p.startTime = time.Now()
	return p, out
}

func frame(p *RegionProgressDisplay, cols, rows int) []string {
	now := time.Now()
	return p.region(p.state(now), now, cols, rows)
}

func write(t *testing.T, p *RegionProgressDisplay, step, text string) {
	t.Helper()
	_, err := p.StepOutput(step).Write([]byte(text))
	require.NoError(t, err)
}

func TestRegionProgressDisplay_Region(t *testing.T) {
	t.Parallel()

	p, _ := newTestRegion(t, "configure", "build", "boot")
	p.UpdateNode(&ir.Node{Step: ir.Step{Name: "configure"}, Status: ir.NodeSucceeded})
	p.UpdateNode(&ir.Node{Step: ir.Step{Name: "build"}, Status: ir.NodeRunning, Stdout: "/logs/build.out"})
	write(t, p, "build", "  CC init/main.o\n  CC\tkernel/fork.o\n  LD vmli")

	p.SetDAGRunInfo("034jOFuV", "src=/linux")
	lines := frame(p, 50, 20)
	require.Len(t, lines, regionFixedRows+regionWindowLines+1)
	assert.True(t, strings.HasPrefix(lines[0], "test  034jOFuV  src=/linux "), lines[0])
	assert.Equal(t, strings.Repeat("━", 30)+strings.Repeat("─", 15)+" 1/3", lines[1])
	assert.Contains(t, lines[2], "[RUNNING] build ")
	assert.True(t, strings.HasPrefix(lines[3], "╭─ output ─"), lines[3])
	assert.Equal(t, "│   CC init/main.o", strings.TrimRight(lines[4], " │"))
	assert.Equal(t, "│   CC    kernel/fork.o", strings.TrimRight(lines[5], " │"))
	assert.Equal(t, "│   LD vmli", strings.TrimRight(lines[6], " │"))
	assert.Equal(t, "╰"+strings.Repeat("─", 47)+"╯", lines[len(lines)-2])
	assert.Equal(t, " log /logs/build.out", lines[len(lines)-1])
	for _, line := range lines[:len(lines)-1] {
		assert.Equal(t, 49, lipgloss.Width(line), line)
	}
}

func TestRegionProgressDisplay_LogPathIsWhole(t *testing.T) {
	t.Parallel()

	p, _ := newTestRegion(t)
	path := "/home/user/.local/state/dagu/logs/kernel/dag-run_20261020/build.20261020.234346.704.034jPaFO.log"
	lines := p.logLines(path, 40)
	require.Len(t, lines, 3)
	assert.Equal(t, " log "+path[:35], lines[0])
	assert.Equal(t, "     "+path[35:70], lines[1])
	assert.Equal(t, path, strings.TrimPrefix(lines[0], " log ")+strings.TrimSpace(lines[1])+strings.TrimSpace(lines[2]))
	for _, line := range lines {
		assert.LessOrEqual(t, lipgloss.Width(line), 40)
	}
}

func TestRegionProgressDisplay_MaximizeKey(t *testing.T) {
	t.Parallel()

	p, _ := newTestRegion(t, "build")
	p.keys = true
	p.UpdateNode(&ir.Node{Step: ir.Step{Name: "build"}, Status: ir.NodeRunning, Stdout: "/logs/build.out"})

	lines := frame(p, 50, 40)
	assert.Len(t, lines, regionFixedRows+regionWindowLines+1)
	assert.Contains(t, lines[3], " w maximize ─╮")

	p.key('w')
	lines = frame(p, 50, 40)
	assert.Len(t, lines, 40-regionMarginRows)
	assert.Contains(t, lines[3], " w restore ─╮")

	p.key('x')
	assert.Len(t, frame(p, 50, 40), 40-regionMarginRows)
	p.key('w')
	assert.Len(t, frame(p, 50, 40), regionFixedRows+regionWindowLines+1)
}

func TestRegionProgressDisplay_StopRestoresTerminalOnce(t *testing.T) {
	t.Parallel()

	p, _ := newTestRegion(t, "build")
	p.Start()
	restored := 0
	p.restoreKeys = func() { restored++ }
	p.Stop()
	p.Stop()
	assert.Equal(t, 1, restored)
}

func TestRegionProgressDisplay_LinesFitInColors(t *testing.T) {
	t.Parallel()

	p, _ := newTestRegion(t, "a", "b")
	p.profile = colorprofile.TrueColor
	p.UpdateNode(&ir.Node{Step: ir.Step{Name: "a"}, Status: ir.NodeRunning, Stdout: strings.Repeat("/x", 40)})
	write(t, p, "a", strings.Repeat("日本語", 20)+"\n")

	lines := frame(p, 40, 20)
	assert.Contains(t, lines[2], "\x1b[")
	for _, line := range lines {
		assert.LessOrEqual(t, lipgloss.Width(line), 39, line)
	}
}

func TestRegionProgressDisplay_OutputIsCleanedAndKept(t *testing.T) {
	t.Parallel()

	p, _ := newTestRegion(t, "build")
	stdout, stderr := p.StepOutput("build"), p.StepOutput("build")
	_, _ = stdout.Write([]byte("\x1b[32mgr"))
	_, _ = stderr.Write([]byte("+ make\n"))
	_, _ = stdout.Write([]byte("een\x1b[0m\x0e\b\n10%\r50%\r100%\nbad \xff byte\n"))
	assert.Equal(t, []string{"+ make", "green", "100%", "bad � byte"}, p.nodes["build"].lines)

	for i := range regionKeptLines {
		_, _ = stderr.Write(fmt.Appendf(nil, "line %d\n", i))
	}
	n := p.nodes["build"]
	assert.Len(t, n.lines, regionKeptLines)
	assert.Equal(t, "line 0", n.lines[0])
}

func TestRegionProgressDisplay_LongLinesAreCut(t *testing.T) {
	t.Parallel()

	p, _ := newTestRegion(t, "build")
	write(t, p, "build", strings.Repeat("x", 3*regionLineBytes)+"\n")
	write(t, p, "build", strings.Repeat("y", 3*regionLineBytes))
	n := p.nodes["build"]
	require.Len(t, n.lines, 2)
	assert.Len(t, n.lines[0], regionLineBytes)
	assert.LessOrEqual(t, len(n.partial), regionLineBytes)
}

func TestRegionProgressDisplay_NamesAreCleaned(t *testing.T) {
	t.Parallel()

	p, _ := newTestRegion(t, "sections")
	p.SetDAGRunInfo("run\x1b[2J", "a=1\nb=2")
	p.UpdateNode(&ir.Node{Step: ir.Step{Name: "sections"}, Status: ir.NodeRunning, SubRuns: []ir.SubDAGRun{
		{DAGRunID: "child-1", ParallelItem: "x\x1b]0;title\x07y"},
	}})
	p.SubRunProgress("child-1").UpdateNode(&ir.Node{Step: ir.Step{Name: "st\nart"}, Status: ir.NodeRunning})

	lines := frame(p, 80, 20)
	assert.Contains(t, lines[0], "run  a=1b=2")
	assert.Contains(t, lines[2], "sections › xy › start")
	for _, line := range lines {
		assert.NotContains(t, line, "\x1b")
		assert.NotContains(t, line, "\n")
	}
}

func TestRegionProgressDisplay_DropsFinishedSubRunOutput(t *testing.T) {
	t.Parallel()

	p, _ := newTestRegion(t, "sections")
	p.UpdateNode(&ir.Node{Step: ir.Step{Name: "sections"}, Status: ir.NodeRunning})
	first, second := p.SubRunProgress("child-1"), p.SubRunProgress("child-2")
	first.UpdateNode(&ir.Node{Step: ir.Step{Name: "start"}, Status: ir.NodeRunning})
	_, _ = first.(runtimeOutputTap).StepOutput("start").Write([]byte("passed\n"))
	first.UpdateNode(&ir.Node{Step: ir.Step{Name: "start"}, Status: ir.NodeSucceeded})
	second.UpdateNode(&ir.Node{Step: ir.Step{Name: "fail"}, Status: ir.NodeRunning})
	_, _ = second.(runtimeOutputTap).StepOutput("fail").Write([]byte("error\n"))
	second.UpdateNode(&ir.Node{Step: ir.Step{Name: "fail"}, Status: ir.NodeFailed})
	first.UpdateNode(&ir.Node{Step: ir.Step{Name: "next"}, Status: ir.NodeRunning})

	assert.Nil(t, p.nodes[subRunKey("child-1", "start")].lines)
	assert.Equal(t, []string{"error"}, p.nodes[subRunKey("child-2", "fail")].lines)
}

// runtimeOutputTap is the part of runtime.OutputTap the tests call.
type runtimeOutputTap interface {
	StepOutput(stepName string) io.Writer
}

func TestRegionProgressDisplay_FocusStaysOnLastStep(t *testing.T) {
	t.Parallel()

	p, _ := newTestRegion(t, "configure", "build")
	p.UpdateNode(&ir.Node{Step: ir.Step{Name: "configure"}, Status: ir.NodeRunning})
	p.UpdateNode(&ir.Node{Step: ir.Step{Name: "configure"}, Status: ir.NodeFailed})

	assert.Contains(t, frame(p, 50, 20)[2], "[FAILED] configure ")
}

func TestRegionProgressDisplay_RepeatRestartsClock(t *testing.T) {
	t.Parallel()

	p, _ := newTestRegion(t, "poll")
	p.UpdateNode(&ir.Node{Step: ir.Step{Name: "poll"}, Status: ir.NodeRunning})
	p.UpdateNode(&ir.Node{Step: ir.Step{Name: "poll"}, Status: ir.NodeSucceeded})
	first := p.nodes["poll"].started
	time.Sleep(time.Millisecond)
	p.UpdateNode(&ir.Node{Step: ir.Step{Name: "poll"}, Status: ir.NodeRunning})

	n := p.nodes["poll"]
	assert.True(t, n.started.After(first))
	assert.True(t, n.finished.IsZero())
}

func TestRegionProgressDisplay_HandlersStayOutOfCounts(t *testing.T) {
	t.Parallel()

	p, _ := newTestRegion(t, "build")
	p.UpdateNode(&ir.Node{Step: ir.Step{Name: "build"}, Status: ir.NodeSucceeded})
	p.UpdateNode(&ir.Node{Step: ir.Step{Name: "onExit"}, Status: ir.NodeRunning})

	lines := frame(p, 50, 20)
	assert.True(t, strings.HasSuffix(lines[1], " 1/1"), lines[1])
	assert.Contains(t, lines[2], "[RUNNING] onExit")
	assert.NotContains(t, lines[2], "/1")
}

func TestRegionProgressDisplay_RegionFitsTerminal(t *testing.T) {
	t.Parallel()

	p, _ := newTestRegion(t, "build")
	assert.Len(t, frame(p, 50, 8), 8-regionMarginRows)
	assert.Len(t, frame(p, 50, 3), 3-regionMarginRows)
}

func TestRegionProgressDisplay_HomeCountsWrappedRows(t *testing.T) {
	t.Parallel()

	p, _ := newTestRegion(t, "build")
	assert.Empty(t, p.home(40, 20))
	p.drawn = []int{39, 10}
	assert.Equal(t, "\x1b[0m\r\x1b[2A", p.home(40, 20))
	// The same lines after the terminal shrank to 20 columns.
	assert.Equal(t, "\x1b[0m\r\x1b[3A", p.home(20, 20))
	// Never above the top of the screen.
	assert.Equal(t, "\x1b[0m\r\x1b[1A", p.home(20, 2))
}

func TestRegionProgressDisplay_StartStop(t *testing.T) {
	t.Parallel()

	p, out := newTestRegion(t, "build")
	p.Start()
	p.UpdateNode(&ir.Node{Step: ir.Step{Name: "build"}, Status: ir.NodeRunning})
	write(t, p, "build", "compiling\n")
	require.Eventually(t, func() bool { return strings.Contains(out.String(), "compiling") },
		time.Second, time.Millisecond)
	write(t, p, "build", "linking\n")
	require.Eventually(t, func() bool { return strings.Contains(out.String(), "linking") },
		time.Second, time.Millisecond)
	p.UpdateNode(&ir.Node{Step: ir.Step{Name: "build"}, Status: ir.NodeSucceeded})
	p.UpdateStatus(&ir.DAGRunStatus{Status: ir.Succeeded})
	p.Stop()
	p.Stop()

	got := out.String()
	assert.Contains(t, got, "\x1b[0m\r\x1b[15A")
	final := got[strings.LastIndex(got, "\x1b[15A"):]
	assert.Contains(t, final, "Succeeded: 1 ran in")
	assert.NotContains(t, final, "╭")
	assert.True(t, p.Reported())
}

func TestRegionProgressDisplay_FailureKeepsPane(t *testing.T) {
	t.Parallel()

	p, out := newTestRegion(t, "build")
	p.UpdateNode(&ir.Node{Step: ir.Step{Name: "build"}, Status: ir.NodeRunning})
	write(t, p, "build", "error: no space left\n")
	p.UpdateNode(&ir.Node{Step: ir.Step{Name: "build"}, Status: ir.NodeFailed})
	p.UpdateStatus(&ir.DAGRunStatus{Status: ir.Failed})
	p.printFinal()

	assert.Contains(t, out.String(), "Failed: 0 ran, 1 failed in")
	assert.Contains(t, out.String(), "╭─ build ─")
	assert.Contains(t, out.String(), "│ error: no space left")
}

func TestRegionProgressDisplay_SubRuns(t *testing.T) {
	t.Parallel()

	p, _ := newTestRegion(t, "boot", "sections")
	p.UpdateNode(&ir.Node{Step: ir.Step{Name: "boot"}, Status: ir.NodeSucceeded})
	p.UpdateNode(&ir.Node{Step: ir.Step{Name: "sections"}, Status: ir.NodeRunning, SubRuns: []ir.SubDAGRun{
		{DAGRunID: "child-1", ParallelItem: `"xfs_bs4k_ss4k"`, DAGName: "section"},
	}})
	child := p.SubRunProgress("child-1")
	child.UpdateNode(&ir.Node{Step: ir.Step{Name: "start"}, Status: ir.NodeRunning})
	_, err := child.(interface{ StepOutput(string) io.Writer }).StepOutput("start").Write([]byte("generic/001 3s\n"))
	require.NoError(t, err)

	lines := frame(p, 60, 20)
	assert.True(t, strings.HasSuffix(lines[1], " 1/2"), lines[1])
	assert.Contains(t, lines[2], "[RUNNING] sections › xfs_bs4k_ss4k › start")
	assert.NotContains(t, lines[2], "2/2")
	assert.Equal(t, "│ generic/001 3s", strings.TrimRight(lines[4], " │"))

	// A sub-DAG run of the sub-DAG run nests one level further.
	child.UpdateNode(&ir.Node{Step: ir.Step{Name: "start"}, Status: ir.NodeRunning, SubRuns: []ir.SubDAGRun{
		{DAGRunID: "grandchild-1", DAGName: "check"},
	}})
	grandchild := child.(subRunReporter).SubRunProgress("grandchild-1")
	grandchild.UpdateNode(&ir.Node{Step: ir.Step{Name: "collect"}, Status: ir.NodeRunning})
	assert.Contains(t, frame(p, 80, 20)[2], "sections › xfs_bs4k_ss4k › start › collect")

	// When the sub-DAG's step ends, the focus stays on it.
	grandchild.UpdateNode(&ir.Node{Step: ir.Step{Name: "collect"}, Status: ir.NodeSucceeded})
	assert.Contains(t, frame(p, 80, 20)[2], "› start")
}

func TestRegionProgressDisplay_ForeachItems(t *testing.T) {
	t.Parallel()

	p, _ := newTestRegion(t, "each_object", "each_tidy")
	p.UpdateNode(&ir.Node{Step: ir.Step{Name: "each_object"}, Status: ir.NodeRunning})
	var tap runtime.BodyRunTap = p
	item := tap.BodyRun("each_object", "run-foreach-0", "block/bio.o")
	item.UpdateNode(&ir.Node{
		Step: ir.Step{Name: "coccicheck"}, Status: ir.NodeRunning, Stdout: "/logs/0/coccicheck.out",
	})
	_, err := item.StepOutput("coccicheck").Write([]byte("block/bio.c:12: warning\n"))
	require.NoError(t, err)

	lines := frame(p, 80, 20)
	assert.Contains(t, lines[2], "[RUNNING] each_object › block/bio.o › coccicheck")
	assert.Equal(t, "│ block/bio.c:12: warning", strings.TrimRight(lines[4], " │"))
	assert.Contains(t, strings.Join(lines, "\n"), "/logs/0/coccicheck.out")

	// Another foreach step's body runs are named by index too, and stay its own.
	item.UpdateNode(&ir.Node{Step: ir.Step{Name: "coccicheck"}, Status: ir.NodeSucceeded})
	p.UpdateNode(&ir.Node{Step: ir.Step{Name: "each_object"}, Status: ir.NodeSucceeded})
	p.UpdateNode(&ir.Node{Step: ir.Step{Name: "each_tidy"}, Status: ir.NodeRunning})
	tidy := tap.BodyRun("each_tidy", "run-foreach-0", "block/bio.o")
	tidy.UpdateNode(&ir.Node{Step: ir.Step{Name: "clang_tidy"}, Status: ir.NodeRunning})
	assert.Contains(t, frame(p, 80, 20)[2], "each_tidy › block/bio.o › clang_tidy")

	// A foreach step of a sub-DAG run nests under that run's step.
	p.UpdateNode(&ir.Node{Step: ir.Step{Name: "each_tidy"}, Status: ir.NodeRunning, SubRuns: []ir.SubDAGRun{
		{DAGRunID: "child-1", DAGName: "kernel_check"},
	}})
	child := p.SubRunProgress("child-1")
	child.UpdateNode(&ir.Node{Step: ir.Step{Name: "each_doc"}, Status: ir.NodeRunning})
	doc := child.(runtime.BodyRunTap).BodyRun("each_doc", "child-1-foreach-3", "block/blk.h")
	doc.UpdateNode(&ir.Node{Step: ir.Step{Name: "kernel_doc"}, Status: ir.NodeRunning})
	assert.Contains(t, frame(p, 100, 20)[2], "each_tidy › each_doc › block/blk.h › kernel_doc")
}

func TestRegionProgressDisplay_ResizeClearsScreen(t *testing.T) {
	t.Parallel()

	p, out := newTestRegion(t, "build")
	p.redraw()
	assert.NotContains(t, out.String(), "\x1b[2J")
	p.redraw()
	assert.NotContains(t, out.String(), "\x1b[2J")

	p.size = func() (int, int) { return 30, 20 }
	before := len(out.String())
	p.redraw()
	resized := out.String()[before:]
	assert.True(t, strings.HasPrefix(resized, "\x1b[0m\x1b[H\x1b[2J"), resized)
	assert.NotRegexp(t, `\x1b\[\d+A`, resized)
}

func TestRegionProgressDisplay_BarSharesCells(t *testing.T) {
	t.Parallel()

	p, _ := newTestRegion(t)
	statuses := []ir.NodeStatus{
		ir.NodeSucceeded, ir.NodeNotStarted,
		ir.NodeSucceeded, ir.NodeSkipped,
		ir.NodeSucceeded, ir.NodeFailed,
	}
	// Three cells for six steps: each pair shares a cell, which shows the
	// status that matters most.
	assert.Equal(t, "─━━ 5/6", p.barLine(statuses, 7))
	assert.Equal(t, "━━──━━━━━━━━ 5/6", p.barLine(statuses, 16))
}

func TestRedirectsToTerminal(t *testing.T) {
	t.Parallel()

	assert.False(t, redirectsToTerminal(nil))
	assert.False(t, redirectsToTerminal(&ir.DAG{Steps: []ir.Step{{Stdout: "out.log"}}}))
	assert.True(t, redirectsToTerminal(&ir.DAG{Steps: []ir.Step{{Stderr: "/dev/stderr"}}}))
}

func TestFit(t *testing.T) {
	t.Parallel()

	assert.Equal(t, "abc", fit("abc", 3))
	assert.Equal(t, "ab…", fit("abcd", 3))
	assert.Equal(t, "日…", fit("日本語", 4))
}

// A maximized pane fills the terminal's rows on every frame, so it follows
// a resize.
func TestRegionProgressDisplay_MaximizedFollowsSize(t *testing.T) {
	t.Parallel()

	p, _ := newTestRegion(t, "build")
	p.keys = true
	p.UpdateNode(&ir.Node{Step: ir.Step{Name: "build"}, Status: ir.NodeRunning, Stdout: "/logs/build.out"})
	p.key('w')
	for _, rows := range []int{40, 60, 20} {
		assert.Len(t, frame(p, 50, rows), rows-regionMarginRows)
	}
}
