package main

import (
	"context"
	"errors"
	"fmt"
	"log"
	"os"
	"reflect"
	"sort"
	"strings"
	"sync"
	"time"
)

const (
	diskHysteresis  = 5 // resolve a disk alert below threshold-5%
	restartingGrace = 5 // checks without a new restart before a crash loop counts as over
	unitGrace       = 2 // clean checks before a failed unit counts as recovered
)

type daemon struct {
	cfg     *Config
	tg      *Telegram // background: alerts, results, the scheduler
	ui      *Telegram // handlers: gives up on long 429 waits instead of blocking
	botUser string    // our @username, from getMe
	pending *pendingStore
	store   *store         // panels, deletion schedule (STATE_DIR)
	tasks   sync.WaitGroup // background handlers and watchers

	restarts map[string]restartTrack // docker RestartCount per container (monitor goroutine only)

	watchMu        sync.Mutex
	backupWatching bool

	checkErrs map[string]string // last logged error per check (monitor goroutine only)

	foreignMu sync.Mutex
	foreign   map[int64]bool // chats whose ignored updates were logged

	pinger   *pinger       // HC_PING_URL heartbeat; nil when off
	dotfiles dotfilesState // DFS_REPO update check
}

func newDaemon(cfg *Config) *daemon {
	tg := newTelegram(cfg)
	ui := *tg
	ui.maxWait = handlerMaxWait
	return &daemon{cfg: cfg, tg: tg, ui: &ui, pending: newPendingStore(), store: loadStore(cfg.StateDir), pinger: newPinger(cfg.PingURL)}
}

// Problem is an active alert condition, identified by Key.
type Problem struct {
	Key        string
	Alert      string // HTML line sent when the problem appears
	Resolved   string // HTML line sent when it clears
	ClearAfter int    // consecutive clean checks needed to resolve (default 1)
	Level      int    // severity; a higher level than the one reported alerts again
}

type check struct {
	name   string
	prefix string // every key the check produces starts with it
	run    func(ctx context.Context, active map[string]Problem) (checkOutput, error)
}

type checkOutput struct {
	problems []Problem
	resolved map[string]string // current "resolved" text by key, if it depends on fresh data
}

// simpleCheck adapts a check whose resolved texts are fixed at detection.
func simpleCheck(f func(context.Context, map[string]Problem) ([]Problem, error)) func(context.Context, map[string]Problem) (checkOutput, error) {
	return func(ctx context.Context, active map[string]Problem) (checkOutput, error) {
		p, err := f(ctx, active)
		return checkOutput{problems: p}, err
	}
}

