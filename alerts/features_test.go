package main

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// Disk levels: once per level on the way up, one resolved message.
func TestDiskEscalation(t *testing.T) {
	const thr = 90
	big := uint64(100 << 30)
	disk := func(pct int, free uint64) Disk {
		return Disk{Mount: "/data", UsedPct: pct, Avail: free, Total: big}
	}
	st := newAlertState()
	step := func(dk Disk) (string, string) {
		out := diskCheck([]Disk{dk}, thr, st.active)
		alerts, resolved, next := diffState(st, []checkResult{{prefix: "disk:", problems: out.problems, resolved: out.resolved}})
		st = next
		return strings.Join(alertItems(alerts, nil), "|"), strings.Join(alertItems(nil, resolved), "|")
	}
	if a, _ := step(disk(91, 9<<30)); !strings.Contains(a, "Disk is almost full") {
		t.Fatalf("91%%: %q", a)
	}
	if a, _ := step(disk(92, 8<<30)); a != "" {
		t.Errorf("same level repeated: %q", a)
	}
	if a, _ := step(disk(96, 4<<30)); !strings.Contains(a, "Disk is nearly full") {
		t.Errorf("96%%: %q", a)
	}
	if a, _ := step(disk(94, 6<<30)); a != "" {
		t.Errorf("going down must not alert: %q", a)
	}
	if a, _ := step(disk(97, 3<<30)); a != "" {
		t.Errorf("level 2 again must not alert: %q", a)
	}
	if a, _ := step(disk(97, 900<<20)); !strings.Contains(a, "✗ <b>Disk is full</b>") {
		t.Errorf("under 1 GiB free on a big disk: %q", a)
	}
	if a, r := step(disk(86, 14<<30)); a != "" || r != "" {
		t.Errorf("hysteresis zone: %q %q", a, r)
	}
	if _, r := step(disk(84, 16<<30)); !strings.Contains(r, "Disk space is OK again") || strings.Count(r, "✓") != 1 {
		t.Errorf("resolved: %q", r)
	}

	// A jump straight to 99% sends only the highest level.
	st = newAlertState()
	if a, _ := step(disk(99, 1<<30)); strings.Count(a, "<b>") != 1 || !strings.Contains(a, "Disk is full") {
		t.Errorf("jump: %q", a)
	}
	// Small filesystems are not "full" just because < 1 GiB is free.
	if l := diskLevel(50, 500<<20, 2<<30, thr); l != 0 {
		t.Errorf("small fs level = %d", l)
	}
}

func TestInodeAlerts(t *testing.T) {
	st := newAlertState()
	disks := []Disk{{Mount: "/var", Files: 1000, Ffree: 80}, {Mount: "/btrfs", Files: 0}}
	out := inodeCheck(disks, 90, st.active)
	if len(out.problems) != 1 || !strings.Contains(out.problems[0].Alert, "Disk is running out of inodes</b>\n<code>/var · 92% inodes used</code>") {
		t.Fatalf("inodes: %+v", out.problems)
	}
	alerts, _, st := diffState(st, []checkResult{{prefix: "inodes:", problems: out.problems, resolved: out.resolved}})
	if len(alerts) != 1 {
		t.Fatal("no alert")
	}
	out = inodeCheck([]Disk{{Mount: "/var", Files: 1000, Ffree: 500}}, 90, st.active)
	_, resolved, _ := diffState(st, []checkResult{{prefix: "inodes:", problems: out.problems, resolved: out.resolved}})
	if len(resolved) != 1 || !strings.Contains(resolved[0].Resolved, "Inodes are OK again") {
		t.Errorf("resolved: %+v", resolved)
	}
}

