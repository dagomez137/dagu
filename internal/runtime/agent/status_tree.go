// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

package agent

import (
	"cmp"
	"encoding/json"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/dagucloud/dagu/v2/internal/cmn/cmdutil"
	"github.com/dagucloud/dagu/v2/internal/cmn/logpath"
	"github.com/dagucloud/dagu/v2/internal/ir"
)

// treeIDSep parts the names in a node's id. A step's name may hold a "/".
const treeIDSep = "\x1f"

// treeItemsBytes and treeRecordBytes bound the items.json of a foreach step
// and the record of one item that the tree reads.
const (
	treeItemsBytes  = 64 << 20
	treeRecordBytes = 8 << 20
)

// treeDepth bounds how deep a run's tree is read, so that a run that names
// itself among its sub-DAG runs ends.
const treeDepth = 32

type treeKind int

const (
	// A step is the kind a node has unless it is given another.
	_ treeKind = iota
	// treeRun is the run itself, or one of several sub-DAG runs of a step.
	treeRun
	// treeItem is the body run of a foreach item.
	treeItem
)

// treeNode is a line of a run's tree: a step, a run, or a foreach item,
// with what ran under it.
type treeNode struct {
	// id is the node's path from the root, which stays the same from one
	// read of the run to the next.
	id     string
	name   string
	kind   treeKind
	status ir.NodeStatus
	// worst is the status that matters most in the node and under it.
	worst             ir.NodeStatus
	ran               bool
	started, finished time.Time
	stdout, stderr    string
	// commands are what the step ran, with the values it was given in
	// place once it started. A foreach body step recorded by an earlier
	// version has them as the workflow writes them, for every item.
	commands []string
	// dag and params are those of the sub-DAG run the step started, or of
	// the run the node stands for.
	dag, params string
	errText     string
	children    []*treeNode
	parent      *treeNode
}

// newRunTree reads the tree of status: its steps, under each step the steps
// of the sub-DAG run it started, and under a foreach step its items with
// their body steps. A step that started one sub-DAG run holds that run's
// steps itself; one that started several holds a node for each.
func newRunTree(status *ir.DAGRunStatus, subRun SubRunStatus) *treeNode {
	return newTreeCache().tree(status, subRun)
}

// treeCache keeps what a finished part of a run was read as, so that
// reading an active run again reads only what may have changed.
type treeCache struct {
	runs  map[string]*ir.DAGRunStatus
	items map[string]*ir.ForeachItemStatus
}

func newTreeCache() *treeCache {
	return &treeCache{runs: map[string]*ir.DAGRunStatus{}, items: map[string]*ir.ForeachItemStatus{}}
}

// runNodeStatus is the status of a run as that of a node of the tree.
func runNodeStatus(s ir.Status) ir.NodeStatus {
	switch s {
	case ir.Running:
		return ir.NodeRunning
	case ir.Failed:
		return ir.NodeFailed
	case ir.Aborted:
		return ir.NodeAborted
	case ir.Succeeded:
		return ir.NodeSucceeded
	case ir.PartiallySucceeded:
		return ir.NodePartiallySucceeded
	case ir.Waiting:
		return ir.NodeWaiting
	case ir.Rejected:
		return ir.NodeRejected
	case ir.NotStarted, ir.Queued:
		return ir.NodeNotStarted
	default:
		return ir.NodeNotStarted
	}
}

func (c *treeCache) tree(status *ir.DAGRunStatus, subRun SubRunStatus) *treeNode {
	root := &treeNode{
		id:       status.Name,
		name:     status.Name,
		kind:     treeRun,
		status:   runNodeStatus(status.Status),
		ran:      true,
		started:  parseTimeOr(status.StartedAt, time.Time{}),
		finished: parseTimeOr(status.FinishedAt, time.Time{}),
		stdout:   status.Log,
		dag:      status.Name,
		params:   status.Params,
	}
	b := treeBuilder{subRun: subRun, seen: map[string]bool{status.DAGRunID: true}, cache: c}
	b.addRun(root, status, 0)
	root.settle()
	if status.Status.IsActive() {
		root.finished = time.Time{}
	}
	return root
}

type treeBuilder struct {
	subRun SubRunStatus
	seen   map[string]bool
	cache  *treeCache
}

func (b treeBuilder) addRun(parent *treeNode, status *ir.DAGRunStatus, depth int) {
	// The names of the steps whose logs share a directory, by which the
	// items of a foreach step an earlier version ran are found.
	siblings := make([]string, 0, len(status.Nodes))
	for _, node := range status.Nodes {
		siblings = append(siblings, node.Step.Name)
	}
	for _, node := range status.Nodes {
		b.addStep(parent, node, siblings, depth)
	}
	for _, node := range handlersRun(status) {
		b.addStep(parent, node, siblings, depth)
	}
}

