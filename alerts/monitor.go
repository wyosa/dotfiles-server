package main

import (
	"context"
	"errors"
	"fmt"
	"log"
	"sort"
	"strings"
	"sync"
	"time"
)

const (
	diskHysteresis  = 5 // resolve a disk alert below threshold-5%
	bootWindow      = 10 * time.Minute
	restartingGrace = 5 // checks without "restarting" before resolving
)

type daemon struct {
	cfg     *Config
	tg      *Telegram
	pending *pendingStore
	tasks   sync.WaitGroup // background handlers and watchers

	checkErrs map[string]string // last logged error per check (monitor goroutine only)
}

func newDaemon(cfg *Config) *daemon {
	return &daemon{cfg: cfg, tg: newTelegram(cfg), pending: newPendingStore()}
}

func (d *daemon) send(ctx context.Context, body string) error {
	return d.tg.SendMessage(ctx, d.cfg.ChatID, formatMessage(d.cfg.ServerName, body))
}

// Problem is an active alert condition, identified by Key.
type Problem struct {
	Key        string
	Alert      string // HTML line sent when the problem appears
	Resolved   string // HTML line sent when it clears
	ClearAfter int    // consecutive clean checks needed to resolve (default 1)
}

type check struct {
	name   string
	prefix string // every key the check produces starts with it
	run    func(ctx context.Context, active map[string]Problem) ([]Problem, error)
}

type checkResult struct {
	prefix   string
	problems []Problem
	err      error
}

type alertState struct {
	active map[string]Problem
	misses map[string]int // clean checks seen for active problems
}

func newAlertState() alertState {
	return alertState{active: map[string]Problem{}, misses: map[string]int{}}
}

// diffState compares check results with the active problems. A failed check
// keeps its problems as they were.
func diffState(st alertState, results []checkResult) (alerts, resolved []Problem, next alertState) {
	next = newAlertState()
	for _, r := range results {
		if r.err != nil {
			for k, p := range st.active {
				if strings.HasPrefix(k, r.prefix) {
					next.active[k] = p
					if m, ok := st.misses[k]; ok {
						next.misses[k] = m
					}
				}
			}
			continue
		}
		current := map[string]bool{}
		for _, p := range r.problems {
			current[p.Key] = true
			next.active[p.Key] = p
			if _, ok := st.active[p.Key]; !ok {
				alerts = append(alerts, p)
			}
		}
		for k, p := range st.active {
			if !strings.HasPrefix(k, r.prefix) || current[k] {
				continue
			}
			misses := st.misses[k] + 1
			if misses >= p.ClearAfter {
				resolved = append(resolved, p)
				continue
			}
			next.active[k] = p
			next.misses[k] = misses
		}
	}
	sort.Slice(resolved, func(i, j int) bool { return resolved[i].Key < resolved[j].Key })
	return alerts, resolved, next
}

func alertMessage(alerts, resolved []Problem) string {
	lines := make([]string, 0, len(alerts)+len(resolved))
	for _, p := range alerts {
		lines = append(lines, p.Alert)
	}
	for _, p := range resolved {
		lines = append(lines, p.Resolved)
	}
	return strings.Join(lines, "\n")
}

func (d *daemon) checks() []check {
	var cs []check
	if d.cfg.DiskPercent > 0 {
		threshold := d.cfg.DiskPercent
		cs = append(cs, check{"disk", "disk:", func(_ context.Context, active map[string]Problem) ([]Problem, error) {
			disks, err := listDisks()
			if err != nil {
				return nil, err
			}
			return diskProblems(disks, threshold, active), nil
		}})
	}
	if d.cfg.FailedUnits {
		cs = append(cs, check{"failed units", "unit:", checkUnits})
	}
	if d.cfg.RebootRequired {
		cs = append(cs, check{"reboot required", "reboot", checkReboot})
	}
	if d.cfg.Docker {
		cs = append(cs, check{"docker", "docker:", checkDocker})
	}
	return cs
}

