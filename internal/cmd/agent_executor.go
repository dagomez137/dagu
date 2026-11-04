// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

package cmd

import (
	"fmt"
	"net"
	"net/url"
	"os"
	"strconv"
	"strings"

	"github.com/dagucloud/dagu/v2/internal/cmn/buildenv"
	"github.com/dagucloud/dagu/v2/internal/cmn/cmdutil"
	"github.com/dagucloud/dagu/v2/internal/cmn/config"
	"github.com/dagucloud/dagu/v2/internal/cmn/logger"
	"github.com/dagucloud/dagu/v2/internal/cmn/logger/tag"
	"github.com/dagucloud/dagu/v2/internal/ir"
	"github.com/dagucloud/dagu/v2/internal/runtime/agent"
	"github.com/spf13/cobra"
	"golang.org/x/term"
)

// ExecuteAgent runs an agent with optional progress display and handles common execution logic
func ExecuteAgent(ctx *Context, agentInstance *agent.Agent, dag *ir.DAG, dagRunID string, logFile *os.File) error {
	// Check if progress display should be enabled
	enableProgress := shouldEnableProgress(ctx)

	// Configure logger for progress display if needed
	if enableProgress {
		configureLoggerForProgress(ctx, logFile)
	} else {
		// Normal logging configuration
		ctx.LogToFile(logFile)
	}

	// Set up signal handling
	listenSignals(ctx, agentInstance)

	// Run the DAG
	if err := agentInstance.Run(ctx); err != nil {
		logCtx := logger.WithValues(ctx, tag.DAG(dag.Name), tag.RunID(dagRunID))
		logger.Error(logCtx, "Failed to execute dag-run",
			tag.Error(err),
		)
		if ctx.Proc != nil {
			_ = ctx.Proc.Stop(ctx)
		}
		if ctx.Quiet {
			exitFailed()
		} else {
			agentInstance.PrintSummary(ctx)
			// If progress display was enabled, exit directly without returning error
			// to avoid printing "exit status 1" which ruins the UI
			if enableProgress {
				exitFailed()
			}
			return fmt.Errorf("failed to execute the dag-run %s (dag-run ID: %s): %w",
				dag.Name, dagRunID, err)
		}
	}

	// Print summary if not quiet
	if !ctx.Quiet {
		agentInstance.PrintSummary(ctx)
	}

	return nil
}

// shouldEnableProgress checks if progress display should be enabled
func shouldEnableProgress(ctx *Context) bool {
	return !ctx.Quiet &&
		os.Getenv("DISABLE_PROGRESS") == "" &&
		isTerminal(os.Stderr)
}

// configureLoggerForProgress sets up the logger for progress display. It enables debug mode when ctx.Config.Core.Debug
// is true, applies ctx.Config.Core.LogFormat when set, and directs output to logFile when provided.
func configureLoggerForProgress(ctx *Context, logFile *os.File) {
	var opts []logger.Option
	if ctx.Config.Core.Debug {
		opts = append(opts, logger.WithDebug())
	}
	opts = append(opts, logger.WithQuiet()) // Suppress stderr output
	if ctx.Config.Core.LogFormat != "" {
		opts = append(opts, logger.WithFormat(ctx.Config.Core.LogFormat))
	}
	if logFile != nil {
		opts = append(opts, logger.WithRunWriter(logFile))
	}
	ctx.Context = logger.WithLogger(ctx.Context, logger.NewLogger(opts...))
}

// isTerminal checks if the given file is a terminal
func isTerminal(f *os.File) bool {
	return term.IsTerminal(int(f.Fd()))
}

// exitFailed ends the process with status 1 at once, first removing what a
// command removes as it returns.
func exitFailed() {
	buildenv.Release()
	os.Exit(1)
}

// statusCommand is the dagu status command line for a run of the DAG c was
// given, with argv0, the flags that select where runs are stored and any
// --sub-run-id, so it runs as printed.
func statusCommand(argv0 string, c *cobra.Command, dagRunID string) string {
	flags := c.Flags()
	if flags.NArg() == 0 || dagRunID == "" {
		return ""
	}
	words := []string{cmdutil.ShellQuote(argv0)}
	for _, name := range []string{"context", "config", "dagu-home", "project"} {
		if f := flags.Lookup(name); f != nil && f.Changed {
			words = append(words, "--"+name, cmdutil.ShellQuote(f.Value.String()))
		}
	}
	words = append(words, "status", "--run-id="+cmdutil.ShellQuote(dagRunID))
	if f := flags.Lookup("sub-run-id"); f != nil && f.Changed {
		words = append(words, "--sub-run-id="+cmdutil.ShellQuote(f.Value.String()))
	}
	words = append(words, cmdutil.ShellQuote(flags.Arg(0)))
	return strings.Join(words, " ")
}

// runWebURL is the address of a run's page in the web UI: public_url when
// set, which holds any base path, or else the server's address with a
// wildcard host replaced by one a browser can open. It is empty when there
// is no port.
func runWebURL(server config.Server, dagName, dagRunID string) string {
	page := "/dag-runs/" + url.PathEscape(dagName) + "/" + url.PathEscape(dagRunID)
	if server.PublicURL != "" {
		return strings.TrimRight(server.PublicURL, "/") + page
	}
	if server.Port <= 0 {
		return ""
	}
	scheme := "http"
	if server.TLS != nil && server.TLS.CertFile != "" && server.TLS.KeyFile != "" {
		scheme = "https"
	}
	host := strings.Trim(server.Host, "[]")
	switch host {
	case "", "0.0.0.0":
		host = "127.0.0.1"
	case "::":
		host = "localhost"
	}
	base := strings.TrimRight(server.BasePath, "/")
	return scheme + "://" + net.JoinHostPort(host, strconv.Itoa(server.Port)) + base + page
}
