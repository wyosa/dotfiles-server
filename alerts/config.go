package main

import (
	"errors"
	"fmt"
	"net"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

const (
	defaultConfigPath = "/etc/server-alerts/config.env"
	defaultAPIURL     = "https://api.telegram.org"
	defaultStateDir   = "/var/lib/server-alerts"
	minCheckInterval  = 5 * time.Second
)

// Config holds the bot settings from config.env and the environment.
type Config struct {
	Path           string
	Token          string
	ChatID         int64
	HasChatID      bool
	APIURL         string
	ServerName     string
	SSHLogin       bool
	DiskPercent    int // 0 disables the disk check
	FailedUnits    bool
	RebootRequired bool
	Docker         bool
	OOM            bool
	Commands       bool // answer bot commands (getUpdates polling)
	Interval       time.Duration

	ActionsAllowed  bool    // reboot, restarts, updates, backup, unban
	Admins          []int64 // extra user ids allowed to run actions
	MetricsDir      string
	MetricsInterval time.Duration

	StateDir   string        // panel id, deletion schedule, spool
	MessageTTL time.Duration // bot messages are deleted after this; 0 keeps them
	AlertTTL   time.Duration // alerts are deleted after this; 0 keeps them

	PingURL         string        // dead man's switch (healthchecks.io), pinged every check; "" = off
	BackupAge       time.Duration // alert when the last successful backup is older; 0 = off
	DotfilesUpdates bool          // alert on new upstream commits of DFSRepo
	DFSRepo         string        // dotfiles-server checkout; "" = no update check
}

func configPath(flagValue string) string {
	if flagValue != "" {
		return flagValue
	}
	if p := os.Getenv("SERVER_ALERTS_CONFIG"); p != "" {
		return p
	}
	return defaultConfigPath
}

func loadConfig(path string) (*Config, error) {
	return loadConfigFrom(path, os.LookupEnv)
}

func loadConfigFrom(path string, lookupEnv func(string) (string, bool)) (*Config, error) {
	values := map[string]string{}
	data, err := os.ReadFile(path)
	switch {
	case err == nil:
		if values, err = parseEnvFile(string(data)); err != nil {
			return nil, fmt.Errorf("%s: %w", path, err)
		}
	case errors.Is(err, os.ErrNotExist):
		// Fine: everything may come from the environment.
	default:
		return nil, err
	}

	get := func(key string) string {
		if v, ok := lookupEnv(key); ok && v != "" {
			return v
		}
		return values[key]
	}

	cfg := &Config{
		Path:       path,
		Token:      strings.TrimSpace(get("TG_BOT_TOKEN")),
		ServerName: strings.TrimSpace(get("SERVER_NAME")),
	}
	if cfg.StateDir = strings.TrimSpace(get("STATE_DIR")); cfg.StateDir == "" {
		cfg.StateDir = defaultStateDir
	}
	if cfg.MetricsDir = strings.TrimSpace(get("METRICS_DIR")); cfg.MetricsDir == "" {
		cfg.MetricsDir = filepath.Join(cfg.StateDir, "metrics")
	}
	if cfg.ServerName == "" {
		if cfg.ServerName, err = os.Hostname(); err != nil || cfg.ServerName == "" {
			cfg.ServerName = "server"
		}
	}
	if v := strings.TrimSpace(get("TG_CHAT_ID")); v != "" {
		id, err := strconv.ParseInt(v, 10, 64)
		if err != nil {
			return nil, fmt.Errorf("TG_CHAT_ID: %q is not a number", v)
		}
		cfg.ChatID, cfg.HasChatID = id, true
	}

	p := valueParser{get: get}
	cfg.APIURL = p.apiURL("TG_API_URL")
	cfg.SSHLogin = p.bool("ALERT_SSH_LOGIN", true)
	cfg.DiskPercent = p.percent("ALERT_DISK_PERCENT", 90)
	if cfg.DiskPercent > 0 && cfg.DiskPercent < 10 && p.err == nil {
		// Alerts resolve 5 points below the threshold, so it must leave room.
		p.setErr("ALERT_DISK_PERCENT", strconv.Itoa(cfg.DiskPercent), "0 (off) or 10-100")
	}
	cfg.FailedUnits = p.bool("ALERT_FAILED_UNITS", true)
	cfg.RebootRequired = p.bool("ALERT_REBOOT_REQUIRED", true)
	cfg.Docker = p.bool("ALERT_DOCKER", true)
	cfg.OOM = p.bool("ALERT_OOM", true)
	cfg.Commands = p.bool("TG_COMMANDS", true)
	cfg.Interval = p.duration("CHECK_INTERVAL", time.Minute, minCheckInterval)
	cfg.ActionsAllowed = p.bool("ALLOW_ACTIONS", true)
	cfg.Admins = p.ids("TG_ADMINS")
	cfg.MetricsInterval = p.duration("METRICS_INTERVAL", time.Minute, time.Second)
	cfg.MessageTTL = p.ttl("MESSAGE_TTL", 2*time.Minute)
	cfg.AlertTTL = p.ttl("ALERT_TTL", 0)
	cfg.PingURL = p.httpURL("HC_PING_URL")
	cfg.BackupAge = p.offDuration("ALERT_BACKUP_AGE", 26*time.Hour, time.Hour)
	cfg.DotfilesUpdates = p.bool("ALERT_DOTFILES_UPDATES", true)
	if cfg.DFSRepo = strings.TrimSpace(get("DFS_REPO")); cfg.DFSRepo != "" && !filepath.IsAbs(cfg.DFSRepo) {
		p.setErr("DFS_REPO", cfg.DFSRepo, "an absolute path")
	}
	if p.err != nil {
		return nil, p.err
	}
	return cfg, nil
}

func (c *Config) requireToken() error {
	if c.Token == "" {
		return fmt.Errorf("TG_BOT_TOKEN is not set (config: %s)", c.Path)
	}
	return nil
}

// isAdmin: the owner of the private chat, or a user listed in TG_ADMINS.
func (c *Config) isAdmin(userID int64, chatType string) bool {
	if chatType == "private" && userID == c.ChatID {
		return true
	}
	for _, id := range c.Admins {
		if id == userID {
			return true
		}
	}
	return false
}

// canQuery: who may load stats through the widget (it lives in the private chat).
func (c *Config) canQuery(userID int64) bool {
	return c.isAdmin(userID, "private")
}

func (c *Config) requireChat() error {
	if err := c.requireToken(); err != nil {
		return err
	}
	if !c.HasChatID {
		return fmt.Errorf("TG_CHAT_ID is not set (config: %s)", c.Path)
	}
	return nil
}

// parseEnvFile parses KEY=VALUE lines with # comments and optional quotes.
func parseEnvFile(data string) (map[string]string, error) {
	values := map[string]string{}
	for i, line := range strings.Split(data, "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		line = strings.TrimPrefix(line, "export ")
		key, value, ok := strings.Cut(line, "=")
		key = strings.TrimSpace(key)
		if !ok || key == "" {
			return nil, fmt.Errorf("line %d: expected KEY=VALUE", i+1)
		}
		values[key] = unquote(strings.TrimSpace(value))
	}
	return values, nil
}

func unquote(v string) string {
	if len(v) >= 2 && (v[0] == '"' || v[0] == '\'') && v[len(v)-1] == v[0] {
		return v[1 : len(v)-1]
	}
	return v
}

// valueParser parses optional typed values and keeps the first error.
type valueParser struct {
	get func(string) string
	err error
}

func (p *valueParser) setErr(key, value, want string) {
	if p.err == nil {
		p.err = fmt.Errorf("%s: %q is not %s", key, value, want)
	}
}

func (p *valueParser) bool(key string, def bool) bool {
	v := strings.ToLower(strings.TrimSpace(p.get(key)))
	switch v {
	case "":
		return def
	case "1", "true", "yes", "on":
		return true
	case "0", "false", "no", "off":
		return false
	}
	p.setErr(key, v, "a boolean (1/0)")
	return def
}

func (p *valueParser) percent(key string, def int) int {
	v := strings.TrimSpace(p.get(key))
	if v == "" {
		return def
	}
	n, err := strconv.Atoi(strings.TrimSuffix(v, "%"))
	if err != nil || n < 0 || n > 100 {
		p.setErr(key, v, "a percentage 0-100")
		return def
	}
	return n
}

func (p *valueParser) ids(key string) []int64 {
	var ids []int64
	for _, f := range strings.FieldsFunc(p.get(key), func(r rune) bool { return r == ',' || r == ' ' || r == '\t' }) {
		id, err := strconv.ParseInt(f, 10, 64)
		if err != nil {
			p.setErr(key, f, "a numeric Telegram user id")
			return nil
		}
		ids = append(ids, id)
	}
	return ids
}

// ttl parses a lifetime: a duration of at least 10s, or 0/off to keep forever.
func (p *valueParser) ttl(key string, def time.Duration) time.Duration {
	return p.offDuration(key, def, 10*time.Second)
}

// offDuration parses a duration of at least minimum, or 0/off (returns 0).
func (p *valueParser) offDuration(key string, def, minimum time.Duration) time.Duration {
	switch strings.ToLower(strings.TrimSpace(p.get(key))) {
	case "0", "off", "no", "never":
		return 0
	}
	return p.duration(key, def, minimum)
}

// httpURL parses an optional http(s) URL; "" means not set.
func (p *valueParser) httpURL(key string) string {
	v := strings.TrimSpace(p.get(key))
	if v == "" {
		return ""
	}
	u, err := url.Parse(v)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		p.setErr(key, v, "an http(s) URL")
		return ""
	}
	return v
}

// apiURL: every request path carries the bot token, so the Bot API must be
// reached over https; plain http only to a server on this machine.
func (p *valueParser) apiURL(key string) string {
	v := strings.TrimRight(strings.TrimSpace(p.get(key)), "/")
	if v == "" {
		return defaultAPIURL
	}
	u, err := url.Parse(v)
	if err != nil || u.Host == "" || !(u.Scheme == "https" || u.Scheme == "http" && isLoopbackHost(u.Hostname())) {
		p.setErr(key, v, "an https URL (http only for localhost)")
		return defaultAPIURL
	}
	return v
}

func isLoopbackHost(host string) bool {
	if strings.EqualFold(host, "localhost") {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

func (p *valueParser) duration(key string, def, minimum time.Duration) time.Duration {
	v := strings.TrimSpace(p.get(key))
	if v == "" {
		return def
	}
	d, err := time.ParseDuration(v)
	if err != nil {
		// A bare number means seconds.
		n, nerr := strconv.Atoi(v)
		if nerr != nil {
			p.setErr(key, v, "a duration like 60s or 5m")
			return def
		}
		d = time.Duration(n) * time.Second
	}
	if d < minimum {
		p.setErr(key, v, "at least "+minimum.String())
		return def
	}
	return d
}
