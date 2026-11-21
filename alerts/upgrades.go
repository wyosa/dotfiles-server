package main

import (
	"context"
	"errors"
	"log"
	"os"
	"path/filepath"
	"strings"
	"time"
)

const (
	defaultUpgradesLog = "/var/log/unattended-upgrades/unattended-upgrades.log"
	upgradesStateFile  = "upgrades-last-run" // in STATE_DIR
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

// message returns the report alert, or false when there is nothing to report.
// A pending reboot is not mentioned: the daemon's own alert covers it.
func (r upgradeRun) message() (string, bool) {
	if r.DryRun {
		return "", false
	}
	pkgs := fitList(r.Packages, " ", 32)
	firstErr := ""
	if len(r.Errors) > 0 {
		firstErr = clip(r.Errors[0], 34)
	}
	var text string
	switch {
	case len(r.Packages) > 0 && len(r.Errors) > 0:
		text = alert("▲", "Some updates failed", pkgs, firstErr)
	case len(r.Packages) > 0 && r.Success:
		text = alert("↓", "Security updates installed", pkgs)
	case len(r.Packages) > 0:
		text = alert("▲", "Updates did not finish", pkgs)
	case len(r.Errors) > 0:
		text = alert("▲", "Updates failed", firstErr)
	default:
		return "", false
	}
	return text, true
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
	statePath := c.fs.String("state", "", "file remembering the last reported run (default STATE_DIR/"+upgradesStateFile+"; off: report every time)")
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
	body, ok := run.message()
	if !ok {
		return 0
	}
	switch *statePath {
	case "":
		*statePath = filepath.Join(cfg.StateDir, upgradesStateFile)
	case "off":
		*statePath = ""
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
	if err := sendOneShotAlert(ctx, cfg, body); err != nil {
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
