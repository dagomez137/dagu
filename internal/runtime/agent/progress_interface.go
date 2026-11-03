// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

package agent

import (
	"github.com/dagucloud/dagu/v2/internal/ir"
	"github.com/dagucloud/dagu/v2/internal/runtime"
)

// ProgressReporter is the interface for progress display implementations
type ProgressReporter interface {
	// Start begins the progress display
	Start()

	// Stop stops the progress display
	Stop()

	// UpdateNode updates the progress for a specific node
	UpdateNode(node *ir.Node)

	// UpdateStatus updates the overall DAG status
	UpdateStatus(status *ir.DAGRunStatus)

	// SetDAGRunInfo sets the DAG run ID and parameters
	SetDAGRunInfo(dagRunID, params string)
}

// subRunReporter is a display that also shows the sub-DAG runs a step
// starts in the same process.
type subRunReporter interface {
	SubRunProgress(dagRunID string) ProgressReporter
}

// Ensure implementation satisfies the interface
var (
	_ ProgressReporter = (*SimpleProgressDisplay)(nil)
	_ ProgressReporter = (*RegionProgressDisplay)(nil)
	_ ProgressReporter = (*regionSubRunReporter)(nil)

	_ runtime.BodyRunTap = (*RegionProgressDisplay)(nil)
	_ runtime.BodyRunTap = (*regionSubRunReporter)(nil)
)
