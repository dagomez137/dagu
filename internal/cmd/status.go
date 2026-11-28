// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

package cmd

import (
	"context"
	"fmt"
	"os"
	"time"

	"github.com/charmbracelet/colorprofile"
	"github.com/dagucloud/dagu/v2/internal/backfill"
	"github.com/dagucloud/dagu/v2/internal/dagrun"
	"github.com/dagucloud/dagu/v2/internal/ir"
	"github.com/dagucloud/dagu/v2/internal/output"
	"github.com/dagucloud/dagu/v2/internal/persis"
	"github.com/dagucloud/dagu/v2/internal/runtime/agent"
	"github.com/spf13/cobra"
	"golang.org/x/term"
)

func Status() *cobra.Command {
	return NewCommand(
		&cobra.Command{
			Use:   "status [flags] [DAG name]",
			Short: "Display the current status of a DAG-run",
			Long: `Show real-time status information for a specified DAG-run instance.

This command retrieves and displays the current execution status of a DAG-run,
including its state (running, completed, failed), process ID, and other relevant details.

On a terminal it prints the report dagu start ends with: a line per step,
the output of the step that failed, and the run's log. Elsewhere it prints
a tree of the steps with their commands and output.

Flags:
  --run-id string (optional)     Unique identifier of the DAG-run to check.
                                 If not provided, it will show the status of the
                                 most recent DAG-run for the given name.
  --sub-run-id string (optional) Unique identifier of a sub DAG-run.
                                 Requires --run-id to be provided.
                                 Use this to check the status of nested DAG executions.
  --step string (optional)       Print one step's line and its whole log. A
                                 sub-DAG run's step is parent/item/step.
  --format string (optional)     report or tree. The default is the report on a
                                 terminal without --recursive-output, and the
                                 tree otherwise.
  --browse (optional)            Browse the run on the whole terminal: the tree
                                 of its steps, with sub-DAG runs and foreach
                                 items, beside the command and the log of the
                                 step chosen, and from there the DAG's other
                                 runs. Without a DAG name it opens on the
                                 latest runs of every DAG. Press ? there for
                                 its keys.

Example:
  dagu status --run-id=abc123 my_dag
  dagu status my_dag  # Shows status of the most recent DAG-run
  dagu status --run-id=abc123 --sub-run-id=def456 my_dag  # Shows status of a sub DAG-run
  dagu status --run-id=abc123 --step=build my_dag  # Prints the build step's log
  dagu status --browse my_dag  # Walks the steps of the most recent DAG-run and their logs
  dagu status --browse  # Lists the latest DAG-runs of every DAG, to walk one
`,
			Args: cobra.MaximumNArgs(1),
		}, statusFlags, runStatus,
	)
}

var statusFlags = []commandLineFlag{
	dagRunIDFlagStatus,
	subDAGRunIDFlagStatus,
	recursiveOutputFlag,
	statusFormatFlag,
	stepFlagStatus,
	browseFlagStatus,
}

