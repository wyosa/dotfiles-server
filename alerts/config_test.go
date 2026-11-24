package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func envFrom(m map[string]string) func(string) (string, bool) {
	return func(k string) (string, bool) {
		v, ok := m[k]
		return v, ok
	}
}

func TestParseEnvFile(t *testing.T) {
	values, err := parseEnvFile(`
# comment
TG_BOT_TOKEN="123:abc"
export TG_CHAT_ID = -100123
SERVER_NAME='web 1'
EMPTY=
`)
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]string{"TG_BOT_TOKEN": "123:abc", "TG_CHAT_ID": "-100123", "SERVER_NAME": "web 1", "EMPTY": ""}
	for k, v := range want {
		if values[k] != v {
			t.Errorf("%s = %q, want %q", k, values[k], v)
		}
	}
	if _, err := parseEnvFile("JUSTTEXT"); err == nil || !strings.Contains(err.Error(), "line 1") {
		t.Errorf("want line error, got %v", err)
	}
}

func TestLoadConfig(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.env")
	content := "TG_BOT_TOKEN=123:abc\nTG_CHAT_ID=-100123\nSERVER_NAME=from-file\nALERT_DOCKER=0\nALERT_FAIL2BAN=1\n"
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg, err := loadConfigFrom(path, envFrom(map[string]string{"SERVER_NAME": "from-env", "CHECK_INTERVAL": "120"}))
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Token != "123:abc" || cfg.ChatID != -100123 || !cfg.HasChatID {
		t.Errorf("token/chat: %+v", cfg)
	}
	if cfg.ServerName != "from-env" {
		t.Errorf("env should override file, got %q", cfg.ServerName)
	}
	if cfg.Interval != 2*time.Minute {
		t.Errorf("interval = %s", cfg.Interval)
	}
	if cfg.Docker || !cfg.SSHLogin || !cfg.FailedUnits || !cfg.RebootRequired || !cfg.Commands || cfg.DiskPercent != 90 {
		t.Errorf("flags/defaults: %+v", cfg)
	}
	if cfg.APIURL != defaultAPIURL {
		t.Errorf("api url = %q", cfg.APIURL)
	}
	if err := cfg.requireChat(); err != nil {
		t.Error(err)
	}
}

func TestLoadConfigMissingFile(t *testing.T) {
	cfg, err := loadConfigFrom(filepath.Join(t.TempDir(), "nope.env"), envFrom(map[string]string{"TG_BOT_TOKEN": "1:x"}))
	if err != nil {
		t.Fatal(err)
	}
	if cfg.requireToken() != nil {
		t.Error("token from env expected")
	}
	if cfg.requireChat() == nil {
		t.Error("missing chat id must be an error")
	}
}

func TestLoadConfigInvalid(t *testing.T) {
	for _, env := range []map[string]string{
		{"TG_CHAT_ID": "abc"},
		{"ALERT_DISK_PERCENT": "150"},
		{"ALERT_SSH_LOGIN": "maybe"},
		{"CHECK_INTERVAL": "1s"},
		{"CHECK_INTERVAL": "soon"},
	} {
		if _, err := loadConfigFrom("/nonexistent/config.env", envFrom(env)); err == nil {
			t.Errorf("%v: expected error", env)
		}
	}
}

func TestLoadConfigNewKeys(t *testing.T) {
	cfg, err := loadConfigFrom("/nonexistent/config.env", envFrom(map[string]string{}))
	if err != nil {
		t.Fatal(err)
	}
	if cfg.PingURL != "" || cfg.BackupAge != 26*time.Hour || !cfg.DotfilesUpdates || cfg.DFSRepo != "" {
		t.Errorf("defaults: ping %q, backup age %s, dotfiles %v, repo %q", cfg.PingURL, cfg.BackupAge, cfg.DotfilesUpdates, cfg.DFSRepo)
	}

	cfg, err = loadConfigFrom("/nonexistent/config.env", envFrom(map[string]string{
		"HC_PING_URL":            "https://hc-ping.com/0b5e5d9e-1111-2222-3333-444455556666",
		"ALERT_BACKUP_AGE":       "50h",
		"ALERT_DOTFILES_UPDATES": "0",
		"DFS_REPO":               "/home/me/.dotfiles-server",
	}))
	if err != nil {
		t.Fatal(err)
	}
	if cfg.PingURL != "https://hc-ping.com/0b5e5d9e-1111-2222-3333-444455556666" || cfg.BackupAge != 50*time.Hour ||
		cfg.DotfilesUpdates || cfg.DFSRepo != "/home/me/.dotfiles-server" {
		t.Errorf("values: %+v", cfg)
	}

	for _, off := range []string{"0", "off", "0s", "0h"} {
		cfg, err = loadConfigFrom("/nonexistent/config.env", envFrom(map[string]string{"ALERT_BACKUP_AGE": off}))
		if err != nil || cfg.BackupAge != 0 {
			t.Errorf("ALERT_BACKUP_AGE=%s: %v, %s", off, err, cfg.BackupAge)
		}
	}
}

func TestLoadConfigNewKeysInvalid(t *testing.T) {
	for _, env := range []map[string]string{
		{"HC_PING_URL": "hc-ping.com/uuid"},
		{"HC_PING_URL": "ftp://hc-ping.com/uuid"},
		{"HC_PING_URL": "https://"},
		{"ALERT_BACKUP_AGE": "30m"},
		{"ALERT_BACKUP_AGE": "soon"},
		{"ALERT_DOTFILES_UPDATES": "sometimes"},
		{"DFS_REPO": "dotfiles-server"},
		{"TG_ADMINS": "0"}, // messages without a sender come from user 0
		{"TG_ADMINS": "7,-5"},
	} {
		if _, err := loadConfigFrom("/nonexistent/config.env", envFrom(env)); err == nil {
			t.Errorf("%v: expected error", env)
		}
	}
}
