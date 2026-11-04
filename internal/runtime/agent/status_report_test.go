// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

package agent

import (
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/charmbracelet/colorprofile"
	"github.com/dagucloud/dagu/v2/internal/cmn/stringutil"
	"github.com/dagucloud/dagu/v2/internal/ir"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// stored is a step as a run's status stores it, which ran from offset
// start for d, or is still running when d is negative.
func stored(name string, status ir.NodeStatus, start, d time.Duration, log string) *ir.Node {
	n := &ir.Node{Step: ir.Step{Name: name}, Status: status, Stdout: log, Stderr: log}
	if status == ir.NodeNotStarted || status == ir.NodeSkipped {
		return n
	}
	n.StartedAt = stringutil.FormatTime(reportT0.Add(start))
	if d >= 0 {
		n.FinishedAt = stringutil.FormatTime(reportT0.Add(start + d))
	}
	return n
}

func storedRun(status ir.Status, d time.Duration, nodes ...*ir.Node) *ir.DAGRunStatus {
	s := &ir.DAGRunStatus{Name: "kernel", DAGRunID: "034run", Params: "ref=v7.3", Status: status, Nodes: nodes, Log: "/logs/run.log"}
	if status != ir.Queued {
		s.StartedAt = stringutil.FormatTime(reportT0)
	}
	if !status.IsActive() {
		s.FinishedAt = stringutil.FormatTime(reportT0.Add(d))
	}
	return s
}

func writeLog(t *testing.T, name, text string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), name+".out")
	require.NoError(t, os.WriteFile(path, []byte(text), 0o600))
	return path
}

func statusLines(t *testing.T, status *ir.DAGRunStatus, sub SubRunStatus, now time.Time, web string) []string {
	t.Helper()
	var buf bytes.Buffer
	require.NoError(t, NewStatusReport(status, sub, now).Write(&buf, ReportOptions{Width: 140, Profile: colorprofile.Ascii, WebURL: web}))
	t.Log("\n" + buf.String())
	return strings.Split(strings.TrimSuffix(buf.String(), "\n"), "\n")
}

var reportStarted = reportT0.Format("2006-01-02 15:04:05")

func TestStatusReport_Success(t *testing.T) {
	t.Parallel()

	status := storedRun(ir.Succeeded, 147*time.Second,
		stored("kernel_kconfig", ir.NodeSucceeded, 0, 5*time.Second, "/logs/kconfig.out"),
		stored("kernel_merge_config", ir.NodeSkipped, 0, 0, ""),
		stored("kernel_build", ir.NodeSucceeded, 5*time.Second, 142*time.Second, "/logs/build.out"),
	)
	status.OnExit = stored("onExit", ir.NodeSucceeded, 147*time.Second, 0, "/logs/exit.out")
	status.OnFailure = stored("onFailure", ir.NodeNotStarted, 0, 0, "")

	lines := statusLines(t, status, nil, reportT0.Add(time.Hour), "http://127.0.0.1:8086/dag-runs/kernel/034run")
	assert.True(t, strings.HasPrefix(lines[0], "kernel  034run  ref=v7.3 "), lines[0])
	assert.True(t, strings.HasSuffix(lines[0], " 2m 27s"), lines[0])
	assert.Equal(t, []string{
		"  ✓ kernel_kconfig          5.0s",
		"  ⊘ kernel_merge_config  skipped",
		"  ✓ kernel_build          2m 22s",
		"  ✓ onExit                    0s",
		"Succeeded: 2 ran, 1 skipped in 2m 27s, started " + reportStarted,
		"Log: /logs/run.log",
		"Web: http://127.0.0.1:8086/dag-runs/kernel/034run",
	}, lines[2:])
}

func TestStatusReport_FailureShowsLog(t *testing.T) {
	t.Parallel()

	var out strings.Builder
	for i := range 30 {
		fmt.Fprintf(&out, "  CC file%d.o\n", i)
	}
	out.WriteString("make: *** [Makefile:248: __sub-make] Error 2\n")
	build := writeLog(t, "build", out.String())
	status := storedRun(ir.Failed, 30*time.Second,
		stored("kernel_kconfig", ir.NodeSucceeded, 0, 5*time.Second, "/logs/kconfig.out"),
		stored("kernel_build", ir.NodeFailed, 5*time.Second, 25*time.Second, build),
		stored("kernel_install", ir.NodeAborted, 0, 0, ""),
	)
	status.Nodes[2].StartedAt = ""

	lines := statusLines(t, status, nil, reportT0.Add(time.Hour), "")
	assert.Equal(t, "  ✗ kernel_build      25.0s", lines[3])
	assert.Equal(t, "  ⊘ kernel_install  aborted", lines[4])
	assert.True(t, strings.HasPrefix(lines[5], "╭─ kernel_build ─"), lines[5])
	assert.Equal(t, "│   CC file21.o", strings.TrimRight(lines[6], " │"))
	assert.Equal(t, "│ make: *** [Makefile:248: __sub-make] Error 2", strings.TrimRight(lines[6+regionWindowLines-1], " │"))
	rest := lines[6+regionWindowLines+1:]
	assert.Equal(t, []string{
		"Failed: 1 ran, 1 failed, 1 skipped in 30.0s, started " + reportStarted,
		"Log: /logs/run.log",
		"  kernel_build: " + build,
	}, rest)
}

