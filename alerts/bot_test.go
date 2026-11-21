package main

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"
)

// botFake records Bot API calls and returns plausible results.
func botFake() *fakeAPI {
	return &fakeAPI{handler: func(n int, method string) (int, string) {
		switch method {
		case "sendMessage", "sendWidget", "editMessageText":
			return 200, `{"ok":true,"result":{"message_id":500,"date":1,"chat":{"id":42,"type":"private"}}}`
		}
		return 200, `{"ok":true,"result":true}`
	}}
}

func newTestDaemon(t *testing.T, cfg *Config) (*daemon, *fakeAPI) {
	t.Helper()
	f := botFake()
	tg, _ := newTestClient(t, f)
	if cfg.MetricsDir == "" {
		cfg.MetricsDir = t.TempDir()
	}
	cfg.ServerName = "srv"
	return &daemon{cfg: cfg, tg: tg, pending: newPendingStore()}, f
}

func (f *fakeAPI) calls(method string) []map[string]interface{} {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []map[string]interface{}
	for i, p := range f.paths {
		if strings.HasSuffix(p, "/"+method) {
			out = append(out, f.requests[i])
		}
	}
	return out
}

func keyboardData(t *testing.T, params map[string]interface{}) []string {
	t.Helper()
	raw, _ := json.Marshal(params["reply_markup"])
	var kb InlineKeyboard
	_ = json.Unmarshal(raw, &kb)
	var data []string
	for _, row := range kb.InlineKeyboard {
		for _, b := range row {
			data = append(data, b.CallbackData)
		}
	}
	return data
}

func privateMsg(text string, user int64) Update {
	return Update{Message: &Message{MessageID: 1, Date: time.Now().Unix(), Chat: Chat{ID: 42, Type: "private"}, From: &User{ID: user}, Text: text}}
}

func callback(data string, user int64) Update {
	return Update{CallbackQuery: &CallbackQuery{ID: "cb", From: User{ID: user}, Data: data,
		Message: &Message{MessageID: 500, Chat: Chat{ID: 42, Type: "private"}}}}
}

func TestConfirmFlow(t *testing.T) {
	d, f := newTestDaemon(t, &Config{ChatID: 42, ActionsAllowed: true, Admins: []int64{77}})
	ctx := context.Background()

	d.handleUpdate(ctx, privateMsg("/unban 203.0.113.9", 42))
	sends := f.calls("sendMessage")
	if len(sends) != 1 || !strings.Contains(sends[0]["text"].(string), "Unban <code>203.0.113.9</code>?") {
		t.Fatalf("confirmation not sent: %v", sends)
	}
	data := keyboardData(t, sends[0])
	if len(data) != 2 || !strings.HasPrefix(data[0], "ok:") || !strings.HasPrefix(data[1], "no:") {
		t.Fatalf("buttons = %v", data)
	}

	// Another admin cannot confirm someone else's request.
	d.handleUpdate(ctx, callback(data[0], 77))
	answers := f.calls("answerCallbackQuery")
	if len(answers) != 1 || answers[0]["show_alert"] != true || len(f.calls("editMessageText")) != 0 {
		t.Fatalf("wrong user: answers=%v", answers)
	}

	// The requester confirms: the message is edited with progress and result.
	d.handleUpdate(ctx, callback(data[0], 42))
	edits := f.calls("editMessageText")
	if len(edits) != 2 || !strings.Contains(edits[0]["text"].(string), "⏳") || !strings.Contains(edits[1]["text"].(string), "Unban failed") {
		t.Fatalf("edits = %v", edits)
	}
	if len(f.calls("answerCallbackQuery")) != 2 {
		t.Error("every callback must be answered")
	}

	// Pressing again: expired/used.
	d.handleUpdate(ctx, callback(data[0], 42))
	if last := f.calls("editMessageText"); !strings.Contains(last[len(last)-1]["text"].(string), "expired") {
		t.Error("reused nonce not reported as expired")
	}
}

