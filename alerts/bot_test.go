package main

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"
)

// botFake records Bot API calls; sends return increasing message ids.
func botFake() *fakeAPI {
	f := &fakeAPI{}
	f.handler = func(n int, method string) (int, string) {
		switch method {
		case "sendMessage", "sendWidget":
			return 200, fmt.Sprintf(`{"ok":true,"result":{"message_id":%d,"date":1,"chat":{"id":42,"type":"private"}}}`, 1000+n)
		case "editMessageText":
			return 200, `{"ok":true,"result":{"message_id":1,"date":1,"chat":{"id":42,"type":"private"}}}`
		}
		return 200, `{"ok":true,"result":true}`
	}
	return f
}

func newTestDaemon(t *testing.T, cfg *Config) (*daemon, *fakeAPI) {
	t.Helper()
	f := botFake()
	tg, _ := newTestClient(t, f)
	if cfg.MetricsDir == "" {
		cfg.MetricsDir = t.TempDir()
	}
	if cfg.StateDir == "" {
		cfg.StateDir = t.TempDir()
	}
	if cfg.MessageTTL == 0 {
		cfg.MessageTTL = 2 * time.Minute
	}
	cfg.ServerName = "srv"
	stubUnitProps(t, map[string]string{"LoadState": "loaded", "ActiveState": "active", "RefuseManualStart": "no"})
	return &daemon{cfg: cfg, tg: tg, ui: tg, botUser: "test_bot", pending: newPendingStore(), store: loadStore(cfg.StateDir)}, f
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

func (f *fakeAPI) methods() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []string
	for _, p := range f.paths {
		out = append(out, p[strings.LastIndex(p, "/")+1:])
	}
	return out
}