func TestStatusReport_Running(t *testing.T) {
	t.Parallel()

	build := writeLog(t, "build", "  CC init/main.o\n  LD vmlinux")
	status := storedRun(ir.Running, 0,
		stored("kernel_kconfig", ir.NodeSucceeded, 0, 5*time.Second, "/logs/kconfig.out"),
		stored("kernel_build", ir.NodeRunning, 5*time.Second, -1, build),
		stored("kernel_install", ir.NodeNotStarted, 0, 0, ""),
	)

	lines := statusLines(t, status, nil, reportT0.Add(90*time.Second), "")
	assert.True(t, strings.HasSuffix(lines[0], " 1m 30s"), lines[0])
	assert.Regexp(t, `^  ● kernel_build +\S+`, lines[3])
	assert.Equal(t, "  ⊘ kernel_install  not started", lines[4])
	assert.True(t, strings.HasPrefix(lines[5], "╭─ kernel_build ─"), lines[5])
	assert.Equal(t, "│   LD vmlinux", strings.TrimRight(lines[7], " │"))
	assert.Contains(t, lines, "Running: 1 ran, 2 pending in 1m 30s, started "+reportStarted)
}

func TestStatusReport_Queued(t *testing.T) {
	t.Parallel()

	status := storedRun(ir.Queued, 0,
		stored("kernel_kconfig", ir.NodeNotStarted, 0, 0, ""),
		stored("kernel_build", ir.NodeNotStarted, 0, 0, ""),
	)
	lines := statusLines(t, status, nil, reportT0, "")
	assert.Equal(t, []string{
		"  ⊘ kernel_kconfig  not started",
		"  ⊘ kernel_build    not started",
		"Queued: 0 ran, 2 pending in 0s",
		"Log: /logs/run.log",
	}, lines[2:])
}

// A sub-DAG run's steps are read through the loader, listed under the step
// that started them and addressed by --step as parent/item/step.
func TestStatusReport_SubRuns(t *testing.T) {
	t.Parallel()

	check := writeLog(t, "check", "generic/001 failed\n")
	sections := stored("sections", ir.NodeFailed, 0, 20*time.Second, "/logs/sections.out")
	sections.SubRuns = []ir.SubDAGRun{{DAGRunID: "c1", ParallelItem: `"xfs"`}, {DAGRunID: "c2", ParallelItem: `"ext4"`}}
	status := storedRun(ir.Failed, 20*time.Second, sections)
	subs := map[string]*ir.DAGRunStatus{
		"c1": storedRun(ir.Failed, 10*time.Second, stored("check", ir.NodeFailed, time.Second, 9*time.Second, check)),
		"c2": storedRun(ir.Succeeded, 10*time.Second, stored("check", ir.NodeSucceeded, 0, 10*time.Second, "/logs/c2.out")),
	}
	load := func(id string) (*ir.DAGRunStatus, error) { return subs[id], nil }

	lines := statusLines(t, status, load, reportT0.Add(time.Hour), "")
	assert.Equal(t, []string{
		"  ✗ sections   20.0s",
		"    ✗ xfs",
		"      ✗ check   9.0s",
		"    ✓ ext4",
		"      ✓ check  10.0s",
	}, lines[2:7])
	assert.True(t, strings.HasPrefix(lines[7], "╭─ sections › xfs › check ─"), lines[7])

	var buf bytes.Buffer
	require.NoError(t, NewStatusReport(status, load, reportT0).WriteStep(&buf, "sections/xfs/check", ReportOptions{Width: 70, Profile: colorprofile.Ascii}))
	assert.Equal(t, "  ✗ sections/xfs/check  9.0s  "+check+"\ngeneric/001 failed\n", buf.String())
}

