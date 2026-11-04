// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

//go:build linux || darwin || dragonfly || freebsd || netbsd || openbsd

package agent

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/creack/pty"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"golang.org/x/sys/unix"
)

// With stdin a pipe, as for --params-stdin, keys come from the terminal at
// path; closeTerminal closes that one and leaves stdin open.
func TestKeyTerminal(t *testing.T) {
	t.Parallel()

	ptm, pts, err := pty.Open()
	if err != nil {
		t.Skipf("no pseudo-terminal: %v", err)
	}
	t.Cleanup(func() { _ = ptm.Close(); _ = pts.Close() })
	r, w, err := os.Pipe()
	require.NoError(t, err)
	t.Cleanup(func() { _ = r.Close(); _ = w.Close() })
	missing := filepath.Join(t.TempDir(), "tty")

	fd, closeTerminal, err := keyTerminal(pts, missing)
	require.NoError(t, err)
	assert.Equal(t, int(pts.Fd()), fd)
	closeTerminal()
	_, err = unix.IoctlGetTermios(int(pts.Fd()), ioctlGetTermios)
	assert.NoError(t, err, "stdin stays open")

	fd, closeTerminal, err = keyTerminal(r, pts.Name())
	require.NoError(t, err)
	assert.NotEqual(t, int(r.Fd()), fd)
	_, err = unix.IoctlGetTermios(fd, ioctlGetTermios)
	require.NoError(t, err)
	closeTerminal()
	_, err = unix.FcntlInt(uintptr(fd), unix.F_GETFD, 0)
	assert.ErrorIs(t, err, unix.EBADF)

	_, _, err = keyTerminal(r, missing)
	assert.Error(t, err)
	_, _, err = keyTerminal(r, os.DevNull)
	assert.Error(t, err)
}
