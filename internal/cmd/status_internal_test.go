// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

package cmd

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// The report is for a terminal; a pipe or a file keeps the tree that
// scripts read, unless asked for the report.
func TestStatusFormat(t *testing.T) {
	t.Parallel()

	tests := []struct {
		format    string
		tty       bool
		recursive bool
		want      string
	}{
		{"", true, false, statusFormatReport},
		{"", false, false, statusFormatTree},
		{"tree", true, false, statusFormatTree},
		{"report", false, false, statusFormatReport},
		// --recursive-output expands the tree.
		{"", true, true, statusFormatTree},
		{"report", true, true, statusFormatReport},
	}
	for _, tt := range tests {
		got, err := statusFormat(tt.format, tt.tty, tt.recursive)
		require.NoError(t, err)
		assert.Equal(t, tt.want, got, "format %q tty %v recursive %v", tt.format, tt.tty, tt.recursive)
	}
	_, err := statusFormat("json", true, false)
	assert.ErrorContains(t, err, "must be report or tree")
}
