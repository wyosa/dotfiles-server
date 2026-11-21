package main

import (
	"context"
	"errors"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"strings"
	"time"
)

const (
	defaultUpgradesLog   = "/var/log/unattended-upgrades/unattended-upgrades.log"
	defaultUpgradesState = "/var/lib/server-alerts/upgrades-last-run"
	maxErrorLines        = 10
)

// upgradeRun is the last run found in unattended-upgrades.log.
type upgradeRun struct {
	Start    string // the "Starting unattended upgrades script" line, identifies the run
	Packages []string
	Errors   []string
	Success  bool
	DryRun   bool
}

func parseUpgradeRun(data string) (upgradeRun, bool) {
	lines := strings.Split(data, "\n")
	start := -1
	for i, l := range lines {
		if strings.Contains(l, "Starting unattended upgrades script") {
			start = i
		}
	}
	if start < 0 {
		return upgradeRun{}, false
	}
	r := upgradeRun{Start: strings.TrimSpace(lines[start])}
	seen := map[string]bool{}
	for _, l := range lines[start+1:] {
		switch {
		case strings.Contains(l, "Option --dry-run given"):
			r.DryRun = true
		case strings.Contains(l, "Packages that will be upgraded:"):
			_, list, _ := strings.Cut(l, "Packages that will be upgraded:")
			for _, p := range strings.Fields(list) {
				if !seen[p] {
					seen[p] = true
					r.Packages = append(r.Packages, p)
				}
			}
		case strings.Contains(l, "All upgrades installed"):
			r.Success = true
		case strings.Contains(l, " ERROR "):
			_, msg, _ := strings.Cut(l, " ERROR ")
			r.Errors = append(r.Errors, strings.TrimSpace(msg))
		}
	}
	return r, true
}

// message returns the report body, or false when there is nothing to report.
func (r upgradeRun) message(reboot bool) (string, bool) {
	if r.DryRun {
		return "", false
	}
	var b strings.Builder
	switch {
	case len(r.Packages) > 0:
		fmt.Fprintf(&b, "📦 Unattended upgrades: %s\n<code>%s</code>\n", plural(len(r.Packages), "package"), esc(strings.Join(r.Packages, " ")))
		switch {
		case len(r.Errors) > 0:
			b.WriteString("⚠️ Errors:\n" + errorBlock(r.Errors))
		case r.Success:
			b.WriteString("✅ All upgrades installed")
		default:
			b.WriteString("⚠️ The run did not report completion (interrupted?)")
		}
	case len(r.Errors) > 0:
		b.WriteString("⚠️ Unattended upgrades failed:\n" + errorBlock(r.Errors))
	default:
		return "", false
	}
	if reboot {
		b.WriteString("\n🔄 Reboot required")
	}
	return b.String(), true
}

func errorBlock(errs []string) string {
	shown := errs
	if len(shown) > maxErrorLines {
		shown = shown[len(shown)-maxErrorLines:]
	}
	lines := make([]string, len(shown))
	for i, e := range shown {
		if len(e) > 300 {
			e = e[:300] + "…"
		}
		lines[i] = e
	}
	return "<pre>" + esc(strings.Join(lines, "\n")) + "</pre>"
}

func readReportedRun(path string) string {
	data, err := os.ReadFile(path)
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(data))
}

func writeReportedRun(path, start string) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	return os.WriteFile(path, []byte(start+"\n"), 0o644)
}

func cmdUpgradesReport(args []string) int {
	c := newCLI("upgrades-report")
	logPath := c.fs.String("log", defaultUpgradesLog, "unattended-upgrades log file")
	statePath := c.fs.String("state", defaultUpgradesState, "file remembering the last reported run (empty: report every time)")
	cfg, code := c.parse(args)
	if cfg == nil {
		return code
	}

	data, err := os.ReadFile(*logPath)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return 0
		}
		fail(err)
		return 1
	}
	run, ok := parseUpgradeRun(string(data))
	if !ok {
		return 0
	}
	reboot, _, _ := rebootRequired()
	body, ok := run.message(reboot)
	if !ok {
		return 0
	}
	if *statePath != "" && readReportedRun(*statePath) == run.Start {
		return 0 // this run was already reported
	}

	if err := cfg.requireChat(); err != nil {
		fail(err)
		return 1
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	if err := newTelegram(cfg).SendMessage(ctx, cfg.ChatID, formatMessage(cfg.ServerName, body)); err != nil {
		fail(err)
		return 1
	}
	if *statePath != "" {
		if err := writeReportedRun(*statePath, run.Start); err != nil {
			log.Printf("warning: cannot save %s: %v", *statePath, err)
		}
	}
	return 0
}