func (b treeBuilder) addStep(parent *treeNode, node *ir.Node, siblings []string, depth int) {
	started := parseTimeOr(node.StartedAt, time.Time{})
	n := parent.add(&treeNode{
		name:     node.Step.Name,
		status:   node.Status,
		ran:      !started.IsZero(),
		started:  started,
		stdout:   node.Stdout,
		stderr:   node.Stderr,
		errText:  node.Error,
		commands: stepCommands(node.Step),
	})
	if !isRunning(node.Status) {
		n.finished = parseTimeOr(node.FinishedAt, started)
	}
	if depth >= treeDepth {
		return
	}
	b.addSubRuns(n, node.SubRuns, depth)
	if node.Stdout != "" && node.Step.ExecutorConfig.Type == ir.ExecutorTypeForeach {
		var body []ir.Step
		if node.Step.Foreach != nil {
			body = node.Step.Foreach.Steps
		}
		b.addItems(n, logpath.ForeachStepDir(filepath.Dir(node.Stdout), node.Step.Name, siblings), body, depth)
	}
}

// stepCommands lists what a step runs: its commands, or its script.
func stepCommands(step ir.Step) []string {
	var commands []string
	for _, c := range step.Commands {
		// The run keeps the command and its arguments as they were
		// evaluated, beside the line the workflow writes.
		if c.Command == "" {
			commands = append(commands, c.String())
			continue
		}
		words := []string{cmdutil.ShellQuote(c.Command)}
		for _, arg := range c.Args {
			words = append(words, cmdutil.ShellQuote(arg))
		}
		commands = append(commands, strings.Join(words, " "))
	}
	switch {
	case len(commands) > 0:
	case step.CmdWithArgs != "":
		commands = append(commands, step.CmdWithArgs)
	case step.Command != "":
		commands = append(commands, strings.Join(append([]string{step.Command}, step.Args...), " "))
	}
	if script := strings.TrimSpace(step.Script); script != "" {
		commands = append(commands, strings.Split(script, "\n")...)
	}
	return commands
}

// addSubRuns puts the sub-DAG runs a step started under n: the steps of
// its one run, or a node for each of several, named by the parallel item
// or the inventory node it ran for.
func (b treeBuilder) addSubRuns(n *treeNode, subRuns []ir.SubDAGRun, depth int) {
	for _, sub := range subRuns {
		holder := n
		if len(subRuns) > 1 {
			// Until the run is read, nothing says it started.
			holder = n.add(&treeNode{
				name:   cmp.Or(strings.Trim(sub.ParallelItem, `"`), sub.Node, sub.DAGName, sub.DAGRunID),
				kind:   treeRun,
				status: ir.NodeNotStarted,
			})
		}
		b.addSubRun(holder, sub.DAGRunID, sub.DAGName, sub.Params, depth)
	}
}

// addSubRun puts the steps of the sub-DAG run under holder. A run that
// cannot be read, or that is already in the tree, leaves holder as it is.
func (b treeBuilder) addSubRun(holder *treeNode, runID, dag, params string, depth int) {
	holder.dag, holder.params = dag, params
	if b.subRun == nil || runID == "" || b.seen[runID] {
		return
	}
	b.seen[runID] = true
	child := b.cache.runs[runID]
	if child == nil {
		var err error
		if child, err = b.subRun(runID); err != nil || child == nil {
			return
		}
		if !child.Status.IsActive() && child.Status != ir.NotStarted && child.Status != ir.Queued {
			b.cache.runs[runID] = child
		}
	}
	holder.dag = cmp.Or(holder.dag, child.Name)
	if holder.kind == treeRun {
		holder.status, holder.ran = runNodeStatus(child.Status), child.StartedAt != ""
		holder.stdout = child.Log
		holder.started = parseTimeOr(child.StartedAt, time.Time{})
		holder.finished = parseTimeOr(child.FinishedAt, time.Time{})
	}
	b.addRun(holder, child, depth+1)
}

