//go:build linux

package main

import (
	"os"
	"syscall"
)

// dpkgLocked reports whether apt/dpkg holds its frontend lock. dpkg uses
// fcntl record locks (flock would not see them), so ask F_GETLK. Anything we
// can't check counts as not locked.
func dpkgLocked() bool {
	f, err := os.Open(dpkgLockFile)
	if err != nil {
		return false
	}
	defer f.Close()
	lk := syscall.Flock_t{Type: syscall.F_WRLCK}
	if err := syscall.FcntlFlock(f.Fd(), syscall.F_GETLK, &lk); err != nil {
		return false
	}
	return lk.Type != syscall.F_UNLCK
}