func runStatus(ctx *Context, args []string) error {
	recursive, err := ctx.Command.Flags().GetBool(recursiveOutputFlag.name)
	if err != nil {
		return fmt.Errorf("failed to read %s: %w", recursiveOutputFlag.name, err)
	}
	if ctx.IsRemote() {
		// A remote server holds the steps' logs and the sub-DAG runs the
		// report reads, so a remote context prints the tree.
		step, _ := ctx.StringParam("step")
		format, _ := ctx.StringParam("format")
		browse, _ := ctx.Command.Flags().GetBool(browseFlagStatus.name)
		if browse {
			return fmt.Errorf("--browse needs a local context")
		}
		if step != "" || format == statusFormatReport {
			return fmt.Errorf("--step and --format=report need a local context")
		}
		if len(args) == 0 {
			return fmt.Errorf("a DAG name is needed")
		}
		return remoteRunStatus(ctx, args, recursive)
	}
	dagRunID, err := ctx.StringParam("run-id")
	if err != nil {
		return fmt.Errorf("failed to get dag-run ID: %w", err)
	}

	subDAGRunID, err := ctx.StringParam("sub-run-id")
	if err != nil {
		return fmt.Errorf("failed to get sub-dag-run ID: %w", err)
	}

	if subDAGRunID != "" && dagRunID == "" {
		return fmt.Errorf("--sub-run-id requires --run-id to be provided (root DAG run context is needed)")
	}

	tty := term.IsTerminal(int(os.Stdout.Fd()))
	format, err := ctx.StringParam("format")
	if err != nil {
		return fmt.Errorf("failed to get format: %w", err)
	}
	browse, err := ctx.Command.Flags().GetBool(browseFlagStatus.name)
	if err != nil {
		return fmt.Errorf("failed to read %s: %w", browseFlagStatus.name, err)
	}
	if err := checkBrowse(browse, format, recursive, tty && term.IsTerminal(int(os.Stdin.Fd()))); err != nil {
		return err
	}
	format, err = statusFormat(format, tty, recursive)
	if err != nil {
		return err
	}
	step, err := ctx.StringParam("step")
	if err != nil {
		return fmt.Errorf("failed to get step: %w", err)
	}

	if len(args) == 0 {
		if !browse || dagRunID != "" || step != "" {
			return fmt.Errorf("a DAG name is needed, but with --browse alone")
		}
		return agent.RunBrowser(ctx, browseOptions(ctx, agent.BrowseRun{}, ""))
	}
	name, err := extractDAGName(ctx, args[0])
	if err != nil {
		return fmt.Errorf("failed to extract DAG name: %w", err)
	}

	attempt, err := extractAttemptForStatus(ctx, name, dagRunID, subDAGRunID)
	if err != nil {
		return fmt.Errorf("failed to extract attempt: %w", err)
	}

	dag, err := attempt.ReadDAG(ctx)
	if err != nil {
		return fmt.Errorf("failed to read DAG from run data: %w", err)
	}

	readStatus, subRun := statusReader(ctx, attempt, dag, subDAGRunID != "")
	dagStatus, err := readStatus()
	if err != nil {
		return err
	}

	if format == statusFormatTree && step == "" && !browse {
		var subRuns output.SubRunResolver
		if recursive {
			subRuns = subRunStatusResolver(ctx, dagStatus, name, dagRunID)
		}
		displayTreeStatus(dag, dagStatus, subRuns, ctx.Config.Core.SummaryLines)
		if dagRunID == "" {
			return showLatestBackfill(ctx, dag)
		}
		return nil
	}

	if browse {
		if step != "" {
			return fmt.Errorf("--browse shows every step: give it without --step")
		}
		opts := browseOptions(ctx, agent.BrowseRun{Load: readStatus, SubRun: subRun}, name)
		// A sub-DAG run is browsed alone: the runs listed are root runs.
		if subDAGRunID != "" {
			opts.Runs, opts.Open = nil, nil
		}
		return agent.RunBrowser(ctx, opts)
	}
	report := agent.NewStatusReport(dagStatus, subRun, time.Now())
	opts := agent.ReportOptions{
		Width:   stdoutWidth(),
		Profile: colorprofile.Detect(os.Stdout, os.Environ()),
	}
	if step != "" {
		return report.WriteStep(os.Stdout, step, opts)
	}
	if subDAGRunID == "" {
		opts.WebURL = runWebURL(ctx.Config.Server, dagStatus.Name, dagStatus.DAGRunID)
		opts.StatusCommand = statusCommand(os.Args[0], ctx.Command, dagStatus.DAGRunID)
	} else {
		opts.StatusCommand = statusCommand(os.Args[0], ctx.Command, dagRunID)
	}
	if err := report.Write(os.Stdout, opts); err != nil {
		return err
	}
	if dagRunID == "" {
		return showLatestBackfill(ctx, dag)
	}
	return nil
}

const (
	statusFormatReport = "report"
	statusFormatTree   = "tree"
)

// browseRunsListed is how many runs --browse lists to open.
const browseRunsListed = 200

