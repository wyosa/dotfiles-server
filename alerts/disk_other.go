//go:build !linux

package main

import "errors"

// listDisks is only implemented on Linux; the stub keeps the package buildable
// (and editor tooling working) on other systems.
func listDisks() ([]Disk, error) {
	return nil, errors.New("disk usage is only supported on Linux")
}

func diskUsage(path string) (Disk, error) {
	return Disk{}, errors.New("disk usage is only supported on Linux")
}
