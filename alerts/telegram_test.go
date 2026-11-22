package main

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"
)

const testToken = "123456:SECRET-token"

type fakeAPI struct {
	mu       sync.Mutex
	requests []map[string]interface{}
	paths    []string
	handler  func(n int, method string) (int, string)
}

func (f *fakeAPI) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	body, _ := io.ReadAll(r.Body)
	var params map[string]interface{}
	_ = json.Unmarshal(body, &params)
	f.mu.Lock()
	f.requests = append(f.requests, params)
	f.paths = append(f.paths, r.URL.Path)
	n := len(f.requests)
	f.mu.Unlock()
	method := r.URL.Path[strings.LastIndex(r.URL.Path, "/")+1:]
	status, resp := f.handler(n, method)
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_, _ = io.WriteString(w, resp)
}

func newTestClient(t *testing.T, f *fakeAPI) (*Telegram, *[]time.Duration) {
	t.Helper()
	srv := httptest.NewServer(f)
	t.Cleanup(srv.Close)
	tg := newTelegram(&Config{APIURL: srv.URL, Token: testToken})
	var waits []time.Duration
	tg.wait = func(_ context.Context, d time.Duration) error {
		waits = append(waits, d)
		return nil
	}
	return tg, &waits
}

func TestSendMessage(t *testing.T) {
	f := &fakeAPI{handler: func(int, string) (int, string) { return 200, `{"ok":true,"result":{}}` }}
	tg, _ := newTestClient(t, f)
	if err := sendText(tg, -100123, "<b>hi</b>"); err != nil {
		t.Fatal(err)
	}
	if f.paths[0] != "/bot"+testToken+"/sendMessage" {
		t.Errorf("path = %s", f.paths[0])
	}
	p := f.requests[0]
	if p["chat_id"].(float64) != -100123 || p["text"] != "<b>hi</b>" || p["parse_mode"] != "HTML" || p["disable_web_page_preview"] != true {
		t.Errorf("params = %v", p)
	}
}

func TestSendMessageRetries5xx(t *testing.T) {
	f := &fakeAPI{handler: func(n int, _ string) (int, string) {
		if n < 3 {
			return 502, `bad gateway`
		}
		return 200, `{"ok":true,"result":{}}`
	}}
	tg, waits := newTestClient(t, f)
	if err := sendText(tg, 1, "x"); err != nil {
		t.Fatal(err)
	}
	if len(f.requests) != 3 || len(*waits) != 2 || (*waits)[0] != time.Second || (*waits)[1] != 2*time.Second {
		t.Errorf("requests=%d waits=%v", len(f.requests), *waits)
	}
}

func TestSendMessage429(t *testing.T) {
	f := &fakeAPI{handler: func(n int, _ string) (int, string) {
		if n == 1 {
			return 429, `{"ok":false,"error_code":429,"description":"Too Many Requests: retry after 7","parameters":{"retry_after":7}}`
		}
		return 200, `{"ok":true,"result":{}}`
	}}
	tg, waits := newTestClient(t, f)
	if err := sendText(tg, 1, "x"); err != nil {
		t.Fatal(err)
	}
	if len(*waits) != 1 || (*waits)[0] != 7*time.Second {
		t.Errorf("waits = %v", *waits)
	}
}

func TestSendMessageGivesUp(t *testing.T) {
	f := &fakeAPI{handler: func(int, string) (int, string) { return 500, `{"ok":false,"error_code":500,"description":"Internal"}` }}
	tg, _ := newTestClient(t, f)
	err := sendText(tg, 1, "x")
	var apiErr *APIError
	if !errors.As(err, &apiErr) || apiErr.Code != 500 {
		t.Fatalf("err = %v", err)
	}
	if len(f.requests) != 1+maxSendRetries {
		t.Errorf("requests = %d", len(f.requests))
	}
}

func TestSendMessageNoRetryOn4xx(t *testing.T) {
	f := &fakeAPI{handler: func(int, string) (int, string) {
		return 400, `{"ok":false,"error_code":400,"description":"Bad Request: chat not found"}`
	}}
	tg, _ := newTestClient(t, f)
	err := sendText(tg, 1, "x")
	if err == nil || !strings.Contains(err.Error(), "chat not found") || len(f.requests) != 1 {
		t.Errorf("err=%v requests=%d", err, len(f.requests))
	}
}