type checkResult struct {
	prefix   string
	problems []Problem
	resolved map[string]string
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
			old, was := st.active[p.Key]
			switch {
			case !was, p.Level > old.Level:
				alerts = append(alerts, p) // new, or escalated
			case old.Level > p.Level:
				// Each level is reported once on the way up: remember the highest.
				p.Level, p.Alert = old.Level, old.Alert
			}
			next.active[p.Key] = p
		}
		for k, p := range st.active {
			if !strings.HasPrefix(k, r.prefix) || current[k] {
				continue
			}
			misses := st.misses[k] + 1
			if misses >= p.ClearAfter {
				if text, ok := r.resolved[k]; ok {
					p.Resolved = text
				}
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

// alertItems lists new problems first, then resolved ones.
func alertItems(alerts, resolved []Problem) []string {
	items := make([]string, 0, len(alerts)+len(resolved))
	for _, p := range alerts {
		if p.Alert != "" {
			items = append(items, p.Alert)
		}
	}
	// Some problems clear silently (empty Resolved).
	for _, p := range resolved {
		if p.Resolved != "" {
			items = append(items, p.Resolved)
		}
	}
	return items
}

func (d *daemon) checks() []check {
	var cs []check
	if d.cfg.DiskPercent > 0 {
		threshold := d.cfg.DiskPercent
		cs = append(cs, check{"disk", "disk:", func(_ context.Context, active map[string]Problem) (checkOutput, error) {
			disks, err := listDisks()
			if err != nil {
				return checkOutput{}, err
			}
			return diskCheck(disks, threshold, active), nil
		}}, check{"inodes", "inodes:", func(_ context.Context, active map[string]Problem) (checkOutput, error) {
			disks, err := listDisks()
			if err != nil {
				return checkOutput{}, err
			}
			return inodeCheck(disks, threshold, active), nil
		}})
	}
	if d.cfg.FailedUnits {
		cs = append(cs, check{"failed units", "unit:", simpleCheck(checkUnits)})
	}
	if d.cfg.RebootRequired {
		cs = append(cs, check{"reboot required", "reboot", simpleCheck(checkReboot)})
	}
	if d.cfg.Docker {
		cs = append(cs, check{"docker", "docker:", d.checkDocker})
	}
	if d.cfg.BackupAge > 0 {
		cs = append(cs, check{"backup age", "backup:", d.checkBackupAge})
	}
	if d.cfg.DotfilesUpdates && d.cfg.DFSRepo != "" {
		cs = append(cs, check{"dotfiles updates", "dotfiles:", d.checkDotfiles})
	}
	return cs
}

// monitorLoop runs the checks every CHECK_INTERVAL; the heartbeat ping
// follows each round, so it stops when the monitor hangs.
func (d *daemon) monitorLoop(ctx context.Context) {
	d.sendStartup(ctx)
	if ctx.Err() != nil {
		return
	}
	d.pingAlive(ctx)
	checks := d.checks()
	if len(checks) == 0 && d.pinger == nil && !d.cfg.SSHLogin && !d.cfg.OOM {
		return // nothing to check, ping or resend
	}
	var state alertState
	if len(checks) > 0 {
		state = d.loadAlertState()
	}
	ticker := time.NewTicker(d.cfg.Interval)
	defer ticker.Stop()
	for {
		// Queued alerts (SSH logins, OOM kills that failed to send) go first.
		d.flushPendingAlerts(ctx)
		if len(checks) > 0 {
			state = d.runChecks(ctx, checks, state)
		}
		d.pingAlive(ctx)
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
		out, err := c.run(ctx, st.active)
		if ctx.Err() != nil {
			return st
		}
		d.logCheckError(c.name, err)
		results = append(results, checkResult{prefix: c.prefix, problems: out.problems, resolved: out.resolved, err: err})
	}
	alerts, resolved, next := diffState(st, results)
	if items := alertItems(alerts, resolved); len(items) > 0 {
		if _, err := d.postAlert(ctx, items...); err != nil {
			log.Printf("send alerts: %v", err)
			return st // all again next round: problems are kept as one state
		}
	}
	d.saveAlertState(next)
	return next
}

// ── Persistence ────────────────────────────────────────────

var bootIDFile = "/proc/sys/kernel/random/boot_id"

func currentBootID() string {
	data, _ := os.ReadFile(bootIDFile)
	return strings.TrimSpace(string(data))
}

// loadAlertState restores the active problems, so a restart neither repeats
// them nor forgets to report the ones that cleared meanwhile. After a reboot
// a still-present reboot-required flag is a new one: it is reported again.
func (d *daemon) loadAlertState() alertState {
	st := newAlertState()
	boot := currentBootID()
	d.store.read(func(bs *botState) {
		for k, p := range bs.Alerts {
			st.active[k] = p.Problem
			if p.Misses > 0 {
				st.misses[k] = p.Misses
			}
		}
		if bs.BootID != "" && bs.BootID != boot {
			if required, _, _ := rebootRequired(); required {
				delete(st.active, "reboot")
				delete(st.misses, "reboot")
			}
		}
	})
	d.store.update(func(bs *botState) { bs.BootID = boot })
	return st
}

func (d *daemon) saveAlertState(st alertState) {
	saved := map[string]savedProblem{}
	for k, p := range st.active {
		saved[k] = savedProblem{Problem: p, Misses: st.misses[k]}
	}
	var same bool
	d.store.read(func(bs *botState) {
		same = reflect.DeepEqual(bs.Alerts, saved) || (len(bs.Alerts) == 0 && len(saved) == 0)
	})
	if !same {
		d.store.update(func(bs *botState) { bs.Alerts = saved })
	}
}

// maxPendingAlerts bounds the retry queue: a flood of events while Telegram
// is unreachable must not grow the state file without limit.
const maxPendingAlerts = 100

// queueAlert keeps an alert that could not be sent; the monitor retries it.
// A full queue drops its oldest alerts.
func (d *daemon) queueAlert(item string) {
	dropped := 0
	d.store.update(func(bs *botState) {
		bs.PendingAlerts = append(bs.PendingAlerts, item)
		if n := len(bs.PendingAlerts) - maxPendingAlerts; n > 0 {
			bs.PendingAlerts = append([]string(nil), bs.PendingAlerts[n:]...)
			dropped = n
		}
	})
	if dropped > 0 {
		log.Printf("alert queue full (%d): dropped the %d oldest", maxPendingAlerts, dropped)
	}
}

func (d *daemon) flushPendingAlerts(ctx context.Context) {
	var items []string
	d.store.read(func(bs *botState) { items = append(items, bs.PendingAlerts...) })
	if len(items) == 0 {
		return
	}
	sent, err := d.postAlert(ctx, items...)
	if err != nil {
		log.Printf("send queued alerts: %v", err)
	}
	if sent > 0 {
		d.store.update(func(bs *botState) { bs.PendingAlerts = withoutSent(bs.PendingAlerts, items[:sent]) })
	}
}

// withoutSent removes the sent items from the front of the queue. While they
// were being sent, the oldest of them may have been dropped already.
func withoutSent(queue, sent []string) []string {
	for k := 0; k < len(sent); k++ {
		rest := sent[k:]
		if len(queue) >= len(rest) && equalStrings(queue[:len(rest)], rest) {
			return queue[len(rest):]
		}
	}
	return queue
}

func equalStrings(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

// logCheckError logs a check error only when it changes, to avoid log spam.
func (d *daemon) logCheckError(name string, err error) {
	if errors.Is(err, errNoResultYet) {
		return
	}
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

// startupMessage explains the start from the last heartbeat: the same boot
// (a service restart) or no history is just "Monitoring is ON"; a new boot
// after a clean stop is a reboot, otherwise a crash or power loss. Downtime
// runs from the last sign of life to the boot.
func startupMessage(prev alive, boot string, now time.Time, up time.Duration) string {
	if prev.Last == 0 || prev.Boot == "" || boot == "" || prev.Boot == boot {
		return alert("●", "Monitoring is ON")
	}
	bootTime := now.Add(-up)
	if prev.Stop != 0 && prev.Stop >= prev.Last {
		return alert("●", "Server is back online", "down "+formatDown(bootTime.Sub(time.Unix(prev.Stop, 0)))+" · rebooted")
	}
	return alert("▲", "Server restarted unexpectedly", "down ~"+formatDown(bootTime.Sub(time.Unix(prev.Last, 0)))+" · power loss or crash")
}

func formatDown(d time.Duration) string {
	switch {
	case d < time.Minute:
		return "under a minute"
	case d < time.Hour:
		return fmt.Sprintf("%d min", int(d.Minutes()))
	case d < 24*time.Hour:
		return fmt.Sprintf("%d h %d min", int(d.Hours()), int(d.Minutes())%60)
	}
	return fmt.Sprintf("%d d %d h", int(d.Hours())/24, int(d.Hours())%24)
}

// heartbeat records that the daemon is alive in this boot.
func (d *daemon) heartbeat(now time.Time) {
	boot := currentBootID()
	d.store.update(func(st *botState) { st.Alive.Boot, st.Alive.Last = boot, now.Unix() })
}

// markCleanStop records a clean shutdown (SIGTERM), so the next boot is
// reported as a reboot rather than a crash.
func (d *daemon) markCleanStop(now time.Time) {
	d.store.update(func(st *botState) { st.Alive.Stop = now.Unix() })
}

// sendStartup announces the daemon (or why the server was down), retrying
// until the network is up. A permanent API error (bad token or chat) is only
// logged.
func (d *daemon) sendStartup(ctx context.Context) {
	var prev alive
	d.store.read(func(st *botState) { prev = st.Alive })
	up, _ := readUptime()
	now := time.Now()
	boot := currentBootID()
	msg := startupMessage(prev, boot, now, up)
	d.store.update(func(st *botState) { st.Alive = alive{Boot: boot, Last: now.Unix()} })
	delay := 5 * time.Second
	for {
		_, err := d.postAlert(ctx, msg)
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

// Disk levels: 1 at the threshold ("almost full"), 2 at 95% ("nearly
// full"), 3 at 99% or under 1 GiB free on filesystems of 10 GiB or more
// ("full"). Each is reported once on the way up; the alert resolves below
// threshold-5%. Inodes use the same levels.
const (
	gib           = 1 << 30
	nearlyFullPct = 95
	fullPct       = 99
	bigDiskBytes  = 10 * gib
	lowFreeBytes  = 1 * gib
)

func diskLevel(pct int, avail, total uint64, threshold int) int {
	switch {
	case pct >= fullPct || (total >= bigDiskBytes && avail < lowFreeBytes):
		return 3
	case pct >= nearlyFullPct && pct >= threshold:
		return 2
	case pct >= threshold:
		return 1
	}
	return 0
}

func inodeLevel(pct, threshold int) int {
	switch {
	case pct >= fullPct:
		return 3
	case pct >= nearlyFullPct && pct >= threshold:
		return 2
	case pct >= threshold:
		return 1
	}
	return 0
}

// levelProblem keeps a problem while its level is above 0 or, once
// reported, until usage drops below threshold-5 (level 0 then).
func levelProblem(key string, level, pct, threshold int, active map[string]Problem, make func(level int) Problem) (Problem, bool) {
	_, was := active[key]
	if level == 0 && !(was && pct >= threshold-diskHysteresis) {
		return Problem{}, false
	}
	p := make(level)
	p.Level = level
	return p, true
}

func diskProblems(disks []Disk, threshold int, active map[string]Problem) []Problem {
	var out []Problem
	for _, dk := range disks {
		level := diskLevel(dk.UsedPct, dk.Avail, dk.Total, threshold)
		if p, ok := levelProblem("disk:"+dk.Mount, level, dk.UsedPct, threshold, active, func(l int) Problem { return diskProblem(dk, l) }); ok {
			out = append(out, p)
		}
	}
	return out
}

// diskCheck: resolved texts use the current usage; a disk that vanished is
// "no longer mounted" rather than "OK again".
func diskCheck(disks []Disk, threshold int, active map[string]Problem) checkOutput {
	out := checkOutput{problems: diskProblems(disks, threshold, active), resolved: map[string]string{}}
	present := map[string]bool{}
	for _, dk := range disks {
		present["disk:"+dk.Mount] = true
		out.resolved["disk:"+dk.Mount] = diskProblem(dk, 0).Resolved
	}
	for k := range active {
		if strings.HasPrefix(k, "disk:") && !present[k] {
			out.resolved[k] = alert("○", "Disk no longer mounted", strings.TrimPrefix(k, "disk:"))
		}
	}
	return out
}

// inodeCheck is diskCheck for inode usage (filesystems without inode
// counts are skipped).
func inodeCheck(disks []Disk, threshold int, active map[string]Problem) checkOutput {
	out := checkOutput{resolved: map[string]string{}}
	present := map[string]bool{}
	for _, dk := range disks {
		if dk.Files == 0 {
			continue
		}
		key, pct := "inodes:"+dk.Mount, dk.InodePct()
		present[key] = true
		out.resolved[key] = inodeProblem(dk, 0).Resolved
		if p, ok := levelProblem(key, inodeLevel(pct, threshold), pct, threshold, active, func(l int) Problem { return inodeProblem(dk, l) }); ok {
			out.problems = append(out.problems, p)
		}
	}
	for k := range active {
		if strings.HasPrefix(k, "inodes:") && !present[k] {
			out.resolved[k] = alert("○", "Disk no longer mounted", strings.TrimPrefix(k, "inodes:"))
		}
	}
	return out
}

// Alert texts: a plain-language headline, then technical details in <code>.

func diskProblem(dk Disk, level int) Problem {
	sym, head := "▲", "Disk is almost full"
	switch level {
	case 2:
		head = "Disk is nearly full"
	case 3:
		sym, head = "✗", "Disk is full"
	}
	return Problem{
		Key:      "disk:" + dk.Mount,
		Alert:    alert(sym, head, fmt.Sprintf("%s · %d%% used · %s free", dk.Mount, dk.UsedPct, compactSize(float64(dk.Avail)))),
		Resolved: alert("✓", "Disk space is OK again", fmt.Sprintf("%s · %d%% used", dk.Mount, dk.UsedPct)),
	}
}

func inodeProblem(dk Disk, level int) Problem {
	sym, head := "▲", "Disk is running out of inodes"
	switch level {
	case 2:
		head = "Disk is nearly out of inodes"
	case 3:
		sym, head = "✗", "Disk is out of inodes"
	}
	return Problem{
		Key:      "inodes:" + dk.Mount,
		Alert:    alert(sym, head, fmt.Sprintf("%s · %d%% inodes used", dk.Mount, dk.InodePct())),
		Resolved: alert("✓", "Inodes are OK again", fmt.Sprintf("%s · %d%% inodes used", dk.Mount, dk.InodePct())),
	}
}

// unitProblem: failed units resolve after unitGrace clean checks (timers
// flap between failed and inactive); "no longer failed" because a reset or a
// finished oneshot clears it too.
func unitProblem(u string) Problem {
	what, logs := "A unit", "/logs "+u
	if strings.HasSuffix(u, ".service") {
		what, logs = "A service", "/logs "+strings.TrimSuffix(u, ".service")
	}
	thing := strings.ToLower(what[2:])
	return Problem{
		Key:        "unit:" + u,
		Alert:      alert("✗", what+" has failed", u, logs),
		Resolved:   alert("✓", strings.ToUpper(thing[:1])+thing[1:]+" is no longer failed", u),
		ClearAfter: unitGrace,
	}
}

func rebootProblem(pkgs []string) Problem {
	return Problem{
		Key:      "reboot",
		Alert:    alert("↯", "Reboot needed to finish updates", fitList(pkgs, ", ", 32)),
		Resolved: alert("✓", "Reboot no longer needed"),
	}
}

func dockerProblem(name string, restarting bool) Problem {
	if restarting {
		return Problem{
			Key:      "docker:restarting:" + name,
			Alert:    alert("▲", "Container keeps restarting", name),
			Resolved: alert("✓", "Container is stable again", name),
		}
	}
	return Problem{
		Key:      "docker:unhealthy:" + name,
		Alert:    alert("▲", "Container is unhealthy", name),
		Resolved: alert("✓", "Container is healthy again", name),
	}
}

func containerStopped(name string) string { return alert("○", "Container stopped", name) }

func checkUnits(ctx context.Context, _ map[string]Problem) ([]Problem, error) {
	units, err := failedUnits(ctx)
	if err != nil {
		return nil, err
	}
	out := make([]Problem, 0, len(units))
	for _, u := range units {
		out = append(out, unitProblem(u))
	}
	return out, nil
}

func checkReboot(_ context.Context, _ map[string]Problem) ([]Problem, error) {
	required, pkgs, err := rebootRequired()
	if err != nil || !required {
		return nil, err
	}
	return []Problem{rebootProblem(pkgs)}, nil
}

// restartTrack follows a container's RestartCount between checks.
type restartTrack struct {
	count, quiet int
}

// checkDocker reports running containers that are unhealthy (stopped ones
// keep their last health status) and crash loops (RestartCount growing).
func (d *daemon) checkDocker(ctx context.Context, active map[string]Problem) (checkOutput, error) {
	if !hasCommand("docker") {
		return checkOutput{}, nil
	}
	states, err := dockerStates(ctx)
	if err != nil {
		return checkOutput{}, err
	}
	if d.restarts == nil {
		d.restarts = map[string]restartTrack{}
	}
	return dockerCheck(states, d.restarts, active), nil
}

// dockerCheck is the pure part of checkDocker; tracks is updated in place.
func dockerCheck(states []containerState, tracks map[string]restartTrack, active map[string]Problem) checkOutput {
	out := checkOutput{resolved: map[string]string{}}
	seen := map[string]bool{}
	for _, c := range states {
		seen[c.Name] = true
		if c.Running && c.Health == "unhealthy" {
			out.problems = append(out.problems, dockerProblem(c.Name, false))
		} else if !c.Running {
			out.resolved["docker:unhealthy:"+c.Name] = containerStopped(c.Name)
		}
		prev, known := tracks[c.Name]
		switch {
		case !known:
			prev = restartTrack{count: c.Restarts, quiet: restartingGrace} // baseline
		case c.Restarts > prev.count:
			prev = restartTrack{count: c.Restarts}
		default:
			prev.quiet++
		}
		tracks[c.Name] = prev
		key := "docker:restarting:" + c.Name
		_, wasActive := active[key]
		switch {
		case prev.quiet < restartingGrace || (wasActive && c.Restarting):
			out.problems = append(out.problems, dockerProblem(c.Name, true))
		case wasActive && !c.Running:
			out.resolved[key] = containerStopped(c.Name)
		}
	}
	for name := range tracks {
		if !seen[name] {
			delete(tracks, name)
		}
	}
	for k := range active {
		if !strings.HasPrefix(k, "docker:") {
			continue
		}
		name := k[strings.LastIndex(k, ":")+1:]
		if !seen[name] {
			out.resolved[k] = containerStopped(name) // removed
		}
	}
	return out
}