func TestCancelAndPermissions(t *testing.T) {
	d, f := newTestDaemon(t, &Config{ChatID: 42, ActionsAllowed: true})
	ctx := context.Background()
	d.handleUpdate(ctx, callback("rb", 42)) // Reboot button from the menu
	data := keyboardData(t, f.calls("sendMessage")[0])
	d.handleUpdate(ctx, callback(data[1], 42))
	edits := f.calls("editMessageText")
	if len(edits) != 1 || !strings.Contains(edits[0]["text"].(string), "Cancelled") {
		t.Fatalf("cancel edits = %v", edits)
	}

	off, f2 := newTestDaemon(t, &Config{ChatID: 42, ActionsAllowed: false})
	off.handleUpdate(ctx, privateMsg("/reboot", 42))
	if s := f2.calls("sendMessage"); len(s) != 1 || !strings.Contains(s[0]["text"].(string), "ALLOW_ACTIONS=0") {
		t.Errorf("actions disabled: %v", s)
	}
	off.handleUpdate(ctx, callback("rb", 42))
	if a := f2.calls("answerCallbackQuery"); len(a) != 1 || a[0]["show_alert"] != true {
		t.Errorf("disabled callback answer: %v", a)
	}

	// Messages and buttons from other chats are ignored.
	d.handleUpdate(ctx, Update{Message: &Message{Chat: Chat{ID: 99, Type: "private"}, From: &User{ID: 99}, Text: "/reboot", Date: time.Now().Unix()}})
	if len(f.calls("sendMessage")) != 1 {
		t.Error("message from another chat was handled")
	}
}

func TestMenuStatsAndWidgetQuery(t *testing.T) {
	d, f := newTestDaemon(t, &Config{ChatID: 42, ActionsAllowed: true})
	ctx := context.Background()
	d.handleUpdate(ctx, privateMsg("/menu", 42))
	menu := keyboardData(t, f.calls("sendMessage")[0])
	if !strings.Contains(strings.Join(menu, " "), "m:status m:stats m:top") || menu[len(menu)-1] != "rb" {
		t.Errorf("menu = %v", menu)
	}

	d.handleUpdate(ctx, callback("m:stats:7d", 42))
	w := f.calls("sendWidget")
	if len(w) != 1 || w[0]["allow_queries"] != true || w[0]["html"] != widgetHTML || !strings.Contains(w[0]["chat_data"].(string), `"r":"7d"`) || !strings.Contains(w[0]["caption"].(string), "last 7 days") {
		t.Fatalf("sendWidget = %v", w)
	}

	d.handleUpdate(ctx, Update{WidgetQuery: &WidgetQuery{ID: "wq", From: User{ID: 42}, Data: "r:1h"}})
	d.handleUpdate(ctx, Update{WidgetQuery: &WidgetQuery{ID: "wq2", From: User{ID: 5}, Data: "r:1h"}})
	ans := f.calls("answerWidgetQuery")
	if len(ans) != 2 || !strings.Contains(ans[0]["data"].(string), `"r":"1h"`) || ans[1]["data"] != "" {
		t.Errorf("answers = %v", ans)
	}

	// Groups get the text fallback.
	g, fg := newTestDaemon(t, &Config{ChatID: -100500})
	g.sendStats(ctx, Chat{ID: -100500, Type: "supergroup"}, "1h")
	if len(fg.calls("sendWidget")) != 0 || !strings.Contains(fg.calls("sendMessage")[0]["text"].(string), "Stats · last hour") {
		t.Error("group must get the sparkline fallback")
	}
}

func TestParseCommand(t *testing.T) {
	cmd, args := parseCommand("/Logs@my_bot nginx 50")
	if cmd != "/logs" || len(args) != 2 || args[0] != "nginx" {
		t.Errorf("got %q %v", cmd, args)
	}
	if cmd, _ := parseCommand("hello"); cmd != "" {
		t.Error("non-command parsed")
	}
}

func TestParseAccepted(t *testing.T) {
	l, ok := parseAccepted("Accepted publickey for deploy from 2001:db8::5 port 51234 ssh2: ED25519 SHA256:abc")
	if !ok || l.User != "deploy" || l.IP != "2001:db8::5" || l.Method != "publickey" || l.Port != "51234" {
		t.Fatalf("got %+v ok=%v", l, ok)
	}
	if l.message() != "🔐 SSH login: <b>deploy</b> from <code>2001:db8::5</code> (publickey)" {
		t.Errorf("message = %q", l.message())
	}
	for _, line := range []string{
		"Failed password for root from 1.2.3.4 port 22 ssh2",
		"Connection closed by authenticating user root 1.2.3.4 port 22 [preauth]",
	} {
		if _, ok := parseAccepted(line); ok {
			t.Errorf("matched %q", line)
		}
	}
}