func TestParseOOM(t *testing.T) {
	cases := map[string]oomKill{
		"Out of memory: Killed process 1234 (nginx) total-vm:2000kB, anon-rss:1319424kB, file-rss:0kB, shmem-rss:0kB, UID:33": {Name: "nginx", PID: "1234", RSS: 1319424 * 1024},
		"Memory cgroup out of memory: Killed process 77 (php-fpm: pool www) total-vm:1kB, anon-rss:2048kB":                    {Name: "php-fpm: pool www", PID: "77", RSS: 2 << 20},
	}
	for line, want := range cases {
		k, ok := parseOOM(journalEntry{Message: []byte(`"` + line + `"`)})
		if !ok || k != want {
			t.Errorf("%s:\n got %+v", line, k)
		}
	}
	k, ok := parseOOM(journalEntry{Ident: "systemd-oomd", Message: []byte(`"Killed /system.slice/worker.service due to memory pressure for /system.slice being 72.38% > 50.00% for > 20s with reclaim activity"`)})
	if !ok || k.Name != "worker.service" {
		t.Errorf("oomd: %+v %v", k, ok)
	}
	if _, ok := parseOOM(journalEntry{Message: []byte(`"eth0: link up"`)}); ok {
		t.Error("matched a normal kernel line")
	}
	if got := oomText([]oomKill{{Name: "nginx", PID: "1234", RSS: 1288 << 20}}); got != "▲ <b>Out of memory — a process was killed</b>\n<code>nginx (pid 1234) · 1.3G</code>" {
		t.Errorf("one: %q", got)
	}
	var many []oomKill
	for i := 0; i < 8; i++ {
		many = append(many, oomKill{Name: "p", PID: "1"})
	}
	if got := oomText(many); !strings.Contains(got, "8 processes killed") || !strings.HasSuffix(got, "<code>+3 more</code>") {
		t.Errorf("many: %q", got)
	}
}

// Kills within the window go out as one message; on failure they are queued.
func TestOOMBatching(t *testing.T) {
	old := oomWindow
	oomWindow = 20 * time.Millisecond
	defer func() { oomWindow = old }()
	d, f := newTestDaemon(t, &Config{ChatID: 42})
	var b oomBatch
	done := make(chan struct{})
	flush := func() {
		if kills := b.take(); len(kills) > 0 {
			d.sendOrQueue(context.Background(), oomText(kills))
		}
		close(done)
	}
	b.add(oomKill{Name: "a", PID: "1"}, flush)
	b.add(oomKill{Name: "b", PID: "2"}, flush)
	<-done
	if s := f.calls("sendMessage"); len(s) != 1 || !strings.Contains(s[0]["text"].(string), "2 processes killed") {
		t.Errorf("batch: %v", s)
	}
	f.handler = func(int, string) (int, string) {
		return 400, `{"ok":false,"error_code":400,"description":"Bad Request"}`
	}
	d.sendOrQueue(context.Background(), oomText([]oomKill{{Name: "c"}}))
	if q := loadStore(d.cfg.StateDir).st.PendingAlerts; len(q) != 1 {
		t.Errorf("failed OOM alert not queued: %v", q)
	}
}

func TestRebootWarnings(t *testing.T) {
	d, f := newTestDaemon(t, &Config{ChatID: 42, ActionsAllowed: true})
	old := dpkgLockFile
	dpkgLockFile = filepath.Join(t.TempDir(), "missing")
	defer func() { dpkgLockFile = old }()
	stubUnitProps(t, map[string]string{"ActiveState": "activating"})
	d.handleUpdate(context.Background(), privateMsg("/reboot", 42))
	text := f.calls("sendMessage")[0]["text"].(string)
	for _, want := range []string{"Reboot srv?</b>\nOffline for a minute or two.\n▲ A backup is running right now\n▲ Updates are being installed\n<i>rebooting now may break them</i>"} {
		if !strings.Contains(text, want) {
			t.Errorf("confirm:\n%s", text)
		}
	}
	if kb := keyboardData(t, f.calls("sendMessage")[0]); len(kb) != 2 {
		t.Error("the reboot must stay possible")
	}
	stubUnitProps(t, map[string]string{"ActiveState": "inactive"})
	if w := d.rebootWarnings(context.Background()); w != "" {
		t.Errorf("idle server warned: %q", w)
	}
	// An unlocked lock file is not "held".
	free := filepath.Join(t.TempDir(), "lock-frontend")
	if err := os.WriteFile(free, nil, 0o640); err != nil {
		t.Fatal(err)
	}
	dpkgLockFile = free
	if dpkgLocked() {
		t.Error("free lock reported as held")
	}
}

