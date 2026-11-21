//go:build linux || darwin

package main

import (
	"errors"
	"os"
	"syscall"
)

// fileOwner returns the uid that owns path.
func fileOwner(path string) (uint32, error) {
	st, err := os.Stat(path)
	if err != nil {
		return 0, err
	}
	sys, ok := st.Sys().(*syscall.Stat_t)
	if !ok {
		return 0, errors.New("cannot read the owner of " + path)
	}
	return sys.Uid, nil
}
