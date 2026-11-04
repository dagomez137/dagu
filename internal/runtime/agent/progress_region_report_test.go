// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

package agent

import (
	"bytes"
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/colorprofile"
	"github.com/dagucloud/dagu/v2/internal/cmn/stringutil"
	"github.com/dagucloud/dagu/v2/internal/ir"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

var reportT0 = time.Date(2026, 11, 3, 10, 0, 0, 0, time.Local)

// ran reports a step that ran from offset start for d.
func ran(p ProgressReporter, name string, status ir.NodeStatus, start, d time.Duration) {
	p.UpdateNode(&ir.Node{
		Step:       ir.Step{Name: name},
		Status:     status,
		StartedAt:  stringutil.FormatTime(reportT0.Add(start)),
		FinishedAt: stringutil.FormatTime(reportT0.Add(start + d)),
		Stdout:     "/logs/" + name + ".out",
	})
}

// finalReport prints the final report and returns its lines without the
// sequences that draw them.
func finalReport(t *testing.T, p *RegionProgressDisplay, out *syncBuffer) []string {
	t.Helper()
	p.printFinal()
	text := strings.TrimSuffix(out.String(), "\x1b[J")
	lines := strings.Split(text, "\x1b[K\n")
	return lines[:len(lines)-1]
}

func TestRegionReport_Success(t *testing.T) {
	t.Parallel()

	p, out := newTestRegion(t, "configure", "build")
	ran(p, "configure", ir.NodeSucceeded, 0, 5*time.Second)
	ran(p, "build", ir.NodeSucceeded, 5*time.Second, 142*time.Second)
	p.UpdateStatus(&ir.DAGRunStatus{Status: ir.Succeeded, Log: "/logs/run.log"})

	lines := finalReport(t, p, out)
	require.Len(t, lines, 6)
	assert.Equal(t, "  ✓ configure    5.0s", lines[2])
	assert.Equal(t, "  ✓ build      2m 22s", lines[3])
	assert.True(t, strings.HasPrefix(lines[4], "Succeeded: 2 ran in "), lines[4])
	assert.Equal(t, "Log: /logs/run.log", lines[5])
	assert.True(t, p.Reported())
}

// A failed kernel build: the report shows the failed step's output and log,
// and no succeeded step's log.
func TestRegionReport_Failure(t *testing.T) {
	t.Parallel()

	p, out := newTestRegion(t, "checkout", "merge_config", "build", "install")
	p.size = func() (int, int) { return 61, 40 }
	ran(p, "checkout", ir.NodeSucceeded, 0, time.Second)
	p.UpdateNode(&ir.Node{Step: ir.Step{Name: "merge_config"}, Status: ir.NodeSkipped})
	p.UpdateNode(&ir.Node{Step: ir.Step{Name: "build"}, Status: ir.NodeRunning, Stdout: "/logs/build.out"})
	write(t, p, "build", "  CC kernel/fork.o\nmake: *** [Makefile:248: __sub-make] Error 2\n")
	p.UpdateNode(&ir.Node{Step: ir.Step{Name: "build"}, Status: ir.NodeFailed, Stdout: "/logs/build.out"})
	p.UpdateNode(&ir.Node{Step: ir.Step{Name: "install"}, Status: ir.NodeAborted})
	ran(p, "onExit", ir.NodeSucceeded, 3*time.Second, 0)
	p.UpdateStatus(&ir.DAGRunStatus{Status: ir.Failed, Log: "/logs/run.log"})

	lines := finalReport(t, p, out)
	t.Log("\n" + strings.Join(lines, "\n"))
	assert.Equal(t, "  ✓ checkout         1.0s", lines[2])
	assert.Equal(t, "  ⊘ merge_config  skipped", lines[3])
	assert.Regexp(t, `^  ✗ build +(0s|\d+ms)$`, lines[4])
	assert.Equal(t, "  ⊘ install       aborted", lines[5])
	assert.Equal(t, "  ✓ onExit             0s", lines[6])
	assert.True(t, strings.HasPrefix(lines[7], "╭─ build ─"), lines[7])
	assert.Equal(t, "│ make: *** [Makefile:248: __sub-make] Error 2", strings.TrimRight(lines[9], " │"))
	rest := lines[7+regionWindowLines+2:]
	assert.Equal(t, []string{
		"Failed: 1 ran, 1 failed, 2 skipped in " + strings.TrimPrefix(rest[0], "Failed: 1 ran, 1 failed, 2 skipped in "),
		"Log: /logs/run.log",
		"  build: /logs/build.out",
	}, rest)
	for _, line := range lines {
		assert.LessOrEqual(t, lipgloss.Width(line), 60, line)
	}
}

// A run with many sub-DAG runs lists only those that did not succeed,
// and a step with few lists them all.
func TestRegionReport_SubRuns(t *testing.T) {
	t.Parallel()

	p, out := newTestRegion(t, "boot", "sections")
	p.size = func() (int, int) { return 80, 40 }
	ran(p, "boot", ir.NodeSucceeded, 0, time.Second)
	p.UpdateNode(&ir.Node{Step: ir.Step{Name: "boot"}, Status: ir.NodeSucceeded, SubRuns: []ir.SubDAGRun{
		{DAGRunID: "vm", DAGName: "machine"},
	}})
	ran(p.SubRunProgress("vm"), "start", ir.NodeSucceeded, 0, time.Second)

	var subs []ir.SubDAGRun
	for i := range 20 {
		subs = append(subs, ir.SubDAGRun{DAGRunID: fmt.Sprintf("run-%02d", i), ParallelItem: fmt.Sprintf(`"s%02d"`, i)})
	}
	p.UpdateNode(&ir.Node{Step: ir.Step{Name: "sections"}, Status: ir.NodeNotStarted, SubRuns: subs})
	for i := range 20 {
		status := ir.NodeSucceeded
		if i%3 == 0 {
			status = ir.NodeFailed
		}
		ran(p.SubRunProgress(fmt.Sprintf("run-%02d", i)), "check", status, time.Duration(i)*time.Second, time.Second)
	}
	ran(p, "sections", ir.NodeFailed, time.Second, 30*time.Second)
	p.UpdateStatus(&ir.DAGRunStatus{Status: ir.Failed})

	lines := finalReport(t, p, out)
	steps := lines[2:slicesIndexPrefix(lines, "╭")]
	assert.Equal(t, []string{
		"  ✓ boot        1.0s",
		"    ✓ machine",
		"      ✓ start   1.0s",
		"  ✗ sections   30.0s",
		"    ✗ s00",
		"      ✗ check   1.0s",
		"    ✗ s03",
		"      ✗ check   1.0s",
		"    ✗ s06",
		"      ✗ check   1.0s",
		"    ✗ s09",
		"      ✗ check   1.0s",
		"    ✗ s12",
		"      ✗ check   1.0s",
		"    ✓ 13 sub-DAG runs succeeded",
		"    ✗ 2 more sub-DAG runs did not succeed",
	}, steps)
	// The pane shows the sub-DAG step that failed first.
	assert.True(t, strings.HasPrefix(lines[len(steps)+2], "╭─ sections › s00 › check ─"), lines[len(steps)+2])
	assert.Contains(t, lines, "  … 3 more failed steps")
}

func slicesIndexPrefix(lines []string, prefix string) int {
	for i, line := range lines {
		if strings.HasPrefix(line, prefix) {
			return i
		}
	}
	return len(lines)
}

func TestRegionReport_Colors(t *testing.T) {
	t.Parallel()

	p, out := newTestRegion(t, "build", "install")
	ran(p, "build", ir.NodeFailed, 0, time.Second)
	p.UpdateNode(&ir.Node{Step: ir.Step{Name: "install"}, Status: ir.NodeSkipped})
	p.UpdateStatus(&ir.DAGRunStatus{Status: ir.Failed, Log: "/logs/" + strings.Repeat("x", 80)})
	for _, line := range finalReport(t, p, out) {
		assert.NotContains(t, line, "\x1b", "no colors on an ASCII profile")
		assert.LessOrEqual(t, lipgloss.Width(line), 49, line)
	}

	p, out = newTestRegion(t, "build")
	p.profile = colorprofile.TrueColor
	ran(p, "build", ir.NodeFailed, 0, time.Second)
	p.UpdateStatus(&ir.DAGRunStatus{Status: ir.Failed})
	lines := finalReport(t, p, out)
	assert.Contains(t, lines[2], "\x1b[")
	assert.Equal(t, "  ✗ build  1.0s", stringutil.StripANSI(lines[2]))
}

// The tree summary is skipped only when the region's report went to the
// same terminal and the run was not asked to expand its sub-DAG runs.
func TestPrintSummary_SkipsTreeAfterReport(t *testing.T) {
	t.Parallel()

	region, _ := newTestRegion(t, "build")
	a := &Agent{dag: &ir.DAG{Name: "tree-dag", Steps: []ir.Step{{Name: "build"}}}, progressDisplay: region}

	var buf bytes.Buffer
	a.printSummary(context.Background(), &buf, true)
	assert.Contains(t, buf.String(), "tree-dag")

	region.printFinal()
	buf.Reset()
	a.printSummary(context.Background(), &buf, true)
	assert.Empty(t, buf.String())

	a.printSummary(context.Background(), &buf, false)
	assert.Contains(t, buf.String(), "tree-dag")

	// --recursive-output asks for the tree, which the report does not
	// stand for.
	buf.Reset()
	a.expandSubRuns = true
	a.printSummary(context.Background(), &buf, true)
	assert.Contains(t, buf.String(), "tree-dag")
}

// A succeeded run prints its web page and status command after the log.
func TestRegionReport_SeeLines(t *testing.T) {
	t.Parallel()

	p, out := newTestRegion(t, "kernel_build", "kernel_install")
	p.size = func() (int, int) { return 101, 40 }
	p.statusCommand = "dagu --config config.yaml status --run-id=034ruuzf9KIrU0YC1dkjdt kernel"
	p.webURL = "http://127.0.0.1:8086/dag-runs/kernel/034ruuzf9KIrU0YC1dkjdt"
	ran(p, "kernel_build", ir.NodeSucceeded, 0, 142*time.Second)
	ran(p, "kernel_install", ir.NodeSucceeded, 142*time.Second, 3*time.Second)
	p.UpdateStatus(&ir.DAGRunStatus{Status: ir.Succeeded, Log: "/logs/run.log"})

	lines := finalReport(t, p, out)
	t.Log("\n" + strings.Join(lines, "\n"))
	assert.Equal(t, []string{
		"Log: /logs/run.log",
		"Web: http://127.0.0.1:8086/dag-runs/kernel/034ruuzf9KIrU0YC1dkjdt",
		"See: dagu --config config.yaml status --run-id=034ruuzf9KIrU0YC1dkjdt kernel --step <step>",
	}, lines[5:])

	// Without a web page, the command alone; it is never cut.
	p, out = newTestRegion(t, "build")
	p.statusCommand = "dagu --config " + strings.Repeat("x", 60) + " status --run-id=1 kernel"
	p.UpdateStatus(&ir.DAGRunStatus{Status: ir.Succeeded})
	lines = finalReport(t, p, out)
	assert.Equal(t, "See: "+p.statusCommand+" --step <step>", lines[len(lines)-1])
	assert.NotContains(t, out.String(), "Web:")
}