// browseOptions are those of a browser that opens on run and lists the
// runs of the DAG name, or of every DAG without one.
func browseOptions(ctx *Context, run agent.BrowseRun, name string) agent.BrowseOptions {
	return agent.BrowseOptions{
		Run:     run,
		In:      os.Stdin,
		Out:     os.Stdout,
		Profile: colorprofile.Detect(os.Stdout, os.Environ()),
		Runs: func() ([]*ir.DAGRunStatus, error) {
			return ctx.Persistence.DAGRunRepository.ListStatuses(ctx, persis.DAGRunListOptions{
				ExactName: name, AllHistory: true, Limit: browseRunsListed,
			})
		},
		Open: func(dagName, runID string) (agent.BrowseRun, error) {
			attempt, err := ctx.Persistence.DAGRunRepository.FindAttempt(ctx, ir.NewDAGRunRef(dagName, runID))
			if err != nil {
				return agent.BrowseRun{}, err
			}
			dag, err := attempt.ReadDAG(ctx)
			if err != nil {
				return agent.BrowseRun{}, err
			}
			load, subRun := statusReader(ctx, attempt, dag, false)
			return agent.BrowseRun{Load: load, SubRun: subRun}, nil
		},
	}
}

// statusReader returns what reads the status of attempt, a run of dag, and
// what reads a sub-DAG run under the root of the status last read. A
// running root DAG is asked for the status its process holds; a sub DAG's
// stored status is used, since it may run on a different worker.
func statusReader(ctx *Context, attempt dagrun.Attempt, dag *ir.DAG, sub bool) (func() (*ir.DAGRunStatus, error), agent.SubRunStatus) {
	var root ir.DAGRunRef
	read := func() (*ir.DAGRunStatus, error) {
		dagStatus, err := attempt.ReadStatus(ctx)
		if err != nil {
			return nil, fmt.Errorf("failed to read status from attempt: %w", err)
		}
		if dagStatus.Status == ir.Running && !sub {
			realtimeStatus, err := ctx.DAGRunMgr.GetCurrentStatus(ctx, dag, dagStatus.DAGRunID)
			if err != nil {
				return nil, fmt.Errorf("failed to retrieve current status: %w", err)
			}
			if realtimeStatus.DAGRunID == dagStatus.DAGRunID {
				dagStatus = realtimeStatus
			}
		}
		root = dagStatus.Root
		if root.ID == "" {
			root = ir.NewDAGRunRef(dagStatus.Name, dagStatus.DAGRunID)
		}
		return dagStatus, nil
	}
	subRun := func(subRunID string) (*ir.DAGRunStatus, error) {
		attempt, err := ctx.Persistence.DAGRunRepository.FindSubAttempt(ctx, root, subRunID)
		if err != nil {
			return nil, err
		}
		return attempt.ReadStatus(ctx)
	}
	return read, subRun
}

// checkBrowse refuses --browse with what it cannot go with: another way to
// print the run, or no terminal to browse it on.
func checkBrowse(browse bool, format string, recursive, tty bool) error {
	switch {
	case !browse:
		return nil
	case format != "" || recursive:
		return fmt.Errorf("--browse shows the run itself: give it without --format and --recursive-output")
	case !tty:
		return fmt.Errorf("--browse needs a terminal")
	default:
		return nil
	}
}

// statusFormat returns format, or by default the report on a terminal and
// the tree elsewhere, which scripts and the conformance tests parse. The
// tree is also the default with --recursive-output, which expands it: the
// report lists a few sub-DAG runs and none of their output.
func statusFormat(format string, tty, recursive bool) (string, error) {
	switch format {
	case "":
		if tty && !recursive {
			return statusFormatReport, nil
		}
		return statusFormatTree, nil
	case statusFormatReport, statusFormatTree:
		return format, nil
	default:
		return "", fmt.Errorf("invalid --format %q: must be report or tree", format)
	}
}

// stdoutWidth is the report's width on stdout: one column less than the
// terminal, as the region uses, or 100 when stdout is not a terminal.
func stdoutWidth() int {
	cols, _, err := term.GetSize(int(os.Stdout.Fd()))
	if err != nil || cols <= 1 {
		return 100
	}
	return max(cols-1, 20)
}

