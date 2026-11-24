package main

import (
	"context"
	"fmt"
	"math"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// Tests for the review fixes, numbered like the review items.

func groupMsg(text string, user int64) Update {
	return Update{Message: &Message{MessageID: 7, Date: time.Now().Unix(), Chat: Chat{ID: -100500, Type: "supergroup"}, From: &User{ID: user}, Text: text}}
}

func groupCallback(msg int64, data string, user int64) Update {
	return Update{CallbackQuery: &CallbackQuery{ID: "cb", From: User{ID: user}, Data: data,
		Message: &Message{MessageID: msg, Chat: Chat{ID: -100500, Type: "supergroup"}}}}
}

// 1: commands for other bots and unknown commands are left alone.
func TestCommandsForOthersIgnored(t *testing.T) {
	d, f := newTestDaemon(t, &Config{ChatID: 42})
	ctx := context.Background()
	for _, text := range []string{"/status@other_bot", "/weather", "/unknown@test_bot", "hello"} {
		d.handleUpdate(ctx, privateMsg(text, 42))
	}
	if m := f.methods(); len(m) != 0 {
		t.Fatalf("ignored commands caused %v", m)
	}
	d.handleUpdate(ctx, privateMsg("/status@Test_Bot", 42))
	if m := f.methods(); strings.Join(m, ",") != "deleteMessage,sendMessage" {
		t.Errorf("our command (case-insensitive) = %v", m)
	}
}

// 2: only services can be restarted, and only if loaded and startable.
func TestRestartPrecheck(t *testing.T) {
	d, f := newTestDaemon(t, &Config{ChatID: 42, ActionsAllowed: true})
	ctx := context.Background()
	notice := func(text string) string {
		f.reset()
		d.handleUpdate(ctx, privateMsg(text, 42))
		s := f.calls("sendMessage")
		if len(s) != 1 {
			t.Fatalf("%s: %v", text, f.methods())
		}
		return s[0]["text"].(string)
	}
	if got := notice("/restart poweroff.target"); !strings.Contains(got, "Only services can be restarted") {
		t.Errorf("target: %q", got)
	}
	stubUnitProps(t, map[string]string{"LoadState": "loaded", "ActiveState": "active", "RefuseManualStart": "yes"})
	if got := notice("/restart dbus"); !strings.Contains(got, "can&#39;t be started by hand") {
		t.Errorf("refuse manual start: %q", got)
	}
	stubUnitProps(t, map[string]string{"LoadState": "not-found"})
	if got := notice("/restart nope"); !strings.Contains(got, "No such service: nope.service") {
		t.Errorf("not found: %q", got)
	}
	stubUnitProps(t, map[string]string{"LoadState": "loaded", "ActiveState": "inactive", "RefuseManualStart": "no"})
	if got := notice("/restart nginx"); !strings.Contains(got, "Restart nginx.service?</b>\nwill start it (not running now)") {
		t.Errorf("inactive: %q", got)
	}
}

// 3: in a group with TG_ADMINS only the admins get answers at all.
func TestGroupAdminsOnly(t *testing.T) {
	d, f := newTestDaemon(t, &Config{ChatID: -100500, Admins: []int64{7}, ActionsAllowed: true})
	ctx := context.Background()
	for _, data := range []string{"v:svc", "v:svc/u:ssh.service/logs", "x", "a:rb"} {
		f.reset()
		d.handleUpdate(ctx, groupCallback(5, data, 99))
		if a := f.calls("answerCallbackQuery"); len(a) != 1 || a[0]["show_alert"] != true || len(f.methods()) != 1 {
			t.Errorf("non-admin %s: %v", data, f.methods())
		}
	}
	f.reset()
	for _, text := range []string{"/start", "/status", "/logs ssh", "/reboot"} {
		d.handleUpdate(ctx, groupMsg(text, 99))
	}
	if m := f.methods(); len(m) != 0 {
		t.Errorf("typed commands by a non-admin: %v", m)
	}
	f.reset()
	d.handleUpdate(ctx, groupCallback(5, "v:svc", 7))
	if len(f.calls("editMessageText")) != 1 {
		t.Errorf("admin view: %v", f.methods())
	}
	f.reset()
	d.handleUpdate(ctx, groupCallback(5, "x", 7))
	if len(f.calls("deleteMessage")) != 1 {
		t.Error("admin could not close")
	}
}

// 3b: a group without TG_ADMINS may look, but logs and closing messages
// need an admin.
func TestGroupLogsAdminOnly(t *testing.T) {
	d, f := newTestDaemon(t, &Config{ChatID: -100500})
	ctx := context.Background()
	d.handleUpdate(ctx, groupCallback(5, "v:svc/u:ssh.service/logs", 99))
	if a := f.calls("answerCallbackQuery"); len(a) != 1 || a[0]["show_alert"] != true || len(f.calls("editMessageText")) != 0 {
		t.Errorf("non-admin logs: %v", f.methods())
	}
	f.reset()
	d.handleUpdate(ctx, groupCallback(5, "v:svc/u:ssh.service", 99))
	if kb := keyboardData(t, f.calls("editMessageText")[0]); has(kb, "v:svc/u:ssh.service/logs") {
		t.Errorf("non-admin sees the Logs button: %v", kb)
	}
	f.reset()
	d.handleUpdate(ctx, groupCallback(5, "x", 99))
	if len(f.calls("deleteMessage")) != 0 {
		t.Error("non-admin closed a message")
	}
	f.reset()
	d.handleUpdate(ctx, groupMsg("/logs@other_bot ssh", 99)) // another bot: ignored
	d.handleUpdate(ctx, groupMsg("/logs ssh", 99))
	if s := f.calls("sendMessage"); len(s) != 1 || !strings.Contains(s[0]["text"].(string), "Only admins") {
		t.Errorf("typed /logs by non-admin: %v", s)
	}
}

// 4: slow views are answered before rendering; handlers give up on long 429s.
func TestSlowViewsAnsweredFirst(t *testing.T) {
	d, f := newTestDaemon(t, &Config{ChatID: 42})
	d.handleUpdate(context.Background(), callbackOn(5, "v:updates", 42))
	if m := f.methods(); len(m) < 2 || m[0] != "answerCallbackQuery" {
		t.Errorf("calls = %v", m)
	}
	tg := &Telegram{retryDelay: time.Second, maxWait: handlerMaxWait}
	if _, ok := tg.retryDelayFor(&APIError{Code: 429, RetryAfter: 30}, 0); ok {
		t.Error("handlers must not wait 30 s")
	}
	if wait, ok := tg.retryDelayFor(&APIError{Code: 429, RetryAfter: 3}, 0); !ok || wait != 3*time.Second {
		t.Error("short waits are fine")
	}
}

// 5: only 400/403 are final.
func TestOnlyFinalErrorsDropMessages(t *testing.T) {
	d, f := newTestDaemon(t, &Config{ChatID: 42})
	now := time.Now()
	d.store.track(tracked{Chat: 42, ID: 5, Kind: kindTemp, Deadline: now.Unix() - 1})
	f.handler = func(int, string) (int, string) {
		return 502, `{"ok":false,"error_code":502,"description":"Bad Gateway"}`
	}
	d.ttlTick(context.Background(), now)
	if _, ok := d.store.get(42, 5); !ok {
		t.Error("5xx must be retried")
	}
	d.store.setPanel(42, panelState{ID: 9, Path: "top", ChatType: "private", Reset: now.Unix() - 1})
	d.ttlTick(context.Background(), now)
	if p, _ := d.store.panel(42); p.Reset == 0 || p.Path != "top" {
		t.Errorf("panel reset marked done after a 5xx: %+v", p)
	}
	f.handler = func(int, string) (int, string) {
		return 403, `{"ok":false,"error_code":403,"description":"Forbidden: bot was kicked"}`
	}
	d.ttlTick(context.Background(), now)
	if _, ok := d.store.get(42, 5); ok {
		t.Error("403 is final")
	}

	// Closing a message that is already gone: untrack quietly.
	f.handler = func(int, string) (int, string) {
		return 400, `{"ok":false,"error_code":400,"description":"Bad Request: message to delete not found"}`
	}
	d.store.track(tracked{Chat: 42, ID: 6, Kind: kindResult, Deadline: now.Unix() + 100})
	f.reset()
	d.handleUpdate(context.Background(), callbackOn(6, "x", 42))
	if a := f.calls("answerCallbackQuery"); len(a) != 1 || a[0]["text"] != nil {
		t.Errorf("gone message: %v", a)
	}
	if _, ok := d.store.get(42, 6); ok {
		t.Error("still tracked")
	}
}

// 6: with MESSAGE_TTL=0 kept entries are forgotten after 48 h.
func TestKeptEntriesPruned(t *testing.T) {
	s := loadStore("")
	now := time.Now()
	s.track(tracked{Chat: 1, ID: 1, Kind: kindTemp, Path: "status", Sent: now.Add(-49 * time.Hour).Unix()})
	s.track(tracked{Chat: 1, ID: 2, Kind: kindTemp, Path: "status"})
	s.prune(now, keptFor)
	if _, ok := s.get(1, 1); ok {
		t.Error("old kept entry not pruned")
	}
	if _, ok := s.get(1, 2); !ok {
		t.Error("recent entry pruned")
	}
}

// 7: only the backlog after a start is filtered by age.
func TestAgeFilterOnlyForBacklog(t *testing.T) {
	d, f := newTestDaemon(t, &Config{ChatID: 42})
	old := privateMsg("/status", 42)
	old.Message.Date = time.Now().Add(-time.Hour).Unix() // e.g. our clock is ahead
	d.handleUpdate(context.Background(), old)
	if len(f.calls("sendMessage")) != 1 {
		t.Error("live command dropped by the age filter")
	}
	f.reset()
	old.backlog = true
	d.handleUpdate(context.Background(), old)
	if len(f.methods()) != 0 {
		t.Error("stale backlog command handled")
	}
}

// 9: a confirmation outlives a short MESSAGE_TTL.
func TestConfirmOutlivesShortTTL(t *testing.T) {
	d, _ := newTestDaemon(t, &Config{ChatID: 42, ActionsAllowed: true, MessageTTL: 20 * time.Second})
	ctx := context.Background()
	panel := openTestPanel(t, d)
	d.handleUpdate(ctx, callbackOn(panel, "a:rb", 42))
	if p, _ := d.store.panel(42); p.Reset < time.Now().Add(confirmTTL-5*time.Second).Unix() {
		t.Errorf("panel resets before the confirmation expires: %+v", p)
	}
	d.handleUpdate(ctx, privateMsg("/reboot", 42))
	for _, m := range d.store.st.Messages {
		if m.Kind == kindTemp && m.Path == "" && m.Deadline < time.Now().Add(confirmTTL-5*time.Second).Unix() {
			t.Errorf("typed confirmation deleted too early: %+v", m)
		}
	}
}

// 10: one backup watcher, persisted and resumed.
func TestBackupWatchSingleAndResumed(t *testing.T) {
	oldPoll, oldMax := backupPoll, backupWatchMax
	backupPoll, backupWatchMax = 5*time.Millisecond, 30*time.Millisecond
	defer func() { backupPoll, backupWatchMax = oldPoll, oldMax }()

	d, f := newTestDaemon(t, &Config{ChatID: 42})
	if !d.beginBackupWatch(backupWatch{Since: time.Now().Unix()}) || d.beginBackupWatch(backupWatch{}) {
		t.Fatal("only one watcher at a time")
	}
	if w := loadStore(d.cfg.StateDir).st.BackupWatch; w == nil {
		t.Fatal("watch not persisted")
	}

	// A new daemon resumes it and reports.
	d2, f2 := newTestDaemon(t, &Config{ChatID: 42, StateDir: d.cfg.StateDir})
	d2.resumeBackupWatch(context.Background())
	d2.tasks.Wait()
	if s := f2.calls("sendMessage"); len(s) != 1 || !strings.Contains(s[0]["text"].(string), "Backup") {
		t.Errorf("resumed watcher result: %v", s)
	}
	if loadStore(d.cfg.StateDir).st.BackupWatch != nil {
		t.Error("finished watch still persisted")
	}
	_ = f
}

// 11: a tap during the reset edit wins.
func TestPanelResetRace(t *testing.T) {
	d, f := newTestDaemon(t, &Config{ChatID: 42})
	now := time.Now()
	d.store.setPanel(42, panelState{ID: 9, Path: "top", ChatType: "private", Reset: now.Unix() - 1, Version: 3})
	edits := 0
	f.handler = func(n int, method string) (int, string) {
		if method == "editMessageText" {
			edits++
			if edits == 1 { // the user taps Status while the reset edit is in flight
				p, _ := d.store.panel(42)
				p.Path, p.Version = "status", p.Version+1
				d.store.setPanel(42, p)
			}
		}
		return 200, `{"ok":true,"result":true}`
	}
	d.ttlTick(context.Background(), now)
	if p, _ := d.store.panel(42); p.Path != "status" || edits != 2 {
		t.Errorf("panel = %+v after %d edits", p, edits)
	}
}

// 12: an update that doesn't decode is skipped, not fatal.
func TestBadUpdateSkipped(t *testing.T) {
	f := &fakeAPI{handler: func(int, string) (int, string) {
		return 200, `{"ok":true,"result":[{"update_id":5,"message":"oops"},{"update_id":6,"message":{"message_id":1,"date":1,"chat":{"id":42,"type":"private"},"text":"/status"}}]}`
	}}
	tg, _ := newTestClient(t, f)
	ups, err := tg.GetUpdates(context.Background(), 0, 0, nil)
	if err != nil || len(ups) != 2 || ups[0].UpdateID != 5 || ups[0].Message != nil || ups[1].Message == nil {
		t.Errorf("updates = %+v, %v", ups, err)
	}
}

// 13: snapshots are listed without taking the repository lock.
func TestBackupSnapshotsNoLock(t *testing.T) {
	dir := t.TempDir()
	argsFile := filepath.Join(dir, "args")
	script := filepath.Join(dir, "server-backup")
	if err := os.WriteFile(script, []byte("#!/bin/sh\necho \"$@\" > "+argsFile+"\necho '[]'\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	old := backupBin
	backupBin = script
	defer func() { backupBin = old }()
	d, _ := newTestDaemon(t, &Config{ChatID: 42})
	d.render(context.Background(), "backup", rootPath, viewer{chat: privateChat, user: 42})
	if data, _ := os.ReadFile(argsFile); strings.TrimSpace(string(data)) != "snapshots --json --no-lock" {
		t.Errorf("args = %q", data)
	}
}

// 14, 16: running containers only; crash loops by RestartCount.
func TestDockerCheck(t *testing.T) {
	tracks := map[string]restartTrack{}
	active := map[string]Problem{}
	run := func(states ...containerState) checkOutput { return dockerCheck(states, tracks, active) }
	keys := func(out checkOutput) string {
		var k []string
		for _, p := range out.problems {
			k = append(k, p.Key)
		}
		return strings.Join(k, ",")
	}

	out := run(containerState{Name: "web", Running: true, Health: "unhealthy", Restarts: 2},
		containerState{Name: "old", Running: false, Health: "unhealthy"})
	if keys(out) != "docker:unhealthy:web" {
		t.Fatalf("first check (baseline restarts, stopped ignored): %q", keys(out))
	}
	out = run(containerState{Name: "web", Running: true, Health: "healthy", Restarts: 3})
	if keys(out) != "docker:restarting:web" {
		t.Fatalf("restart count grew: %q", keys(out))
	}
	active["docker:restarting:web"] = out.problems[0]
	for i := 0; i < restartingGrace-1; i++ {
		if keys(run(containerState{Name: "web", Running: true, Restarts: 3})) != "docker:restarting:web" {
			t.Fatalf("resolved too early at %d", i)
		}
	}
	if keys(run(containerState{Name: "web", Running: true, Restarts: 3})) != "" {
		t.Error("quiet and running: resolved")
	}
	out = run(containerState{Name: "web", Running: false, Restarts: 3})
	if !strings.Contains(out.resolved["docker:restarting:web"], "Container stopped") {
		t.Errorf("stopped: %v", out.resolved)
	}
	out = run()
	if !strings.Contains(out.resolved["docker:restarting:web"], "Container stopped") || len(tracks) != 0 {
		t.Errorf("removed: %v %v", out.resolved, tracks)
	}
	cs := parseContainerStates("/web\trunning\tunhealthy\t4\n/db\texited\t\t0\n")
	if len(cs) != 2 || cs[0].Name != "web" || !cs[0].Running || cs[0].Health != "unhealthy" || cs[0].Restarts != 4 || cs[1].Running {
		t.Errorf("parse = %+v", cs)
	}
}

// 15: active alerts survive a restart; a reboot drops a still-present
// reboot-required entry so it is reported again.
func TestAlertStatePersisted(t *testing.T) {
	dir := t.TempDir()
	boot := filepath.Join(dir, "boot_id")
	writeFile := func(p, s string) {
		if err := os.WriteFile(p, []byte(s), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	writeFile(boot, "boot-1\n")
	oldBoot, oldReboot := bootIDFile, rebootRequiredFile
	bootIDFile, rebootRequiredFile = boot, filepath.Join(dir, "reboot-required")
	defer func() { bootIDFile, rebootRequiredFile = oldBoot, oldReboot }()

	d, _ := newTestDaemon(t, &Config{ChatID: 42, StateDir: dir})
	st := d.loadAlertState()
	st.active["unit:a.service"] = unitProblem("a.service")
	st.active["reboot"] = rebootProblem(nil)
	d.saveAlertState(st)

	d2, _ := newTestDaemon(t, &Config{ChatID: 42, StateDir: dir})
	if st := d2.loadAlertState(); len(st.active) != 2 {
		t.Fatalf("same boot: %v", st.active)
	}
	writeFile(boot, "boot-2\n")
	writeFile(rebootRequiredFile, "")
	d3, _ := newTestDaemon(t, &Config{ChatID: 42, StateDir: dir})
	if st := d3.loadAlertState(); len(st.active) != 1 || st.active["unit:a.service"].Key == "" {
		t.Errorf("after reboot with the flag present: %v", st.active)
	}
}

// 17: unit texts and grace.
func TestUnitProblemTexts(t *testing.T) {
	s := unitProblem("nginx.service")
	if !strings.Contains(s.Alert, "A service has failed") || !strings.Contains(s.Resolved, "Service is no longer failed") || s.ClearAfter < 2 {
		t.Errorf("service: %+v", s)
	}
	tm := unitProblem("backup.timer")
	if !strings.Contains(tm.Alert, "A unit has failed") || !strings.Contains(tm.Alert, "/logs backup.timer") || !strings.Contains(tm.Resolved, "Unit is no longer failed") {
		t.Errorf("timer: %+v", tm)
	}
}

// 18: only physical NICs count when there are any.
func TestCountedIfaces(t *testing.T) {
	dir := t.TempDir()
	for _, n := range []string{"eth0/device", "tailscale0", "br0", "wg0"} {
		if err := os.MkdirAll(filepath.Join(dir, n), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	old := sysClassNet
	sysClassNet = dir
	defer func() { sysClassNet = old }()
	got := countedIfaces([]string{"lo", "eth0", "tailscale0", "br0", "wg0"})
	if len(got) != 1 || !got["eth0"] {
		t.Errorf("physical: %v", got)
	}
	got = countedIfaces([]string{"lo", "veth1", "eth1"}) // none physical: name-based fallback
	if len(got) != 1 || !got["eth1"] {
		t.Errorf("fallback: %v", got)
	}
}

// 19: journal resumes after the saved cursor; failed login alerts are queued.
func TestJournalCursorAndQueue(t *testing.T) {
	if a := strings.Join(journalArgs([]string{"-t", "sshd"}, ""), " "); !strings.HasSuffix(a, "-n 0") || !strings.Contains(a, "-o json") {
		t.Errorf("first start: %s", a)
	}
	if a := strings.Join(journalArgs([]string{"-t", "sshd"}, "s=abc"), " "); !strings.HasSuffix(a, "--after-cursor=s=abc") {
		t.Errorf("resume: %s", a)
	}
	e := journalEntry{Message: []byte(`"Accepted publickey for x from 1.2.3.4 port 1 ssh2"`)}
	if _, ok := parseAccepted(e.text()); !ok {
		t.Error("string MESSAGE")
	}
	if (journalEntry{Message: []byte(`[65,66]`)}).text() != "AB" {
		t.Error("byte-array MESSAGE")
	}

	d, f := newTestDaemon(t, &Config{ChatID: 42})
	d.queueAlert("→ <b>New SSH login</b>")
	f.handler = func(int, string) (int, string) { return 502, `{"ok":false,"error_code":502}` }
	d.tg.wait = func(context.Context, time.Duration) error { return nil }
	d.flushPendingAlerts(context.Background())
	if len(loadStore(d.cfg.StateDir).st.PendingAlerts) != 1 {
		t.Fatal("queued alert lost on failure")
	}
	f.handler = botFake().handler
	d.flushPendingAlerts(context.Background())
	if len(loadStore(d.cfg.StateDir).st.PendingAlerts) != 0 {
		t.Error("queue not emptied after sending")
	}
}

// 20: a short peak still shows as a tall bar.
func TestSparklineKeepsPeaks(t *testing.T) {
	vals := make([]float64, 96)
	for i := range vals {
		vals[i] = 10
	}
	vals[50] = 95
	if got := sparkline(vals, 10, 95); !strings.ContainsRune(got, '█') {
		t.Errorf("peak lost: %q", got)
	}
	if !math.IsNaN(resample([]float64{math.NaN(), math.NaN()}, 1)[0]) {
		t.Error("all gaps stay a gap")
	}
}

// 21: a disk that disappears is "no longer mounted".
func TestDiskUnmounted(t *testing.T) {
	active := map[string]Problem{"disk:/mnt/backup": diskProblem(Disk{Mount: "/mnt/backup", UsedPct: 95}, 2)}
	out := diskCheck(nil, 90, active)
	if !strings.Contains(out.resolved["disk:/mnt/backup"], "Disk no longer mounted") {
		t.Errorf("resolved = %v", out.resolved)
	}
}

// 23, 24: list and mount-key fitting.
func TestFitListAndMountKey(t *testing.T) {
	got := fitList([]string{"linux-image-6.12.0-28-cloud-amd64", "libc6", "systemd"}, ", ", 32)
	if n := len([]rune(got)); n > 32 || !strings.HasSuffix(got, " +2 more") {
		t.Errorf("fitList = %q (%d)", got, n)
	}
	seen := map[string]string{}
	for _, m := range []string{"/var/log", "/var/log/audit", "/var/lib/docker", "/"} {
		k := mountKey(m)
		if prev, dup := seen[k]; dup || len([]rune(k)) > 8 {
			t.Errorf("mountKey(%s) = %q (clashes with %s)", m, k, prev)
		}
		seen[k] = m
	}
}

// 25: big batches are split, nothing is cut.
func TestAlertBatchesSplit(t *testing.T) {
	d, f := newTestDaemon(t, &Config{ChatID: 42})
	var items []string
	for i := 0; i < 60; i++ {
		items = append(items, alert("✗", "A service has failed", fmt.Sprintf("service-number-%02d-with-a-long-name.service", i), "/logs x"))
	}
	if sent, err := d.postAlert(context.Background(), items...); err != nil || sent != len(items) {
		t.Fatal(err)
	}
	sends := f.calls("sendMessage")
	if len(sends) < 2 {
		t.Fatalf("expected several messages, got %d", len(sends))
	}
	total := 0
	for _, s := range sends {
		text := s["text"].(string)
		if utf16Len(text) > telegramMaxLen || strings.Contains(text, "…") {
			t.Error("a chunk was truncated")
		}
		total += strings.Count(text, "A service has failed")
	}
	if total != 60 {
		t.Errorf("%d of 60 items sent", total)
	}
}

// 26: disk threshold must leave room; upgrades state lives in STATE_DIR.
func TestDiskPercentAndUpgradesState(t *testing.T) {
	for v, ok := range map[string]bool{"0": true, "5": false, "10": true, "95": true} {
		_, err := loadConfigFrom("/nonexistent", envFrom(map[string]string{"ALERT_DISK_PERCENT": v}))
		if (err == nil) != ok {
			t.Errorf("ALERT_DISK_PERCENT=%s: err=%v", v, err)
		}
	}

	f := botFake()
	srv := httptest.NewServer(f)
	defer srv.Close()
	dir := t.TempDir()
	logFile := filepath.Join(dir, "uu.log")
	if err := os.WriteFile(logFile, []byte(oldRun), 0o644); err != nil {
		t.Fatal(err)
	}
	conf := filepath.Join(dir, "config.env")
	if err := os.WriteFile(conf, []byte("TG_BOT_TOKEN=1:x\nTG_CHAT_ID=42\nTG_API_URL="+srv.URL+"\nSTATE_DIR="+dir+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if code := cmdUpgradesReport([]string{"-config", conf, "-log", logFile}); code != 0 {
		t.Fatalf("exit %d", code)
	}
	if _, err := os.Stat(filepath.Join(dir, upgradesStateFile)); err != nil {
		t.Errorf("state not in STATE_DIR: %v", err)
	}
	if s := f.calls("sendMessage"); len(s) != 1 || strings.Contains(s[0]["text"].(string), "Reboot") {
		t.Errorf("report: %v", s)
	}
}

// 27: ZFS snapshots are skipped and datasets grouped per pool.
func TestZFSMounts(t *testing.T) {
	got := realMounts(parseMounts(`rpool/ROOT/debian / zfs rw 0 0
rpool/home /home zfs rw 0 0
rpool/home@daily /home/.zfs/snapshot/daily zfs ro 0 0
tank/data /srv zfs rw 0 0
`))
	if len(got) != 2 || got[0].Device != "rpool" || got[0].Mount != "/" || got[1].Device != "tank" || got[1].Mount != "/srv" {
		t.Errorf("zfs mounts = %+v", got)
	}
	pools := parseZpoolList("rpool\t1000\t910\ntank\t2000\t100\nbad line\n")
	if pools["rpool"] != [2]uint64{1000, 910} || len(pools) != 2 {
		t.Errorf("zpool = %v", pools)
	}
}
