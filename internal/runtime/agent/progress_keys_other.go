// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

//go:build !(linux || darwin || dragonfly || freebsd || netbsd || openbsd)

package agent

// readKeys reads no keys where the terminal mode is not set through termios.
func readKeys(func(byte)) (restore func(), ok bool) {
	return func() {}, false
}
