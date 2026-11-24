package main

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestCountdownLine(t *testing.T) {
	ttl := 2 * time.Minute
	for remaining, want := range map[time.Duration]string{
		ttl:               "closes in 2:00  ▰▰▰▰▰▰▰▰▰▰",
		109 * time.Second: "closes in 1:50  ▰▰▰▰▰▰▰▰▰▱",
		61 * time.Second:  "closes in 1:00  ▰▰▰▰▰▱▱▱▱▱",
		9 * time.Second:   "closes in 0:10  ▰▱▱▱▱▱▱▱▱▱",
		0:                 "closes in 0:00  ▱▱▱▱▱▱▱▱▱▱",
		-5 * time.Second:  "closes in 0:00  ▱▱▱▱▱▱▱▱▱▱",
	} {
		if got := countdownLine(remaining, ttl); got != want {
			t.Errorf("countdownLine(%s) = %q, want %q", remaining, got, want)
		}
	}
}

func TestStorePersistence(t *testing.T) {
	dir := t.TempDir()
	s := loadStore(dir)
	s.setPanel(42, panelState{ID: 10, Path: "docker", ChatType: "private", Reset: 123})
	s.track(tracked{Chat: 42, ID: 11, Kind: kindTemp, Path: "status", Deadline: 200})
	s.track(tracked{Chat: 42, ID: 12, Kind: kindResult, Body: "✅ done", Deadline: 300, Total: 120})

	r := loadStore(dir)
	if p, ok := r.panel(42); !ok || p.ID != 10 || p.Path != "docker" || p.Reset != 123 {
		t.Errorf("panel = %+v", p)
	}
	if tr, ok := r.get(42, 12); !ok || tr.Body != "✅ done" || tr.Total != 120 {
		t.Errorf("result = %+v", tr)
	}
	if err := os.WriteFile(filepath.Join(dir, stateFile), []byte("{oops"), 0o600); err != nil {
		t.Fatal(err)
	}
	if c := loadStore(dir); len(c.st.Messages) != 0 || c.st.Panels == nil {
		t.Error("corrupt state must start fresh")
	}
}

func TestStoreDueTouchAndCountdowns(t *testing.T) {
	s := loadStore("")
	now := time.Unix(1_000_000, 0)
	s.track(tracked{Chat: 1, ID: 1, Kind: kindTemp, Deadline: now.Unix() + 120})
	s.track(tracked{Chat: 1, ID: 2, Kind: kindAlert}) // kept forever
	if len(s.due(now)) != 0 || len(s.due(now.Add(121*time.Second))) != 1 {
		t.Fatal("due")
	}
	s.touch(1, 1, now.Unix()+500, "top")
	if d := s.due(now.Add(121 * time.Second)); len(d) != 0 {
		t.Error("touch did not extend")
	}
	if tr, _ := s.get(1, 1); tr.Path != "top" {
		t.Error("touch path")
	}

	s.track(tracked{Chat: 1, ID: 3, Kind: kindResult, Deadline: now.Unix() + 120, Total: 120})
	if len(s.countdowns(now, 10*time.Second)) != 0 {
		t.Error("first sight only records the tick")
	}
	if len(s.countdowns(now.Add(5*time.Second), 10*time.Second)) != 0 || len(s.countdowns(now.Add(10*time.Second), 10*time.Second)) != 1 {
		t.Error("countdown every 10 s")
	}
	if len(s.countdowns(now.Add(130*time.Second), 10*time.Second)) != 0 {
		t.Error("no countdown past the deadline")
	}
}

// After a restart, overdue messages are deleted and an idle panel is reset.
func TestTTLTickAfterRestart(t *testing.T) {
	dir := t.TempDir()
	now := time.Now()
	old := loadStore(dir)
	old.setPanel(42, panelState{ID: 10, Path: "docker", ChatType: "private", Reset: now.Unix() - 5})
	old.track(tracked{Chat: 42, ID: 11, Kind: kindTemp, Deadline: now.Unix() - 60})
	old.track(tracked{Chat: 42, ID: 12, Kind: kindResult, Body: "x", Deadline: now.Unix() - 1, Total: 120})
	old.track(tracked{Chat: 42, ID: 13, Kind: kindResult, Body: "✅ later", Deadline: now.Unix() + 100, Total: 120})

	d, f := newTestDaemon(t, &Config{ChatID: 42, StateDir: dir})
	if pause := d.ttlTick(context.Background(), now); !pause.IsZero() {
		t.Fatal("unexpected pause")
	}
	dels := f.calls("deleteMessage")
	if len(dels) != 2 {
		t.Fatalf("deleted = %v", dels)
	}
	edits := f.calls("editMessageText")
	if len(edits) != 1 || edits[0]["message_id"].(float64) != 10 || !strings.HasPrefix(edits[0]["text"].(string), serverIcon+" <b>") {
		t.Fatalf("panel reset = %v", edits)
	}
	if p, _ := d.store.panel(42); p.Path != rootPath || p.Reset != 0 {
		t.Errorf("panel = %+v", p)
	}
	if _, ok := d.store.get(42, 11); ok {
		t.Error("overdue temp still tracked")
	}
	// The countdown of the surviving result resumes 10 s later.
	f.reset()
	d.ttlTick(context.Background(), now.Add(10*time.Second))
	if e := f.calls("editMessageText"); len(e) != 1 || !strings.Contains(e[0]["text"].(string), "✅ later\n\n<i>closes in 1:") {
		t.Errorf("countdown = %v", e)
	}
}