func (f *fakeAPI) reset() {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.paths, f.requests = nil, nil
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

func has(list []string, v string) bool {
	for _, x := range list {
		if x == v {
			return true
		}
	}
	return false
}

var privateChat = Chat{ID: 42, Type: "private"}

func privateMsg(text string, user int64) Update {
	return Update{Message: &Message{MessageID: 7, Date: time.Now().Unix(), Chat: privateChat, From: &User{ID: user}, Text: text}}
}

func callbackOn(msgID int64, data string, user int64) Update {
	return Update{CallbackQuery: &CallbackQuery{ID: "cb", From: User{ID: user}, Data: data,
		Message: &Message{MessageID: msgID, Chat: privateChat}}}
}

func openTestPanel(t *testing.T, d *daemon) int64 {
	t.Helper()
	d.handleUpdate(context.Background(), privateMsg("/start", 42))
	p, ok := d.store.panel(42)
	if !ok {
		t.Fatal("no panel stored")
	}
	return p.ID
}

func TestPanelNavigation(t *testing.T) {
	d, f := newTestDaemon(t, &Config{ChatID: 42, ActionsAllowed: true})
	ctx := context.Background()
	panel := openTestPanel(t, d)
	if m := f.methods(); len(m) != 2 || m[0] != "deleteMessage" || m[1] != "sendMessage" {
		t.Fatalf("/start calls = %v", m)
	}
	menu := keyboardData(t, f.calls("sendMessage")[0])
	for _, want := range []string{"v:status", "v:stats", "v:top", "v:svc", "v:updates", "v:bans", "v:help", "a:rb", "v:menu"} {
		if !has(menu, want) {
			t.Errorf("menu lacks %s: %v", want, menu)
		}
	}

	f.reset()
	d.handleUpdate(ctx, callbackOn(panel, "v:status", 42))
	edits := f.calls("editMessageText")
	if len(edits) != 1 || len(f.calls("sendMessage")) != 0 || edits[0]["message_id"].(float64) != float64(panel) {
		t.Fatalf("navigation must edit the panel: %v", f.methods())
	}
	if kb := keyboardData(t, edits[0]); !has(kb, "v:menu") || !has(kb, "v:status") || !has(kb, "v:stats") {
		t.Errorf("status buttons = %v", kb)
	}
	if p, _ := d.store.panel(42); p.Path != "status" || p.Reset <= time.Now().Unix() {
		t.Errorf("panel state = %+v", p)
	}

	// Back from a nested view goes to its parent.
	f.reset()
	d.handleUpdate(ctx, callbackOn(panel, "v:svc/u:ssh.service/logs", 42))
	if kb := keyboardData(t, f.calls("editMessageText")[0]); !has(kb, "v:svc/u:ssh.service") {
		t.Errorf("logs back = %v", kb)
	}

	// A second /start replaces the panel.
	f.reset()
	d.handleUpdate(ctx, privateMsg("/menu", 42))
	dels := f.calls("deleteMessage")
	if len(dels) != 2 || dels[1]["message_id"].(float64) != float64(panel) {
		t.Errorf("old panel not deleted: %v", dels)
	}
	if p, _ := d.store.panel(42); p.ID == panel || p.Path != "menu" {
		t.Errorf("new panel = %+v", p)
	}

	// Outdated buttons from older versions get a toast, never a message.
	f.reset()
	d.handleUpdate(ctx, callbackOn(panel, "m:status", 42))
	if a := f.calls("answerCallbackQuery"); len(a) != 1 || a[0]["show_alert"] != true || len(f.calls("sendMessage")) != 0 {
		t.Errorf("outdated button: %v", f.methods())
	}
}

func TestConfirmFlowInPanel(t *testing.T) {
	d, f := newTestDaemon(t, &Config{ChatID: 42, ActionsAllowed: true, Admins: []int64{77}})
	ctx := context.Background()
	panel := openTestPanel(t, d)
	d.handleUpdate(ctx, callbackOn(panel, "v:bans", 42))

	f.reset()
	d.handleUpdate(ctx, callbackOn(panel, "a:ub:203.0.113.9", 42))
	edits := f.calls("editMessageText")
	if len(edits) != 1 || len(f.calls("sendMessage")) != 0 || !strings.Contains(edits[0]["text"].(string), "Unban 203.0.113.9?") {
		t.Fatalf("confirm view: %v", f.methods())
	}
	kb := keyboardData(t, edits[0])
	if len(kb) != 2 || !strings.HasPrefix(kb[0], "ok:") || !strings.HasPrefix(kb[1], "no:") {
		t.Fatalf("confirm buttons = %v", kb)
	}

	// Another admin cannot confirm someone else's request.
	f.reset()
	d.handleUpdate(ctx, callbackOn(panel, kb[0], 77))
	if a := f.calls("answerCallbackQuery"); len(a) != 1 || a[0]["show_alert"] != true || len(f.calls("editMessageText")) != 0 {
		t.Fatalf("wrong user: %v", f.methods())
	}

	// The requester confirms: progress in the panel, a separate result
	// message with a countdown, then the panel shows the section again.
	f.reset()
	d.handleUpdate(ctx, callbackOn(panel, kb[0], 42))
	d.tasks.Wait() // confirmed actions run in their own goroutine
	if m := f.methods(); strings.Join(m, ",") != "answerCallbackQuery,editMessageText,sendMessage,editMessageText" {
		t.Fatalf("confirm calls = %v", m)
	}
	result := f.calls("sendMessage")[0]
	text := result["text"].(string)
	if !strings.Contains(text, "Unban failed") || !strings.Contains(text, "<i>closes in 2:00  ▰▰▰▰▰▰▰▰▰▰</i>") || !has(keyboardData(t, result), "x") {
		t.Errorf("result = %q", text)
	}
	back := f.calls("editMessageText")[1]
	if back["message_id"].(float64) != float64(panel) || !strings.Contains(back["text"].(string), "Bans") {
		t.Errorf("panel did not return to bans: %v", back["text"])
	}
	tr, ok := d.store.get(42, 1000+3) // sendMessage was the 3rd call
	if !ok || tr.Kind != kindResult || tr.Total != 120 {
		t.Errorf("result not scheduled: %+v %v", tr, ok)
	}

	// A double tap on Confirm: "Already running…", no edit, no second run.
	f.reset()
	d.handleUpdate(ctx, callbackOn(panel, kb[0], 42))
	if a := f.calls("answerCallbackQuery"); len(a) != 1 || !strings.Contains(a[0]["text"].(string), "Already running") || len(f.methods()) != 1 {
		t.Errorf("double tap: %v", f.methods())
	}
}

func TestCancelReturnsToView(t *testing.T) {
	d, f := newTestDaemon(t, &Config{ChatID: 42, ActionsAllowed: true})
	ctx := context.Background()
	panel := openTestPanel(t, d)
	d.handleUpdate(ctx, callbackOn(panel, "v:status", 42))
	d.handleUpdate(ctx, callbackOn(panel, "a:rb", 42))
	kb := keyboardData(t, f.calls("editMessageText")[1])
	f.reset()
	d.handleUpdate(ctx, callbackOn(panel, kb[1], 42))
	edits := f.calls("editMessageText")
	if len(edits) != 1 || !strings.Contains(edits[0]["text"].(string), "<b>Status</b>") || len(f.calls("sendMessage")) != 0 {
		t.Errorf("cancel must return to status: %v", f.methods())
	}
}

func TestTypedCommandOpensWindow(t *testing.T) {
	d, f := newTestDaemon(t, &Config{ChatID: 42, ActionsAllowed: true})
	ctx := context.Background()
	d.handleUpdate(ctx, privateMsg("/status", 42))
	if m := f.methods(); strings.Join(m, ",") != "deleteMessage,sendMessage" || f.calls("deleteMessage")[0]["message_id"].(float64) != 7 {
		t.Fatalf("calls = %v", m)
	}
	id := int64(1002)
	tr, ok := d.store.get(42, id)
	if !ok || tr.Kind != kindTemp || tr.Path != "status" || tr.Root != "status" {
		t.Fatalf("temp = %+v %v", tr, ok)
	}
	kb := keyboardData(t, f.calls("sendMessage")[0])
	if !has(kb, "x") || has(kb, "v:menu") {
		t.Errorf("a window root has ✕ Close and no Menu: %v", kb)
	}

	// Graphs from the window: Back returns to the window root, not the menu.
	d.store.touch(42, id, time.Now().Unix()+5, "")
	f.reset()
	d.handleUpdate(ctx, callbackOn(id, "v:stats", 42))
	if kb := keyboardData(t, f.calls("editMessageText")[0]); !has(kb, "v:status") || has(kb, "v:menu") || has(kb, "x") {
		t.Errorf("stats inside a /status window: %v", kb)
	}
	if tr, _ := d.store.get(42, id); tr.Deadline < time.Now().Add(110*time.Second).Unix() || tr.Path != "stats" || tr.Root != "status" {
		t.Errorf("not extended: %+v", tr)
	}

	// ✕ Close deletes the window.
	f.reset()
	d.handleUpdate(ctx, callbackOn(id, "x", 42))
	if dels := f.calls("deleteMessage"); len(dels) != 1 || dels[0]["message_id"].(float64) != float64(id) {
		t.Errorf("close: %v", f.methods())
	}
	if _, ok := d.store.get(42, id); ok {
		t.Error("closed window still tracked")
	}
}

func TestTypedDockerWindowNavigation(t *testing.T) {
	d, f := newTestDaemon(t, &Config{ChatID: 42})
	ctx := context.Background()
	d.handleUpdate(ctx, privateMsg("/docker", 42))
	id := int64(1002)
	if kb := keyboardData(t, f.calls("sendMessage")[0]); !has(kb, "x") || has(kb, "v:menu") {
		t.Fatalf("/docker root: %v", kb)
	}
	f.reset()
	d.handleUpdate(ctx, callbackOn(id, "v:docker/c:0123456789ab", 42))
	if kb := keyboardData(t, f.calls("editMessageText")[0]); !has(kb, "v:docker") || has(kb, "x") {
		t.Errorf("container: Back to /docker expected: %v", kb)
	}
	f.reset()
	d.handleUpdate(ctx, callbackOn(id, "v:docker/c:0123456789ab/logs", 42))
	if kb := keyboardData(t, f.calls("editMessageText")[0]); !has(kb, "v:docker/c:0123456789ab") {
		t.Errorf("logs: Back to the container expected: %v", kb)
	}
	f.reset()
	d.handleUpdate(ctx, callbackOn(id, "v:docker", 42))
	if kb := keyboardData(t, f.calls("editMessageText")[0]); !has(kb, "x") || has(kb, "v:menu") {
		t.Errorf("back at the root: ✕ Close expected: %v", kb)
	}
	// The root survives a restart (it is persisted).
	if tr, _ := loadStore(d.cfg.StateDir).get(42, id); tr.Root != "docker" {
		t.Errorf("root not persisted: %+v", tr)
	}
}

func TestTypedRebootCancelDeletes(t *testing.T) {
	d, f := newTestDaemon(t, &Config{ChatID: 42, ActionsAllowed: true})
	ctx := context.Background()
	d.handleUpdate(ctx, privateMsg("/reboot", 42))
	s := f.calls("sendMessage")
	if len(s) != 1 || !strings.Contains(s[0]["text"].(string), "Reboot srv?") {
		t.Fatalf("typed reboot: %v", s)
	}
	id := int64(1002)
	kb := keyboardData(t, s[0])
	f.reset()
	d.handleUpdate(ctx, callbackOn(id, kb[1], 42)) // ✕ Cancel
	if m := f.methods(); strings.Join(m, ",") != "answerCallbackQuery,deleteMessage" {
		t.Errorf("cancel must delete the window, got %v", m)
	}
	if _, ok := d.store.get(42, id); ok {
		t.Error("cancelled window still tracked")
	}

	// Confirm in a typed window: progress, result message, window deleted.
	d.handleUpdate(ctx, privateMsg("/unban 203.0.113.9", 42))
	var confirm map[string]interface{}
	for _, c := range f.calls("sendMessage") {
		if strings.Contains(c["text"].(string), "Unban 203.0.113.9?") {
			confirm = c
		}
	}
	kb = keyboardData(t, confirm)
	f.reset()
	win := int64(1000 + 2 + 2) // after the earlier calls: answer, delete, deleteMessage(cmd), sendMessage
	if tr, ok := d.store.get(42, win); !ok || tr.Root != "" || tr.Path != "" {
		t.Fatalf("standalone window = %+v %v", tr, ok)
	}
	d.handleUpdate(ctx, callbackOn(win, kb[0], 42))
	d.tasks.Wait() // confirmed actions run in their own goroutine
	if m := f.methods(); strings.Join(m, ",") != "answerCallbackQuery,editMessageText,sendMessage,deleteMessage" {
		t.Errorf("confirm in a window: %v", m)
	}
	if dels := f.calls("deleteMessage"); len(dels) != 1 || dels[0]["message_id"].(float64) != float64(win) {
		t.Errorf("window not deleted: %v", dels)
	}
}

func TestTypedRestartWindow(t *testing.T) {
	d, f := newTestDaemon(t, &Config{ChatID: 42, ActionsAllowed: true})
	d.handleUpdate(context.Background(), privateMsg("/restart nginx", 42))
	s := f.calls("sendMessage")
	if len(s) != 1 || !strings.Contains(s[0]["text"].(string), "Restart nginx.service?") {
		t.Fatalf("typed action: %v", s)
	}
	if kb := keyboardData(t, s[0]); len(kb) != 2 || !strings.HasPrefix(kb[0], "ok:") || !strings.HasPrefix(kb[1], "no:") {
		t.Errorf("buttons = %v", kb)
	}
}

func TestPermissionsAreToasts(t *testing.T) {
	d, f := newTestDaemon(t, &Config{ChatID: 42, ActionsAllowed: false})
	ctx := context.Background()
	panel := openTestPanel(t, d)
	if has(keyboardData(t, f.calls("sendMessage")[0]), "a:rb") {
		t.Error("reboot button shown with actions disabled")
	}
	f.reset()
	d.handleUpdate(ctx, callbackOn(panel, "a:rb", 42))
	a := f.calls("answerCallbackQuery")
	if len(a) != 1 || a[0]["show_alert"] != true || !strings.Contains(a[0]["text"].(string), "ALLOW_ACTIONS=0") || len(f.methods()) != 1 {
		t.Errorf("refusal must be a toast only: %v", f.methods())
	}
	f.reset()
	d.handleUpdate(ctx, callbackOn(panel, "a:ru:-bad", 42))
	if a := f.calls("answerCallbackQuery"); len(a) != 1 || !strings.Contains(a[0]["text"].(string), "Invalid unit") {
		t.Errorf("validation toast: %v", a)
	}

	// Messages and buttons from other chats are ignored.
	f.reset()
	d.handleUpdate(ctx, Update{Message: &Message{Chat: Chat{ID: 99, Type: "private"}, From: &User{ID: 99}, Text: "/reboot", Date: time.Now().Unix()}})
	if len(f.methods()) != 0 {
		t.Error("message from another chat was handled")
	}
}

func TestRefreshUnchangedIsToast(t *testing.T) {
	d, f := newTestDaemon(t, &Config{ChatID: 42})
	f.handler = func(n int, method string) (int, string) {
		if method == "editMessageText" {
			return 400, `{"ok":false,"error_code":400,"description":"Bad Request: message is not modified: specified new message content and reply markup are exactly the same"}`
		}
		return 200, `{"ok":true,"result":true}`
	}
	d.handleUpdate(context.Background(), callbackOn(5, "v:help", 42))
	if a := f.calls("answerCallbackQuery"); len(a) != 1 || a[0]["text"] != "Up to date" {
		t.Errorf("answers = %v", a)
	}
}

func TestCloseButton(t *testing.T) {
	d, f := newTestDaemon(t, &Config{ChatID: 42})
	d.store.track(tracked{Chat: 42, ID: 55, Kind: kindResult, Deadline: time.Now().Unix() + 100})
	d.handleUpdate(context.Background(), callbackOn(55, "x", 42))
	if len(f.calls("deleteMessage")) != 1 {
		t.Fatal("not deleted")
	}
	if _, ok := d.store.get(42, 55); ok {
		t.Error("still tracked")
	}
}

func TestWidgetsUnavailableAreCached(t *testing.T) {
	d, f := newTestDaemon(t, &Config{ChatID: 42})
	f.handler = func(n int, method string) (int, string) {
		switch method {
		case "sendWidget":
			return 400, `{"ok":false,"error_code":400,"description":"Bad Request: INPUT_MEDIA_WIDGET_NOT_ALLOWED"}`
		case "sendMessage":
			return 200, fmt.Sprintf(`{"ok":true,"result":{"message_id":%d,"chat":{"id":42,"type":"private"}}}`, 1000+n)
		}
		return 200, `{"ok":true,"result":true}`
	}
	ctx := context.Background()
	panel := openTestPanel(t, d)
	d.handleUpdate(ctx, callbackOn(panel, "v:stats:24h", 42))
	if !has(keyboardData(t, f.calls("editMessageText")[0]), "w:24h") {
		t.Fatal("interactive chart button missing in a private chat")
	}
	f.reset()
	d.handleUpdate(ctx, callbackOn(panel, "w:24h", 42))
	if len(f.calls("sendWidget")) != 1 || !d.store.widgetsOff(time.Now()) {
		t.Fatal("widget failure not cached")
	}
	if a := f.calls("answerCallbackQuery"); len(a) != 1 || a[0]["show_alert"] != true {
		t.Errorf("answer = %v", a)
	}
	edits := f.calls("editMessageText")
	if len(edits) != 1 || has(keyboardData(t, edits[0]), "w:24h") || !strings.Contains(edits[0]["text"].(string), "last 24 h") {
		t.Errorf("stats view must drop the button: %v", edits)
	}
	// Cached: no second attempt, and the state survives a restart.
	f.reset()
	d.handleUpdate(ctx, callbackOn(panel, "w:24h", 42))
	if len(f.calls("sendWidget")) != 0 {
		t.Error("sendWidget retried while cached")
	}
	if !loadStore(d.cfg.StateDir).widgetsOff(time.Now()) {
		t.Error("widgets-off not persisted")
	}
}

func TestWidgetQueryAndGroupStats(t *testing.T) {
	d, f := newTestDaemon(t, &Config{ChatID: 42})
	ctx := context.Background()
	d.handleUpdate(ctx, Update{WidgetQuery: &WidgetQuery{ID: "wq", From: User{ID: 42}, Data: "r:1h"}})
	d.handleUpdate(ctx, Update{WidgetQuery: &WidgetQuery{ID: "wq2", From: User{ID: 5}, Data: "r:1h"}})
	ans := f.calls("answerWidgetQuery")
	if len(ans) != 2 || !strings.Contains(ans[0]["data"].(string), `"r":"1h"`) || ans[1]["data"] != "" {
		t.Errorf("answers = %v", ans)
	}

	g, _ := newTestDaemon(t, &Config{ChatID: -100500})
	text, kb, ok := g.render(ctx, "stats:1h", rootPath, viewer{chat: Chat{ID: -100500, Type: "supergroup"}})
	if !ok || !strings.Contains(text, "last hour") {
		t.Fatalf("group stats: %q", text)
	}
	for _, row := range kb.InlineKeyboard {
		for _, b := range row {
			if strings.HasPrefix(b.CallbackData, "w:") {
				t.Error("no widget button in groups")
			}
		}
	}
}

func TestParseCommand(t *testing.T) {
	cmd, target, args := parseCommand("/Logs@my_bot nginx 50")
	if cmd != "/logs" || target != "my_bot" || len(args) != 2 || args[0] != "nginx" {
		t.Errorf("got %q %q %v", cmd, target, args)
	}
	if cmd, _, _ := parseCommand("hello"); cmd != "" {
		t.Error("non-command parsed")
	}
	for cmd, want := range map[string]string{"/status": "status", "/services": "svc", "/stats": "stats:24h", "/nope": "help"} {
		if got := commandPath(cmd, ""); got != want {
			t.Errorf("commandPath(%s) = %s", cmd, got)
		}
	}
	if commandPath("/stats", "week") != "stats:7d" {
		t.Error("stats range")
	}
}

func TestParseAccepted(t *testing.T) {
	l, ok := parseAccepted("Accepted publickey for deploy from 2001:db8::5 port 51234 ssh2: ED25519 SHA256:abc")
	if !ok || l.User != "deploy" || l.IP != "2001:db8::5" || l.Method != "publickey" || l.Port != "51234" {
		t.Fatalf("got %+v ok=%v", l, ok)
	}
	if l.message() != "→ <b>New SSH login</b>\n<code>deploy from 2001:db8::5 · publickey</code>" {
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

// stubUnitProps replaces systemctl show for the restart precheck.
func stubUnitProps(t *testing.T, props map[string]string) {
	old := unitPropsFn
	unitPropsFn = func(context.Context, string, ...string) (map[string]string, error) { return props, nil }
	t.Cleanup(func() { unitPropsFn = old })
}
