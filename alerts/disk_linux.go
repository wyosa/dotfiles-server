//go:build linux

package main

import (
	"errors"
	"os"
	"syscall"
)

// listDisks returns usage of real filesystems from /proc/self/mounts.
func listDisks() ([]Disk, error) {
	data, err := os.ReadFile(procMounts)
	if err != nil {
		return nil, err
	}
	var disks []Disk
	for _, m := range realMounts(parseMounts(string(data))) {
		if d, err := diskUsage(m.Mount); err == nil {
			d.Device = m.Device
			disks = append(disks, d)
		}
	}
	return disks, nil
}

// diskUsage returns the usage of the filesystem containing path.
func diskUsage(path string) (Disk, error) {
	var st syscall.Statfs_t
	if err := syscall.Statfs(path, &st); err != nil {
		return Disk{}, err
	}
	bsize := uint64(st.Frsize)
	if bsize == 0 {
		bsize = uint64(st.Bsize)
	}
	total := uint64(st.Blocks) * bsize
	free := uint64(st.Bfree) * bsize
	avail := uint64(st.Bavail) * bsize
	used := total - free
	if total == 0 || used+avail == 0 {
		return Disk{}, errors.New(path + ": empty filesystem")
	}
	return Disk{Mount: path, Total: total, Avail: avail, UsedPct: usedPercent(used, avail)}, nil
}
