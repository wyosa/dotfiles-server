package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"log"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

// An over-long journal line is skipped; the lines after it still arrive.
func TestReadLinesSkipsLongLines(t *testing.T) {
	long := strings.Repeat("x", 300)
	in := "a\n" + long + "\nb\n\n" + long + "\nc"
	var got []string
	skipped := 0
	err := readLines(strings.NewReader(in), 100, func(b []byte) { got = append(got, string(b)) }, func() { skipped++ })
	if err != nil || strings.Join(got, ",") != "a,b,c" || skipped != 2 {
		t.Errorf("got %q skipped %d err %v", got, skipped, err)
	}
	// A line of exactly maxLine bytes is kept.
	got = nil
	_ = readLines(strings.NewReader(strings.Repeat("y", 100)+"\n"), 100, func(b []byte) { got = append(got, string(b)) }, func() {})
	if len(got) != 1 || len(got[0]) != 100 {
		t.Errorf("exact length: %d lines", len(got))
	}
	boom := errors.New("boom")
	if err := readLines(io.MultiReader(strings.NewReader("a\n"), errReader{boom}), 100, func([]byte) {}, func() {}); !errors.Is(err, boom) {
		t.Errorf("read error: %v", err)
	}
}

type errReader struct{ err error }

func (r errReader) Read([]byte) (int, error) { return 0, r.err }

// A journal entry over the limit must not stop (or hang) the watcher.
func TestFollowJournalSurvivesHugeEntry(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("needs sh")
	}
	bin := t.TempDir()
	script := "#!/bin/sh\n" +
		"head -c 1200000 /dev/zero | tr '\\0' a\necho\n" +
		`echo '{"MESSAGE":"Accepted publickey for root from 1.2.3.4 port 1 ssh2","__CURSOR":"c2"}'` + "\n" +
		"exec sleep 30\n"
	if err := os.WriteFile(filepath.Join(bin, "journalctl"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))

	d, _ := newTestDaemon(t, &Config{ChatID: 42})
	ctx, cancel := context.WithCancel(context.Background())
	got := make(chan string, 1)
	done := make(chan error, 1)
	go func() {
		done <- d.followJournal(ctx, journalWatch{
			name:    "test",
			filters: sshLoginFilters,
			cursor:  func(st *botState) *string { return &st.JournalCursor },
			handle: func(e journalEntry) bool {
				got <- e.text()
				return true
			},
			idle: func() bool { return true },
		})
	}()
	select {
	case line := <-got:
		if !strings.HasPrefix(line, "Accepted publickey") {
			t.Errorf("entry: %q", line)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("the entry after the huge one never arrived")
	}
	cancel()
	select {
	case <-done:
	case <-time.After(10 * time.Second):
		t.Fatal("followJournal did not return after cancel")
	}
}

func TestSSHLoginFiltersTrusted(t *testing.T) {
	a := strings.Join(sshLoginFilters, " ")
	if !strings.Contains(a, "_UID=0") || strings.Contains(a, "-t ") {
		t.Errorf("filters: %s", a)
	}
	// systemd-oomd lines count only from the unit, not from a claimed identifier.
	line := []byte(`"Killed /system.slice/x.service due to memory pressure for / being 90% > 50% for > 20s"`)
	if _, ok := parseOOM(journalEntry{Message: line}); ok {
		t.Error("oomd line without its unit was accepted")
	}
	if _, ok := parseOOM(journalEntry{Unit: oomdUnit, Message: line}); !ok {
		t.Error("oomd line from its unit was rejected")
	}
}

func TestPendingAlertsCapped(t *testing.T) {
	d, _ := newTestDaemon(t, &Config{ChatID: 42})
	var out bytes.Buffer
	log.SetOutput(&out)
	t.Cleanup(func() { log.SetOutput(os.Stderr) })
	for i := 0; i < maxPendingAlerts+20; i++ {
		d.queueAlert(fmt.Sprint(i))
	}
	var q []string
	d.store.read(func(bs *botState) { q = append(q, bs.PendingAlerts...) })
	if len(q) != maxPendingAlerts || q[0] != "20" || q[len(q)-1] != fmt.Sprint(maxPendingAlerts+19) {
		t.Errorf("queue: %d items, first %s", len(q), q[0])
	}
	if !strings.Contains(out.String(), "dropped") {
		t.Error("drop not logged")
	}

	cases := []struct{ queue, sent, want []string }{
		{[]string{"a", "b", "c"}, []string{"a", "b"}, []string{"c"}},
		{[]string{"b", "c", "d"}, []string{"a", "b"}, []string{"c", "d"}}, // "a" dropped meanwhile
		{[]string{"c", "d"}, []string{"a", "b"}, []string{"c", "d"}},      // both dropped
		{nil, []string{"a"}, nil},
	}
	for _, c := range cases {
		if got := withoutSent(c.queue, c.sent); strings.Join(got, ",") != strings.Join(c.want, ",") {
			t.Errorf("withoutSent(%v, %v) = %v", c.queue, c.sent, got)
		}
	}
}