func TestTTLTickRateLimitAndNetwork(t *testing.T) {
	d, f := newTestDaemon(t, &Config{ChatID: 42})
	f.handler = func(n int, method string) (int, string) {
		return 429, `{"ok":false,"error_code":429,"description":"Too Many Requests","parameters":{"retry_after":7}}`
	}
	now := time.Now()
	d.store.track(tracked{Chat: 42, ID: 5, Kind: kindTemp, Deadline: now.Unix() - 1})
	pause := d.ttlTick(context.Background(), now)
	if pause.Sub(now) != 7*time.Second {
		t.Errorf("pause = %s", pause.Sub(now))
	}
	if _, ok := d.store.get(42, 5); !ok {
		t.Error("rate-limited delete must be retried later")
	}

	// Telegram refusing the delete (too old) drops it.
	f.handler = func(n int, method string) (int, string) {
		return 400, `{"ok":false,"error_code":400,"description":"Bad Request: message can't be deleted"}`
	}
	d.ttlTick(context.Background(), now)
	if _, ok := d.store.get(42, 5); ok {
		t.Error("undeletable message must be dropped")
	}
}

func TestSpool(t *testing.T) {
	dir := t.TempDir()
	if err := spoolAlert(dir, tracked{Chat: 42, ID: 77, Kind: kindAlert, Deadline: 123}); err != nil {
		t.Fatal(err)
	}
	// Another chat's file, and fields an alert never has, are not taken.
	if err := spoolAlert(dir, tracked{Chat: 43, ID: 78, Kind: kindAlert, Deadline: 123}); err != nil {
		t.Fatal(err)
	}
	if err := spoolAlert(dir, tracked{Chat: 42, ID: 79, Kind: kindTemp, Path: "svc/u:x/logs", Body: "<b>x</b>", Deadline: 9}); err != nil {
		t.Fatal(err)
	}
	s := loadStore(dir)
	s.importSpool(dir, 42)
	if tr, ok := s.get(42, 77); !ok || tr.Deadline != 123 {
		t.Errorf("imported = %+v %v", tr, ok)
	}
	if _, ok := s.get(43, 78); ok {
		t.Error("another chat's alert imported")
	}
	if tr, ok := s.get(42, 79); !ok || tr.Kind != kindAlert || tr.Path != "" || tr.Body != "" || tr.Deadline != 9 {
		t.Errorf("sanitized = %+v %v", tr, ok)
	}
	entries, _ := os.ReadDir(filepath.Join(dir, spoolDir))
	if len(entries) != 0 {
		t.Error("spool not emptied")
	}
}

func TestPostAlertAndResult(t *testing.T) {
	d, f := newTestDaemon(t, &Config{ChatID: 42})
	ctx := context.Background()
	if _, err := d.postAlert(ctx, "→ <b>deploy</b> logged in"); err != nil {
		t.Fatal(err)
	}
	a := f.calls("sendMessage")[0]
	if !has(keyboardData(t, a), "x") || a["text"] != "→ <b>deploy</b> logged in" {
		t.Errorf("alert = %v", a)
	}
	if len(d.store.st.Messages) != 0 {
		t.Error("alerts are kept by default")
	}
	d.cfg.AlertTTL = time.Minute
	_, _ = d.postAlert(ctx, "x")
	if len(d.store.st.Messages) != 1 || d.store.st.Messages[0].Kind != kindAlert {
		t.Error("ALERT_TTL must schedule deletion")
	}

	d.cfg.MessageTTL = 0 // no countdown, nothing scheduled
	f.reset()
	d.postResult(ctx, result{head: "✓ <b>ok</b>"})
	if txt := f.calls("sendMessage")[0]["text"].(string); strings.Contains(txt, "closes in") {
		t.Errorf("countdown with MESSAGE_TTL=0: %q", txt)
	}
}