func TestStartupMessage(t *testing.T) {
	last := time.Unix(1_700_000_000, 0)
	now := last.Add(20 * time.Minute)
	cases := []struct {
		prev alive
		boot string
		up   time.Duration
		want string
	}{
		{alive{}, "b1", time.Hour, "● <b>Monitoring is on</b>"},
		{alive{Boot: "b1", Last: last.Unix()}, "b1", time.Hour, "● <b>Monitoring is on</b>"},
		{alive{Boot: "b1", Last: last.Unix(), Stop: last.Unix() + 30}, "b2", 18 * time.Minute, "● <b>Server is back online</b>\n<code>down 1 min · rebooted</code>"},
		{alive{Boot: "b1", Last: last.Unix()}, "b2", 8 * time.Minute, "▲ <b>Server restarted unexpectedly</b>\n<code>down ~12 min · power loss or crash</code>"},
		{alive{Boot: "b1", Last: last.Add(-26 * time.Hour).Unix()}, "b2", 8 * time.Minute, "▲ <b>Server restarted unexpectedly</b>\n<code>down ~1 d 2 h · power loss or crash</code>"},
	}
	for i, c := range cases {
		if got := startupMessage(c.prev, c.boot, now, c.up); got != c.want {
			t.Errorf("%d: %q", i, got)
		}
	}
}

// The heartbeat and clean stop persist; a start resets the stop time.
func TestHeartbeatAndCleanStop(t *testing.T) {
	dir := t.TempDir()
	boot := filepath.Join(dir, "boot_id")
	if err := os.WriteFile(boot, []byte("b1\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	old := bootIDFile
	bootIDFile = boot
	defer func() { bootIDFile = old }()
	d, f := newTestDaemon(t, &Config{ChatID: 42, StateDir: dir})
	d.heartbeat(time.Unix(100, 0))
	d.markCleanStop(time.Unix(130, 0))
	if a := loadStore(dir).st.Alive; a.Boot != "b1" || a.Last != 100 || a.Stop != 130 {
		t.Fatalf("alive = %+v", a)
	}
	d.sendStartup(context.Background()) // same boot: plain start
	if s := f.calls("sendMessage"); len(s) != 1 || !strings.Contains(s[0]["text"].(string), "Monitoring is on") {
		t.Errorf("startup: %v", s)
	}
	if a := loadStore(dir).st.Alive; a.Stop != 0 || a.Last == 100 {
		t.Errorf("start must reset the stop time: %+v", a)
	}
}

func TestSSHPosture(t *testing.T) {
	keys := "port 22\npasswordauthentication no\nkbdinteractiveauthentication no\npubkeyauthentication yes\n"
	if got := parseSSHPosture(keys); got != "keys only" {
		t.Errorf("keys: %q", got)
	}
	for _, out := range []string{"passwordauthentication yes\n", "passwordauthentication no\nkbdinteractiveauthentication yes\n"} {
		if got := parseSSHPosture(out); got != "passwords allowed ▲" {
			t.Errorf("%q: %q", out, got)
		}
	}
	text := renderStatus(statusInfo{CPUs: 2, Load: [3]string{"0.1", "0.1", "0.1"}, SSH: "keys only"}, plainFmt, 90)
	if !strings.Contains(text, "\nssh      keys only") {
		t.Errorf("status:\n%s", text)
	}
	if text := renderStatus(statusInfo{CPUs: 2}, plainFmt, 90); strings.Contains(text, "ssh") {
		t.Error("ssh row without data")
	}
}

func TestOOMConfig(t *testing.T) {
	on, err := loadConfigFrom("/nonexistent", envFrom(map[string]string{}))
	off, err2 := loadConfigFrom("/nonexistent", envFrom(map[string]string{"ALERT_OOM": "0"}))
	if err != nil || err2 != nil || !on.OOM || off.OOM {
		t.Errorf("ALERT_OOM: default %v, 0 → %v (%v %v)", on.OOM, off.OOM, err, err2)
	}
}
