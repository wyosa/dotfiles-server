package main

import (
	"reflect"
	"strings"
	"testing"
	"time"
)

func TestPendingStore(t *testing.T) {
	s := newPendingStore()
	now := time.Now()
	a := action{kind: actUnban, arg: "1.2.3.4"}
	nonce, expires := s.add(a, 42, "bans", now)
	if !expires.Equal(now.Add(confirmTTL)) {
		t.Fatalf("expires %v", expires)
	}
	if len(nonce) != 16 {
		t.Fatalf("nonce %q", nonce)
	}
	if _, st := s.take(nonce, 77, now); st != takeWrongUser {
		t.Fatal("other user must not take it")
	}
	got, st := s.take(nonce, 42, now)
	if st != takeOK || got.action != a || got.ret != "bans" {
		t.Fatalf("take = %v %v", got, st)
	}
	// A double tap finds the tombstone: "already running", no second run.
	if _, st := s.take(nonce, 42, now); st != takeUsed {
		t.Fatal("a confirmed nonce must report takeUsed")
	}
	if _, st := s.cancel(nonce, 42, now); st != takeUsed {
		t.Fatal("cancel after confirm must not succeed")
	}
	c, _ := s.add(a, 42, "", now)
	if _, st := s.cancel(c, 77, now); st != takeWrongUser {
		t.Fatal("other user must not cancel")
	}
	if _, st := s.cancel(c, 42, now); st != takeOK {
		t.Fatal("cancel")
	}
	if _, st := s.take(c, 42, now); st != takeMissing {
		t.Fatal("cancelled nonce must be gone")
	}
	old, _ := s.add(a, 42, "", now)
	if _, st := s.take(old, 42, now.Add(confirmTTL+time.Second)); st != takeMissing {
		t.Fatal("expired nonce accepted")
	}
	s.add(a, 1, "", now)
	s.add(a, 1, "", now.Add(confirmTTL+time.Minute)) // sweeps the expired one
	if len(s.items) != 1 {
		t.Errorf("expired items not swept: %d", len(s.items))
	}
}

func TestActionValidation(t *testing.T) {
	good := []action{
		{kind: actReboot}, {kind: actUpdates},
		{kind: actRestartUnit, arg: "nginx.service"}, {kind: actRestartUnit, arg: "getty@tty1.service"},
		{kind: actRestartContainer, arg: "web_1"}, {kind: actUnban, arg: "2001:db8::1"}, {kind: actUnban, arg: "10.0.0.1"},
	}
	for _, a := range good {
		if err := a.validate(); err != nil {
			t.Errorf("%v: %v", a, err)
		}
	}
	bad := []action{
		{kind: actRestartUnit, arg: "-H"}, {kind: actRestartUnit, arg: "a;rm -rf /"}, {kind: actRestartUnit, arg: ""},
		{kind: actRestartUnit, arg: "poweroff.target"}, {kind: actRestartUnit, arg: "rescue.target"}, {kind: actRestartUnit, arg: "backup.timer"},
		{kind: actRestartUnit, arg: "a b"}, {kind: actRestartContainer, arg: "-x"}, {kind: actRestartContainer, arg: "$(id)"},
		{kind: actUnban, arg: "1.2.3"}, {kind: actUnban, arg: "example.com"}, {kind: "rm"},
	}
	for _, a := range bad {
		if err := a.validate(); err == nil {
			t.Errorf("%v accepted", a)
		}
	}
	old := backupBin
	backupBin = "/nonexistent/server-backup"
	defer func() { backupBin = old }()
	if (action{kind: actBackup}).validate() == nil {
		t.Error("backup without the binary accepted")
	}
}

func TestActionCallbackData(t *testing.T) {
	for _, a := range []action{{kind: actReboot}, {kind: actRestartUnit, arg: "nginx.service"}, {kind: actUnban, arg: "2001:db8::1"}, {kind: actBackup}} {
		data := a.callbackData()
		back, ok := actionFromCallback(strings.TrimPrefix(data, "a:"))
		if !strings.HasPrefix(data, "a:") || !ok || back != a {
			t.Errorf("%v → %q → %v", a, data, back)
		}
	}
	if (action{kind: actRestartUnit, arg: strings.Repeat("x", 70)}).callbackData() != "" {
		t.Error("over-long callback data must be dropped")
	}
	if _, ok := actionFromCallback("zz:1"); ok {
		t.Error("unknown prefix accepted")
	}
}

