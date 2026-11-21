//go:build !linux

package main

func dpkgLocked() bool { return false }
