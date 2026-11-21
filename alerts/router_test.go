package main

import (
	"context"
	"reflect"
	"strings"
	"testing"
)

func TestParsePath(t *testing.T) {
	cases := map[string]struct {
		key    string
		params []string
	}{
		"menu":                       {"menu", []string{""}},
		"stats:24h":                  {"stats", []string{"24h"}},
		"docker/c:3f2a9c1b7e44/logs": {"docker/c/logs", []string{"", "3f2a9c1b7e44", ""}},
		"svc/u:getty@tty1.service":   {"svc/u", []string{"", "getty@tty1.service"}},
		"svc/u:a:b.service/logs:50":  {"svc/u/logs", []string{"", "a:b.service", "50"}},
	}
	for path, want := range cases {
		key, params, ok := parsePath(path)
		if !ok || key != want.key || !reflect.DeepEqual(params, want.params) {
			t.Errorf("parsePath(%q) = %q %q %v", path, key, params, ok)
		}
	}
	for _, bad := range []string{"", "/", "a//b", ":x"} {
		if _, _, ok := parsePath(bad); ok {
			t.Errorf("parsePath(%q) accepted", bad)
		}
	}
}

func TestParentPath(t *testing.T) {
	for path, want := range map[string]string{
		"menu": "", "status": "menu", "stats:7d": "menu",
		"docker/c:abc": "docker", "docker/c:abc/logs": "docker/c:abc",
		"svc/u:nginx.service/logs:50": "svc/u:nginx.service",
	} {
		if got := parentPath(path); got != want {
			t.Errorf("parentPath(%q) = %q, want %q", path, got, want)
		}
	}
	if navData(strings.Repeat("x", 63)) != "" || navData("svc") != "v:svc" {
		t.Error("navData length check")
	}
}

// Every route renders, and every button's data fits Telegram's 64 bytes.
func TestAllRoutesRender(t *testing.T) {
	d, _ := newTestDaemon(t, &Config{ChatID: 42, ActionsAllowed: true})
	paths := []string{"menu", "status", "stats", "stats:1h", "stats:7d", "top", "docker", "docker/c:0123456789ab",
		"docker/c:0123456789ab/logs", "svc", "svc/u:ssh.service", "svc/u:ssh.service/logs:5", "updates", "backup", "bans", "help"}
	for key := range routes {
		found := false
		for _, p := range paths {
			if k, _, _ := parsePath(p); k == key {
				found = true
			}
		}
		if !found {
			t.Errorf("route %q has no test path", key)
		}
	}
	for _, p := range paths {
		text, kb, ok := d.render(context.Background(), p, rootPath, viewer{chat: privateChat, user: 42})
		if !ok || text == "" || kb == nil {
			t.Errorf("%s: ok=%v text=%q", p, ok, text)
			continue
		}
		var data []string
		for _, row := range kb.InlineKeyboard {
			for _, b := range row {
				if len(b.CallbackData) == 0 || len(b.CallbackData) > callbackMaxLen {
					t.Errorf("%s: bad callback data %q", p, b.CallbackData)
				}
				data = append(data, b.CallbackData)
			}
		}
		parent := parentPath(p)
		if parent != "" && !has(data, "v:"+parent) {
			t.Errorf("%s: no Back to %s in %v", p, parent, data)
		}
		if p == "menu" && (!has(data, "v:help") || len(data) < 8) {
			t.Errorf("menu grid = %v", data)
		}
		if utf16Len(text) > telegramMaxLen {
			t.Errorf("%s: text too long", p)
		}
	}
	if _, _, ok := d.render(context.Background(), "nope/x", rootPath, viewer{chat: privateChat, user: 42}); ok {
		t.Error("unknown path rendered")
	}
	// Invalid parameters render an error view rather than running commands.
	if text, _, _ := d.render(context.Background(), "svc/u:-x", rootPath, viewer{chat: privateChat, user: 42}); !strings.Contains(text, "Invalid unit") {
		t.Errorf("invalid unit: %q", text)
	}
	if text, _, _ := d.render(context.Background(), "docker/c:$(id)", rootPath, viewer{chat: privateChat, user: 42}); !strings.Contains(text, "Invalid container") {
		t.Errorf("invalid container: %q", text)
	}
}
