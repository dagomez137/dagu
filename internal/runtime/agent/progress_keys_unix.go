// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

//go:build linux || darwin || dragonfly || freebsd || netbsd || openbsd

package agent

import (
	"errors"
	"os"
	"os/signal"
	"syscall"

	"golang.org/x/sys/unix"
)

// readKeys passes each key pressed on the terminal at stdin to key, until
// the returned function stops reading and puts the terminal back as it was.
// The terminal stops waiting for a whole line and echoing it, but keeps its
// signals, so Ctrl-C still interrupts the run; keys other than the ones key
// acts on are dropped while it reads. It does nothing when stdin is not a
// terminal or the run is not its foreground job, where changing the mode
// would stop the process with SIGTTOU.
func readKeys(key func(byte)) (restore func()) {
	fd := int(os.Stdin.Fd())
	if pgrp, err := unix.IoctlGetInt(fd, unix.TIOCGPGRP); err != nil || pgrp != unix.Getpgrp() {
		return func() {}
	}
	old, err := unix.IoctlGetTermios(fd, ioctlGetTermios)
	if err != nil {
		return func() {}
	}
	stop, wake, err := os.Pipe()
	if err != nil {
		return func() {}
	}
	keys := *old
	keys.Lflag &^= unix.ICANON | unix.ECHO
	keys.Cc[unix.VMIN] = 1
	keys.Cc[unix.VTIME] = 0
	if err := unix.IoctlSetTermios(fd, ioctlSetTermios, &keys); err != nil {
		_ = stop.Close()
		_ = wake.Close()
		return func() {}
	}

	done := make(chan struct{})
	go func() {
		defer close(done)
		stopFd := int(stop.Fd())
		buf := make([]byte, 16)
		for {
			// select rather than poll: macOS poll does not take a terminal.
			var set unix.FdSet
			set.Set(fd)
			set.Set(stopFd)
			if _, err := unix.Select(max(fd, stopFd)+1, &set, nil, nil, nil); err != nil {
				if errors.Is(err, unix.EINTR) {
					continue
				}
				return
			}
			if set.IsSet(stopFd) {
				return
			}
			n, err := unix.Read(fd, buf)
			if errors.Is(err, unix.EINTR) || errors.Is(err, unix.EAGAIN) {
				continue
			}
			if err != nil || n == 0 {
				return
			}
			for _, b := range buf[:n] {
				key(b)
			}
		}
	}()

	return func() {
		_ = wake.Close()
		<-done
		_ = stop.Close()
		// Moved to the background since, the process would stop on the
		// restore; ignoring SIGTTOU lets it through.
		signal.Ignore(syscall.SIGTTOU)
		_ = unix.IoctlSetTermios(fd, ioctlSetTermios, old)
		signal.Reset(syscall.SIGTTOU)
	}
}
