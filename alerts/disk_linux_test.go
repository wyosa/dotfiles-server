package main

import (
	"os"
	"path/filepath"
	"testing"
)

// In a container /etc/hosts is a bind-mounted file and "/" is overlay: the
// disk list shows "/" and real directories, never the file.
func TestListDisksContainer(t *testing.T) {
	dir := t.TempDir()
	file, data := filepath.Join(dir, "f"), filepath.Join(dir, "data")
	if err := os.WriteFile(file, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(data, 0o755); err != nil {
		t.Fatal(err)
	}
	mounts := filepath.Join(dir, "mounts")
	content := "overlay / overlay rw 0 0\n/dev/vdb1 " + file + " ext4 rw 0 0\n/dev/vdb1 " + data + " ext4 rw 0 0\n"
	if err := os.WriteFile(mounts, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
	old := procMounts
	procMounts = mounts
	defer func() { procMounts = old }()

	disks, err := listDisks()
	if err != nil {
		t.Fatal(err)
	}
	if len(disks) != 2 || disks[0].Mount != "/" || disks[1].Mount != data {
		t.Errorf("disks = %+v", disks)
	}
}