// The runs of a step on several nodes share a DAG and have no item: each
// is named by its node, which --step then tells apart.
func TestStatusReport_NodeRuns(t *testing.T) {
	t.Parallel()

	web1, web2 := writeLog(t, "web1", "deployed to web1\n"), writeLog(t, "web2", "deployed to web2\n")
	deploy := stored("deploy", ir.NodeSucceeded, 0, 20*time.Second, "/logs/deploy.out")
	deploy.SubRuns = []ir.SubDAGRun{{DAGRunID: "c1", DAGName: "kernel", Node: "web1"}, {DAGRunID: "c2", DAGName: "kernel", Node: "web2"}}
	status := storedRun(ir.Succeeded, 20*time.Second, deploy)
	subs := map[string]*ir.DAGRunStatus{
		"c1": storedRun(ir.Succeeded, 10*time.Second, stored("deploy", ir.NodeSucceeded, 0, 9*time.Second, web1)),
		"c2": storedRun(ir.Succeeded, 10*time.Second, stored("deploy", ir.NodeSucceeded, 0, 10*time.Second, web2)),
	}
	load := func(id string) (*ir.DAGRunStatus, error) { return subs[id], nil }

	lines := statusLines(t, status, load, reportT0.Add(time.Hour), "")
	assert.Equal(t, []string{
		"  ✓ deploy      20.0s",
		"    ✓ web1",
		"      ✓ deploy   9.0s",
		"    ✓ web2",
		"      ✓ deploy  10.0s",
	}, lines[2:7])

	var buf bytes.Buffer
	require.NoError(t, NewStatusReport(status, load, reportT0).WriteStep(&buf, "deploy/web2/deploy", ReportOptions{Width: 70, Profile: colorprofile.Ascii}))
	assert.Contains(t, buf.String(), "deployed to web2\n")
}

func TestStatusReport_WriteStep(t *testing.T) {
	t.Parallel()

	build := writeLog(t, "build", "  CC init/main.o\n")
	stderr := writeLog(t, "build-err", "warning: unused\n")
	exit := writeLog(t, "exit", "cleaned up\n")
	node := stored("kernel_build", ir.NodeFailed, 0, 142*time.Second, build)
	node.Stderr = stderr
	status := storedRun(ir.Failed, 142*time.Second, stored("kernel_kconfig", ir.NodeSucceeded, 0, time.Second, "/logs/kconfig.out"), node)
	status.OnExit = stored("onExit", ir.NodeSucceeded, 142*time.Second, 0, exit)
	report := NewStatusReport(status, nil, reportT0)
	opts := ReportOptions{Width: 70, Profile: colorprofile.Ascii}

	var buf bytes.Buffer
	require.NoError(t, report.WriteStep(&buf, "kernel_build", opts))
	assert.Equal(t, "  ✗ kernel_build  2m 22s  "+build+"\n  CC init/main.o\nstderr: "+stderr+"\nwarning: unused\n", buf.String())

	buf.Reset()
	require.NoError(t, report.WriteStep(&buf, "onExit", opts))
	assert.Equal(t, "  ✓ onExit  0s  "+exit+"\ncleaned up\n", buf.String())

	err := report.WriteStep(&buf, "kernel_boot", opts)
	require.ErrorIs(t, err, ErrUnknownStep)
	assert.Contains(t, err.Error(), "kernel_kconfig, kernel_build, onExit")
}

// The See line ends with --step <step> in every run state.
func TestStatusReport_SeeLine(t *testing.T) {
	t.Parallel()

	const cmd = "dagu --config config.yaml status --run-id=034run kernel"
	for _, status := range []*ir.DAGRunStatus{
		storedRun(ir.Succeeded, time.Minute, stored("kernel_build", ir.NodeSucceeded, 0, time.Second, "/logs/b.out")),
		storedRun(ir.Failed, time.Minute, stored("kernel_build", ir.NodeFailed, 0, time.Second, "/logs/b.out")),
		storedRun(ir.Running, 0, stored("kernel_build", ir.NodeRunning, 0, -1, "/logs/b.out")),
		storedRun(ir.Queued, 0, stored("kernel_build", ir.NodeNotStarted, 0, 0, "")),
	} {
		var buf bytes.Buffer
		require.NoError(t, NewStatusReport(status, nil, reportT0.Add(time.Hour)).Write(&buf, ReportOptions{Width: 140, Profile: colorprofile.Ascii, StatusCommand: cmd}))
		assert.True(t, strings.HasSuffix(buf.String(), "\nSee: "+cmd+" --step <step>\n"), "%s: %s", status.Status, buf.String())
	}
}