func TestSendMessagePlainFallback(t *testing.T) {
	f := &fakeAPI{handler: func(n int, _ string) (int, string) {
		if n == 1 {
			return 400, `{"ok":false,"error_code":400,"description":"Bad Request: can't parse entities: unclosed tag"}`
		}
		return 200, `{"ok":true,"result":{}}`
	}}
	tg, _ := newTestClient(t, f)
	if err := sendText(tg, 1, "<b>disk &lt;90%</b"); err != nil {
		t.Fatal(err)
	}
	p := f.requests[1]
	if _, ok := p["parse_mode"]; ok || p["text"] != "disk <90%</b" {
		t.Errorf("fallback params = %v", p)
	}
}

func TestErrorsDoNotLeakToken(t *testing.T) {
	srv := httptest.NewServer(http.NotFoundHandler())
	url := srv.URL
	srv.Close() // connection refused
	tg := newTelegram(&Config{APIURL: url, Token: testToken})
	tg.wait = func(context.Context, time.Duration) error { return nil }
	err := sendText(tg, 1, "x")
	if err == nil || strings.Contains(err.Error(), "SECRET") {
		t.Errorf("err = %v", err)
	}
	if _, err := tg.GetMe(context.Background()); err == nil || strings.Contains(err.Error(), "SECRET") {
		t.Errorf("getMe err = %v", err)
	}
}

func TestGetMe(t *testing.T) {
	f := &fakeAPI{handler: func(int, string) (int, string) {
		return 200, `{"ok":true,"result":{"id":1,"is_bot":true,"first_name":"Alerts","username":"my_alerts_bot"}}`
	}}
	tg, _ := newTestClient(t, f)
	me, err := tg.GetMe(context.Background())
	if err != nil || me.Username != "my_alerts_bot" {
		t.Errorf("me=%+v err=%v", me, err)
	}
}

func TestGetUpdatesAndChats(t *testing.T) {
	f := &fakeAPI{handler: func(int, string) (int, string) {
		return 200, `{"ok":true,"result":[
			{"update_id":10,"message":{"message_id":1,"date":1,"chat":{"id":42,"type":"private","username":"alice","first_name":"Alice"},"text":"/start"}},
			{"update_id":11,"message":{"message_id":2,"date":1,"chat":{"id":42,"type":"private","first_name":"Alice"},"text":"hi"}},
			{"update_id":12,"my_chat_member":{"chat":{"id":-100777,"type":"supergroup","title":"Ops"}}},
			{"update_id":13,"channel_post":{"message_id":3,"date":1,"chat":{"id":-100888,"type":"channel","title":"Alerts"}}},
			{"update_id":14,"message":{"message_id":4,"date":1,"chat":{"id":7,"type":"private","first_name":"Bob","last_name":"B"}}}
		]}`
	}}
	tg, _ := newTestClient(t, f)
	updates, err := tg.GetUpdates(context.Background(), 0, 0, allowedUpdates)
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := f.requests[0]["offset"]; ok {
		t.Error("offset must not be sent when 0")
	}
	var got []string
	for _, c := range uniqueChats(updates) {
		got = append(got, c.displayName())
	}
	want := "@alice|Ops|Alerts|Bob B"
	if strings.Join(got, "|") != want {
		t.Errorf("chats = %q, want %q", strings.Join(got, "|"), want)
	}
}

func TestTruncateMessage(t *testing.T) {
	short := "<b>ok</b>"
	if truncateMessage(short, telegramMaxLen) != short {
		t.Error("short message changed")
	}
	long := alertText("<pre>" + strings.Repeat("😀 a &amp; b\n", 1000) + "</pre>")
	got := truncateMessage(long, telegramMaxLen)
	if n := utf16Len(got); n > telegramMaxLen {
		t.Errorf("length %d > %d", n, telegramMaxLen)
	}
	if !strings.HasSuffix(got, "…</pre>") {
		t.Errorf("tags not closed: %q", got[len(got)-30:])
	}
	if strings.Count(got, "<pre>") != strings.Count(got, "</pre>") {
		t.Error("unbalanced pre")
	}
	trimmed := strings.TrimSuffix(got, "…</pre>")
	if i := strings.LastIndex(trimmed, "&"); i > strings.LastIndex(trimmed, ";") {
		t.Errorf("cut inside an entity: %q", trimmed[len(trimmed)-20:])
	}
}

// sendText sends a plain message without a keyboard.
func sendText(tg *Telegram, chatID int64, text string) error {
	_, err := tg.Send(context.Background(), chatID, text, nil)
	return err
}