func TestRestartRefusesSystemUnits(t *testing.T) {
	d, _ := newTestDaemon(t, &Config{ChatID: 42, ActionsAllowed: true})
	ctx := context.Background()
	a := action{kind: actRestartUnit, arg: "systemd-poweroff.service"}
	for _, props := range []map[string]string{
		{"LoadState": "loaded", "ActiveState": "inactive", "DefaultDependencies": "no", "SuccessAction": "poweroff-force"},
		{"LoadState": "loaded", "ActiveState": "inactive", "DefaultDependencies": "yes", "FailureAction": "reboot"},
		{"LoadState": "loaded", "ActiveState": "inactive", "DefaultDependencies": "no", "SuccessAction": "none"},
	} {
		stubUnitProps(t, props)
		if _, refusal := d.precheck(ctx, a); !strings.Contains(refusal, "can't be restarted from Telegram") {
			t.Errorf("%v: refusal %q", props, refusal)
		}
	}
	stubUnitProps(t, map[string]string{"LoadState": "loaded", "ActiveState": "active", "DefaultDependencies": "yes", "SuccessAction": "none", "FailureAction": "none"})
	if _, refusal := d.precheck(ctx, action{kind: actRestartUnit, arg: "nginx.service"}); refusal != "" {
		t.Errorf("ordinary service refused: %q", refusal)
	}
}

func TestChatsByCode(t *testing.T) {
	updates := []Update{
		{Message: &Message{Chat: Chat{ID: 1, Type: "private"}, Text: "hi"}},
		{Message: &Message{Chat: Chat{ID: 2, Type: "private"}, Text: "/start 4821"}},
		{EditedMessage: &Message{Chat: Chat{ID: 3, Type: "group"}, Text: "4821"}},
		{MyChatMember: &ChatMemberUpdated{Chat: Chat{ID: 4, Type: "group"}}},
	}
	var ids []int64
	for _, c := range uniqueChats(updatesWithText(updates, "4821")) {
		ids = append(ids, c.ID)
	}
	if fmt.Sprint(ids) != "[2 3]" {
		t.Errorf("chats = %v", ids)
	}
}

func TestLeavesForeignGroups(t *testing.T) {
	d, f := newTestDaemon(t, &Config{ChatID: -100500})
	ctx := context.Background()
	member := func(id int64, typ, status string) Update {
		return Update{MyChatMember: &ChatMemberUpdated{Chat: Chat{ID: id, Type: typ}, NewChatMember: ChatMember{Status: status}}}
	}
	d.handleUpdate(ctx, member(-777, "supergroup", "member"))
	d.handleUpdate(ctx, member(-778, "channel", "administrator"))
	if c := f.calls("leaveChat"); len(c) != 2 || c[0]["chat_id"] != float64(-777) {
		t.Errorf("leaveChat: %v", c)
	}
	f.reset()
	d.handleUpdate(ctx, member(-100500, "supergroup", "member")) // the configured chat
	d.handleUpdate(ctx, member(-779, "group", "left"))
	d.handleUpdate(ctx, member(5, "private", "member"))
	if m := f.methods(); len(m) != 0 {
		t.Errorf("calls: %v", m)
	}
}

func TestForeignChatsLoggedOnce(t *testing.T) {
	d, _ := newTestDaemon(t, &Config{ChatID: 42})
	var out bytes.Buffer
	log.SetOutput(&out)
	t.Cleanup(func() { log.SetOutput(os.Stderr) })
	ctx := context.Background()
	for i := 0; i < 3; i++ {
		for _, chat := range []int64{5, 6} {
			d.handleUpdate(ctx, Update{Message: &Message{Chat: Chat{ID: chat, Type: "private"}, Text: "/status"}})
		}
	}
	if n := strings.Count(out.String(), "ignoring messages from chat"); n != 2 {
		t.Errorf("logged %d times:\n%s", n, out.String())
	}
	for i := int64(0); i < maxForeignLogged+10; i++ {
		d.logForeign(1000+i, "x")
	}
	d.foreignMu.Lock()
	n := len(d.foreign)
	d.foreignMu.Unlock()
	if n > maxForeignLogged {
		t.Errorf("foreign set grew to %d", n)
	}
}

func TestAPIURLMustBeHTTPS(t *testing.T) {
	for url, ok := range map[string]bool{
		"https://tg.example.com/":  true,
		"http://127.0.0.1:8081":    true,
		"http://localhost:8081":    true,
		"http://[::1]:8081":        true,
		"http://tg.example.com":    false,
		"ftp://tg.example.com":     false,
		"tg.example.com":           false,
		"http://127.0.0.1.evil.io": false,
	} {
		cfg, err := loadConfigFrom("/nonexistent/config.env", envFrom(map[string]string{"TG_API_URL": url}))
		if (err == nil) != ok {
			t.Errorf("%s: err %v", url, err)
		}
		if ok && cfg.APIURL != strings.TrimRight(url, "/") {
			t.Errorf("%s: APIURL %q", url, cfg.APIURL)
		}
	}
}

// git runs as the owner of .git; a work tree without .git is an error.
func TestRepoGitNeedsDotGit(t *testing.T) {
	if _, err := repoGit(t.TempDir()); err == nil {
		t.Error("a directory without .git must be an error")
	}
}
