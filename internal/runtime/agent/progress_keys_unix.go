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

// readKeys passes each key pressed on the terminal to key until restore
// stops reading and puts the terminal back as it was. The terminal is
// stdin, or the controlling terminal when stdin is a pipe as with
// --params-stdin. The terminal stops waiting for a whole line and echoing
// it, but keeps its signals, so Ctrl-C still interrupts the run; keys other
// than the ones key acts on are dropped while it reads. It reads nothing
// and returns false when there is no terminal or the run is not its
// foreground job, where changing the mode would stop the process with
// SIGTTOU.
func readKeys(key func(byte)) (restore func(), ok bool) {
	fd, closeTerminal, err := keyTerminal(os.Stdin, "/dev/tty")
	if err != nil {
		return func() {}, false
	}
	if pgrp, err := unix.IoctlGetInt(fd, unix.TIOCGPGRP); err != nil || pgrp != unix.Getpgrp() {
		closeTerminal()
		return func() {}, false
	}
	old, err := unix.IoctlGetTermios(fd, ioctlGetTermios)
	if err != nil {
		closeTerminal()
		return func() {}, false
	}
	stop, wake, err := os.Pipe()
	if err != nil {
		closeTerminal()
		return func() {}, false
	}
	keys := *old
	keys.Lflag &^= unix.ICANON | unix.ECHO
	keys.Cc[unix.VMIN] = 1
	keys.Cc[unix.VTIME] = 0
	if err := unix.IoctlSetTermios(fd, ioctlSetTermios, &keys); err != nil {
		_ = stop.Close()
		_ = wake.Close()
		closeTerminal()
		return func() {}, false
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
		closeTerminal()
	}, true
}

// keyTerminal returns the terminal to read keys from: stdin when it is
// one, or else the terminal at path. closeTerminal closes only the latter.
func keyTerminal(stdin *os.File, path string) (fd int, closeTerminal func(), err error) {
	if _, err := unix.IoctlGetTermios(int(stdin.Fd()), ioctlGetTermios); err == nil {
		return int(stdin.Fd()), func() {}, nil
	}
	fd, err = unix.Open(path, unix.O_RDWR|unix.O_NOCTTY|unix.O_CLOEXEC, 0)
	if err != nil {
		return -1, nil, err
	}
	if _, err := unix.IoctlGetTermios(fd, ioctlGetTermios); err != nil {
		_ = unix.Close(fd)
		return -1, nil, err
	}
	return fd, func() { _ = unix.Close(fd) }, nil
}