func (d *daemon) monitorLoop(ctx context.Context) {
	d.sendStartup(ctx)
	checks := d.checks()
	if len(checks) == 0 || ctx.Err() != nil {
		return
	}
	state := newAlertState()
	ticker := time.NewTicker(d.cfg.Interval)
	defer ticker.Stop()
	for {
		state = d.runChecks(ctx, checks, state)
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}

// runChecks runs every check once and sends one message with all changes.
// If sending fails, the old state is kept so the changes are sent next time.
func (d *daemon) runChecks(ctx context.Context, checks []check, st alertState) alertState {
	results := make([]checkResult, 0, len(checks))
	for _, c := range checks {
		problems, err := c.run(ctx, st.active)
		if ctx.Err() != nil {
			return st
		}
		d.logCheckError(c.name, err)
		results = append(results, checkResult{prefix: c.prefix, problems: problems, err: err})
	}
	alerts, resolved, next := diffState(st, results)
	if len(alerts) == 0 && len(resolved) == 0 {
		return next
	}
	if err := d.send(ctx, alertMessage(alerts, resolved)); err != nil {
		log.Printf("send alerts: %v", err)
		return st
	}
	return next
}

// logCheckError logs a check error only when it changes, to avoid log spam.
func (d *daemon) logCheckError(name string, err error) {
	if d.checkErrs == nil {
		d.checkErrs = map[string]string{}
	}
	prev, had := d.checkErrs[name]
	switch {
	case err == nil && had:
		delete(d.checkErrs, name)
		log.Printf("check %s: ok again", name)
	case err != nil && err.Error() != prev:
		d.checkErrs[name] = err.Error()
		log.Printf("check %s: %v", name, err)
	}
}

// sendStartup announces the daemon (or a fresh boot), retrying until the
// network is up. A permanent API error (bad token or chat) is only logged.
func (d *daemon) sendStartup(ctx context.Context) {
	msg := "🟢 server-alerts started"
	if up, err := readUptime(); err == nil && up < bootWindow {
		msg = "🔄 Server booted (uptime " + formatDuration(up) + ")"
	}
	delay := 5 * time.Second
	for {
		err := d.send(ctx, msg)
		if err == nil || ctx.Err() != nil {
			return
		}
		var apiErr *APIError
		if errors.As(err, &apiErr) && apiErr.Code >= 400 && apiErr.Code < 500 && apiErr.Code != 429 {
			log.Printf("startup message: %v (check TG_BOT_TOKEN / TG_CHAT_ID)", err)
			return
		}
		log.Printf("startup message: %v (retry in %s)", err, delay)
		if sleepCtx(ctx, delay) != nil {
			return
		}
		if delay *= 2; delay > 5*time.Minute {
			delay = 5 * time.Minute
		}
	}
}

// ── Checks ─────────────────────────────────────────────────

func diskProblems(disks []Disk, threshold int, active map[string]Problem) []Problem {
	var out []Problem
	for _, dk := range disks {
		key := "disk:" + dk.Mount
		_, was := active[key]
		if dk.UsedPct >= threshold || (was && dk.UsedPct >= threshold-diskHysteresis) {
			out = append(out, Problem{
				Key:      key,
				Alert:    fmt.Sprintf("💾 Disk <code>%s</code>: %d%% used, %s free", esc(dk.Mount), dk.UsedPct, humanBytes(dk.Avail)),
				Resolved: fmt.Sprintf("✅ Disk <code>%s</code>: usage back below %d%%", esc(dk.Mount), threshold-diskHysteresis),
			})
		}
	}
	return out
}

func checkUnits(ctx context.Context, _ map[string]Problem) ([]Problem, error) {
	units, err := failedUnits(ctx)
	if err != nil {
		return nil, err
	}
	out := make([]Problem, 0, len(units))
	for _, u := range units {
		out = append(out, Problem{
			Key:      "unit:" + u,
			Alert:    "❌ Failed unit: <code>" + esc(u) + "</code>",
			Resolved: "✅ Unit <code>" + esc(u) + "</code> is no longer failed",
		})
	}
	return out, nil
}

func checkReboot(_ context.Context, _ map[string]Problem) ([]Problem, error) {
	required, pkgs, err := rebootRequired()
	if err != nil || !required {
		return nil, err
	}
	alert := "🔄 Reboot required"
	if len(pkgs) > 0 {
		alert += ": <code>" + esc(joinCapped(pkgs, 10, ", ")) + "</code>"
	}
	return []Problem{{Key: "reboot", Alert: alert, Resolved: "✅ Reboot no longer required"}}, nil
}

func checkDocker(ctx context.Context, _ map[string]Problem) ([]Problem, error) {
	if !hasCommand("docker") {
		return nil, nil
	}
	unhealthy, err := dockerNames(ctx, "health=unhealthy")
	if err != nil {
		return nil, err
	}
	restarting, err := dockerNames(ctx, "status=restarting")
	if err != nil {
		return nil, err
	}
	var out []Problem
	for _, n := range unhealthy {
		out = append(out, Problem{
			Key:      "docker:unhealthy:" + n,
			Alert:    "🐳 Container <code>" + esc(n) + "</code> is unhealthy",
			Resolved: "✅ Container <code>" + esc(n) + "</code> is no longer unhealthy",
		})
	}
	for _, n := range restarting {
		out = append(out, Problem{
			Key:      "docker:restarting:" + n,
			Alert:    "🐳 Container <code>" + esc(n) + "</code> is restarting",
			Resolved: "✅ Container <code>" + esc(n) + "</code> is no longer restarting",
			// A crash loop is "running" between restarts; don't flap.
			ClearAfter: restartingGrace,
		})
	}
	return out, nil
}