func TestIsAdmin(t *testing.T) {
	cfg := &Config{ChatID: 42, Admins: []int64{7}}
	cases := []struct {
		user     int64
		chatType string
		want     bool
	}{{42, "private", true}, {42, "supergroup", false}, {7, "supergroup", true}, {8, "private", false}}
	for _, c := range cases {
		if cfg.isAdmin(c.user, c.chatType) != c.want {
			t.Errorf("isAdmin(%d, %s) != %v", c.user, c.chatType, c.want)
		}
	}
}

func TestParsers(t *testing.T) {
	ps := parsePS("  101 dockerd  12.5  2.1  86000\n  202 Web Content 3.0 1.0 2048\n 303 ps 0.0 0.0 100\nbad line\n")
	want := []procRow{{PID: "101", Comm: "dockerd", CPU: 12.5, Mem: 2.1, RSS: 86000}, {PID: "202", Comm: "Web Content", CPU: 3, Mem: 1, RSS: 2048}}
	if !reflect.DeepEqual(ps, want) {
		t.Errorf("parsePS = %+v", ps)
	}
	if tbl := strings.Join(procTable(ps), "\n"); !strings.Contains(tbl, "dockerd") || !strings.Contains(tbl, "84MB") {
		t.Errorf("table:\n%s", tbl)
	}

	apt := parseAptUpgradable("Listing...\nopenssl/noble-security 3.0.13-0ubuntu3.5 amd64 [upgradable from: 3.0.13-0ubuntu3.4]\ncurl/noble-updates 8.5.0-2ubuntu10.6 amd64 [upgradable from: 8.5.0-2ubuntu10.5]\n")
	if len(apt) != 2 || !apt[0].Security || apt[1].Security || apt[1].Name != "curl" || apt[0].Version != "3.0.13-0ubuntu3.5" {
		t.Errorf("apt = %+v", apt)
	}

	snaps, err := lastSnapshots([]byte(`[
		{"time":"2026-11-20T03:00:00Z","id":"cccccccc11","short_id":"cccccccc","paths":["/etc"]},
		{"time":"2026-11-15T03:00:00Z","id":"aaaaaaaa11","paths":["/etc"]},
		{"time":"2026-11-19T03:00:00Z","id":"bbbbbbbb11","short_id":"bbbbbbbb","paths":["/etc","/srv"]}]`), 2)
	if err != nil || len(snaps) != 2 || snaps[0].ShortID != "bbbbbbbb" || snaps[1].ShortID != "cccccccc" {
		t.Errorf("snapshots = %+v %v", snaps, err)
	}

	blocks := parsePropBlocks("Id=ssh.service\nLoadState=loaded\nActiveState=active\n\nId=nope.service\nLoadState=not-found\n")
	if len(blocks) != 2 || blocks[0]["ActiveState"] != "active" || blocks[1]["LoadState"] != "not-found" {
		t.Errorf("blocks = %v", blocks)
	}
}

func TestTailToFit(t *testing.T) {
	var lines []string
	for i := 0; i < 500; i++ {
		lines = append(lines, "line <"+strings.Repeat("x", 20)+">")
	}
	out := tailToFit(strings.Join(lines, "\n"), 1000)
	if utf16Len(esc(out)) > 1000 || !strings.HasSuffix(out, lines[499]) {
		t.Errorf("tailToFit: %d units", utf16Len(esc(out)))
	}
}

func TestChunkButtons(t *testing.T) {
	b := []InlineButton{button("1", "1"), button("2", "2"), button("3", "3")}
	rows := chunkButtons(b, 2)
	if len(rows) != 2 || len(rows[0]) != 2 || len(rows[1]) != 1 {
		t.Errorf("rows = %v", rows)
	}
	if keyboard(nil, nil) != nil {
		t.Error("empty keyboard must be nil")
	}
}

func TestParseSystemdTime(t *testing.T) {
	got, ok := parseSystemdTime("Tue 2026-11-24 03:00:00 UTC")
	if !ok || !got.Equal(time.Date(2026, 11, 24, 3, 0, 0, 0, time.UTC)) {
		t.Errorf("parseSystemdTime = %v %v", got, ok)
	}
	if _, ok := parseSystemdTime("n/a"); ok {
		t.Error("n/a parsed")
	}
}

func TestConfirmFooter(t *testing.T) {
	d, _ := newTestDaemon(t, &Config{ChatID: 42, ActionsAllowed: true})
	text, _ := d.confirmView(action{kind: actReboot}, "0123456789abcdef", "")
	if !strings.HasSuffix(text, "\n\n<i>expires in 2 min</i>") {
		t.Errorf("confirm = %q", text)
	}
}