// addItems puts the items recorded in dir, the directory of a foreach
// step, under parent, each with its body steps. body is those steps as the
// workflow defines them.
func (b treeBuilder) addItems(parent *treeNode, dir string, body []ir.Step, depth int) {
	var items ir.ForeachItems
	if dir == "" || !readJSON(filepath.Join(dir, logpath.ForeachItemsFile), treeItemsBytes, &items) {
		return
	}
	for _, ref := range items.Items {
		itemDir := filepath.Join(dir, strconv.Itoa(ref.Index))
		item := parent.add(&treeNode{name: cmp.Or(ref.Label, ref.Key, strconv.Itoa(ref.Index)), kind: treeItem, status: ir.NodeNotStarted})
		record := b.cache.items[itemDir]
		if record == nil {
			record = &ir.ForeachItemStatus{}
			if !readJSON(filepath.Join(itemDir, logpath.ForeachItemStatusFile), treeRecordBytes, record) {
				continue
			}
			if record.Status.IsDone() {
				b.cache.items[itemDir] = record
			}
		}
		item.status, item.errText = record.Status, record.Error
		item.started = parseTimeOr(record.StartedAt, time.Time{})
		item.ran = !item.started.IsZero()
		if !isRunning(record.Status) {
			item.finished = parseTimeOr(record.FinishedAt, item.started)
		}
		siblings := make([]string, 0, len(record.Steps))
		for _, step := range record.Steps {
			siblings = append(siblings, step.Name)
		}
		for _, step := range record.Steps {
			started := parseTimeOr(step.StartedAt, time.Time{})
			n := item.add(&treeNode{
				name:     step.Name,
				status:   step.Status,
				ran:      !started.IsZero(),
				started:  started,
				errText:  step.Error,
				commands: stepCommands(ir.Step{Commands: step.Commands}),
			})
			var nested []ir.Step
			for _, def := range body {
				if def.Name != step.Name {
					continue
				}
				if len(step.Commands) == 0 {
					n.commands = stepCommands(def)
				}
				if def.Foreach != nil {
					nested = def.Foreach.Steps
				}
			}
			if !isRunning(step.Status) {
				n.finished = parseTimeOr(step.FinishedAt, started)
			}
			// The record names the logs within the item's directory.
			if step.Stdout != "" {
				n.stdout = filepath.Join(itemDir, filepath.Base(step.Stdout))
			}
			if step.Stderr != "" {
				n.stderr = filepath.Join(itemDir, filepath.Base(step.Stderr))
			}
			if depth >= treeDepth {
				continue
			}
			b.addSubRuns(n, step.SubRuns, depth)
			if step.Foreach {
				b.addItems(n, logpath.ForeachStepDir(itemDir, step.Name, siblings), nested, depth+1)
			}
		}
	}
}

// readJSON reads the JSON file at path into v, if it is one of at most
// limit bytes.
func readJSON(path string, limit int64, v any) bool {
	info, err := os.Stat(path)
	if err != nil || info.Size() > limit {
		return false
	}
	data, err := os.ReadFile(path) //nolint:gosec // a file of the run's own log directory
	if err != nil {
		return false
	}
	return json.Unmarshal(data, v) == nil
}

func (n *treeNode) add(child *treeNode) *treeNode {
	child.parent = n
	child.id = n.id + treeIDSep + child.name
	for i := 2; n.child(child.id) != nil; i++ {
		child.id = n.id + treeIDSep + child.name + "#" + strconv.Itoa(i)
	}
	n.children = append(n.children, child)
	return child
}

func (n *treeNode) child(id string) *treeNode {
	for _, c := range n.children {
		if c.id == id {
			return c
		}
	}
	return nil
}

// settle sets worst of n and of the nodes under it.
func (n *treeNode) settle() {
	rank := func(s ir.NodeStatus) int {
		for i, r := range barRank {
			if r == s {
				return i
			}
		}
		return len(barRank)
	}
	worst := ir.NodeSkipped
	for _, c := range n.children {
		c.settle()
		// A step that did not start in a finished part of the run was not
		// reached, which says nothing of the steps that ran.
		if c.worst == ir.NodeNotStarted && !c.ran {
			continue
		}
		if rank(c.worst) < rank(worst) {
			worst = c.worst
		}
	}
	n.worst = n.status
	if len(n.children) > 0 && rank(worst) < rank(n.worst) {
		n.worst = worst
	}
}

// attention is whether the node or one under it failed, runs or waits.
func (n *treeNode) attention() bool {
	return n.worst != ir.NodeSkipped && n.worst != ir.NodeNotStarted && n.worst != ir.NodeSucceeded
}

// label is the node's path below the root, such as trees › gcc › build.
func (n *treeNode) label() string {
	var parts []string
	for at := n; at != nil; at = at.parent {
		if at.parent == nil && at != n {
			break
		}
		parts = append([]string{cleanLine(at.name)}, parts...)
	}
	return strings.Join(parts, " › ")
}

// walk calls visit for n and each node under it, top down, and does not go
// under a node visit returns false for.
func (n *treeNode) walk(depth int, visit func(n *treeNode, depth int) bool) {
	if !visit(n, depth) {
		return
	}
	for _, c := range n.children {
		c.walk(depth+1, visit)
	}
}
