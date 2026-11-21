package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestReadBackupStamp(t *testing.T) {
	dir := t.TempDir()
	if _, ok, err := readBackupStamp(filepath.Join(dir, "none")); ok || err != nil {
		t.Errorf("missing stamp: ok %v, err %v", ok, err)
	}

	stamp := filepath.Join(dir, "last-success")
	if err := os.WriteFile(stamp, []byte("1700000000\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if last, ok, err := readBackupStamp(stamp); err != nil || !ok || last.Unix() != 1_700_000_000 {
		t.Errorf("content: %v %v %v", last, ok, err)
	}

	mtime := time.Unix(1_600_000_000, 0)
	if err := os.WriteFile(stamp, []byte("garbage"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(stamp, mtime, mtime); err != nil {
		t.Fatal(err)
	}
	if last, ok, err := readBackupStamp(stamp); err != nil || !ok || !last.Equal(mtime) {
		t.Errorf("mtime fallback: %v %v %v", last, ok, err)
	}
}

func TestBackupAgeCheck(t *testing.T) {
	now := time.Unix(1_700_000_000, 0)
	fresh := backupAgeCheck(now.Add(-20*time.Hour), now, 26*time.Hour)
	if len(fresh.problems) != 0 {
		t.Errorf("20h old must be fine: %+v", fresh.problems)
	}
	if r := fresh.resolved[backupOverdueKey]; !strings.Contains(r, "on time again") || !strings.Contains(r, "20h 0m ago") {
		t.Errorf("resolved = %q", r)
	}

	late := backupAgeCheck(now.Add(-50*time.Hour), now, 26*time.Hour)
	if len(late.problems) != 1 || late.problems[0].Key != backupOverdueKey {
		t.Fatalf("50h old must be overdue: %+v", late.problems)
	}
	if a := late.problems[0].Alert; !strings.Contains(a, "Backup is overdue") || !strings.Contains(a, "last success 2d 2h ago") || !strings.Contains(a, "/backup") {
		t.Errorf("alert = %q", a)
	}

	// A stamp from the future (clock moved back) is not overdue.
	if future := backupAgeCheck(now.Add(time.Hour), now, 26*time.Hour); len(future.problems) != 0 {
		t.Error("future stamp must not alert")
	}
}

func TestBackupAgeLine(t *testing.T) {
	now := time.Unix(1_700_000_000, 0)
	if l := backupAgeLine(now.Add(-3*time.Hour), now, 26*time.Hour); l != "<i>last success 3h 0m ago</i>" {
		t.Errorf("fresh = %q", l)
	}
	if l := backupAgeLine(now.Add(-30*time.Hour), now, 26*time.Hour); l != "▲ last success 1d 6h ago · overdue" {
		t.Errorf("overdue = %q", l)
	}
	if l := backupAgeLine(now.Add(-30*time.Hour), now, 0); l != "<i>last success 1d 6h ago</i>" {
		t.Errorf("check off = %q", l)
	}
}

func TestAlertItemsSkipsSilent(t *testing.T) {
	items := alertItems([]Problem{{Alert: "A"}}, []Problem{{Resolved: ""}, {Resolved: "R"}})
	if strings.Join(items, "|") != "A|R" {
		t.Errorf("items = %q", items)
	}
	if len(alertItems(nil, []Problem{{Key: dotfilesKey}})) != 0 {
		t.Error("a silent resolve must not produce a message")
	}
}
