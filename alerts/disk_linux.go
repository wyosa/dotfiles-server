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
	var entries []mountEntry
	for _, e := range parseMounts(string(data)) {
		if realFS[e.FSType] {
			if st, err := os.Stat(e.Mount); err == nil && !st.IsDir() {
				continue // a bind-mounted file: /etc/hosts in a container
			}
		}
		entries = append(entries, e)
	}
	var disks []Disk
	var pools map[string][2]uint64
	poolsRead := false
	for _, m := range realMounts(entries) {
		if m.FSType == "zfs" {
			if !poolsRead {
				pools, poolsRead = zpoolUsage(), true
			}
			if u, ok := pools[m.Device]; ok { // pool-wide, not one dataset's view
				avail := u[0] - u[1]
				disks = append(disks, Disk{Mount: m.Mount, Device: m.Device, Total: u[0], Used: u[1], Avail: avail, UsedPct: usedPercent(u[1], avail)})
				continue
			}
		}
		if d, err := diskUsage(m.Mount); err == nil {
			d.Device = m.Device
			disks = append(disks, d)
		}
	}
	if !hasMount(disks, "/") {
		// "/" is overlay in a container: not a real filesystem, but the disk
		// the server lives on.
		if root, err := diskUsage("/"); err == nil {
			root.Device = "/"
			disks = append([]Disk{root}, disks...)
		}
	}
	return disks, nil
}

func hasMount(disks []Disk, mount string) bool {
	for _, d := range disks {
		if d.Mount == mount {
			return true
		}
	}
	return false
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
	return Disk{Mount: path, Total: total, Used: used, Avail: avail, UsedPct: usedPercent(used, avail),
		Files: uint64(st.Files), Ffree: uint64(st.Ffree)}, nil
}