// showLatestBackfill prints the DAG's backfill an operator should see, as
// backfill.Latest picks it.
func showLatestBackfill(ctx *Context, dag *ir.DAG) error {
	if ctx.Persistence.BackfillStore == nil {
		return nil
	}
	sched := backfill.SlotSchedule{Schedules: boundStartSchedules(ctx, dag), Location: ctx.Config.Core.Location}
	report, err := backfill.Latest(ctx, ctx.Persistence.BackfillStore, latestRunStatus(ctx.Persistence.DAGRunRepository), ctx.Persistence.DAGRunRepository, dag, sched)
	if err != nil || report == nil {
		return err
	}
	_, err = fmt.Fprintf(ctx.Command.OutOrStdout(), "\nLatest backfill %s: %s; %s (dagu backfill status %s)\n",
		report.Record.ID, backfillStatusLabel(ctx, report.Record), backfillSlotCounts(*report), report.Record.ID)
	return err
}

// displayTreeStatus prints the status tree of a run. A non-nil subRuns
// resolver expands the run's sub-runs inline.
func displayTreeStatus(dag *ir.DAG, dagStatus *ir.DAGRunStatus, subRuns output.SubRunResolver, outputLines int) {
	config := output.DefaultConfig()
	config.ColorEnabled = term.IsTerminal(int(os.Stdout.Fd()))
	config.SubRunResolver = subRuns
	config.MaxOutputLines = outputLines

	renderer := output.NewRenderer(config)
	fmt.Print(renderer.RenderDAGStatus(dag, dagStatus))
}

// subRunStatusResolver resolves sub-run status under the displayed run's root,
// locally via the run store or remotely via the server's sub-run endpoint.
func subRunStatusResolver(ctx *Context, dagStatus *ir.DAGRunStatus, dagName, dagRunID string) output.SubRunResolver {
	if ctx.IsRemote() {
		// The sub-run endpoint treats a literal "latest" or empty run ID as a
		// root ID, so resolve it to the displayed run's recorded ID first.
		rootName, rootID := dagName, dagRunID
		if rootID == "" || rootID == "latest" {
			rootName, rootID = dagStatus.Name, dagStatus.DAGRunID
		}
		return withSubRunLookupBudget(subRunStatusLookupBudget, func(sub ir.SubDAGRun) (*ir.DAGRunStatus, error) {
			lookupCtx, cancel := context.WithTimeout(ctx, subRunStatusLookupTimeout)
			defer cancel()
			detail, err := ctx.Remote.getSubDAGRunDetails(lookupCtx, rootName, rootID, sub.DAGRunID)
			if err != nil {
				return nil, err
			}
			return toExecStatus(detail)
		})
	}
	// The displayed run may be the latest; its recorded ID is the root under
	// which all descendants are stored.
	root := ir.NewDAGRunRef(dagName, dagRunID)
	if dagRunID == "" || dagRunID == "latest" {
		root = ir.NewDAGRunRef(dagStatus.Name, dagStatus.DAGRunID)
	}
	return func(sub ir.SubDAGRun) (*ir.DAGRunStatus, error) {
		return ctx.DAGRunMgr.FindSubDAGRunStatus(ctx, root, sub.DAGRunID)
	}
}

// extractAttemptForStatus returns the appropriate Attempt based on the provided IDs.
// For sub DAG runs, it finds the nested attempt under the root run.
// For root runs, it finds either the specified run or the latest run.
func extractAttemptForStatus(ctx *Context, name, dagRunID, subDAGRunID string) (dagrun.Attempt, error) {
	if subDAGRunID != "" {
		dagRunRef := ir.NewDAGRunRef(name, dagRunID)
		attempt, err := ctx.Persistence.DAGRunRepository.FindSubAttempt(ctx, dagRunRef, subDAGRunID)
		if err != nil {
			return nil, fmt.Errorf("failed to find sub dag-run with ID %s under root %s: %w",
				subDAGRunID, dagRunID, err)
		}
		return attempt, nil
	}

	if dagRunID != "" {
		dagRunRef := ir.NewDAGRunRef(name, dagRunID)
		attempt, err := ctx.Persistence.DAGRunRepository.FindAttempt(ctx, dagRunRef)
		if err != nil {
			return nil, fmt.Errorf("failed to find run data for dag-run ID %s: %w", dagRunID, err)
		}
		return attempt, nil
	}

	attempt, err := ctx.Persistence.DAGRunRepository.LatestAttempt(ctx, name, persis.DAGRunLatestAttemptOptions{})
	if err != nil {
		return nil, fmt.Errorf("failed to find the latest run data for DAG %s: %w", name, err)
	}
	return attempt, nil
}
