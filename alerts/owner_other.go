//go:build !linux && !darwin

package main

import "errors"

func fileOwner(path string) (uint32, error) {
	return 0, errors.New("file owners are not supported on this platform")
}
