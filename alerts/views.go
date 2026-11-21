package main

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"
)

// Views: each returns the message text and its own buttons; the router adds
// Back/Refresh. Action buttons ("a:…") appear only with ALLOW_ACTIONS=1.
//
// Layout rules (phones show ~32 monospace / ~40 proportional characters):
// title "◉ <b>Status</b> · <i>host</i>", a blank line, the content, an
// optional <i> footer. Aligned tables go in one <pre>; single values in
// <code>; charts are inline <code> lines. Symbols are monochrome only (see
// symbols_test.go for the allowed set).

const (
	maxBanList      = 50
	maxListButtons  = 10
	maxUpdatesShown = 30
	defaultLogLines = 30
	maxLogLines     = 100
	topRows         = 8
)

var (
	aptStampFile    = "/var/lib/apt/periodic/update-success-stamp"
	watchedServices = []string{"ssh.service", "docker.service", "fail2ban.service", "ufw.service", "unattended-upgrades.service", "server-backup.timer", "server-alerts.service"}
	containerIDRe   = regexp.MustCompile(`^[0-9a-f]{12,64}$`)
)

// head is the view title: "◉ <b>Status</b>".
func (d *daemon) head(symbol, name string) string {
	return title(symbol, name)
}

func updated() string {
	return "<i>updated " + time.Now().Format("15:04") + "</i>"
}

func (d *daemon) actionButton(text string, a action) (InlineButton, bool) {
	if !d.cfg.ActionsAllowed {
		return InlineButton{}, false
	}
	data := a.callbackData()
	return button(text, data), data != ""
}

// ── Menu ───────────────────────────────────────────────────

func (d *daemon) viewMenu(ctx context.Context, r viewReq) view {
	// 🖥️ test-server (updated 18:12) — uptime and load live in Status.
	lines := []string{serverIcon + " <b>" + esc(d.cfg.ServerName) + "</b> (<i>updated " + time.Now().Format("15:04") + "</i>)"}

	var gauges []string
	gauge := func(name string, pct float64) {
		gauges = append(gauges, fmt.Sprintf("<code>%-4s %s %4s</code>", name, bar(pct, 5, "■", "□"), formatPct(pct)))
	}
	if cpu, ok := d.currentCPU(); ok {
		gauge("cpu", cpu)
	}
	if data, err := os.ReadFile(procMeminfo); err == nil {
		if mem, _, err := memSwapPercent(string(data)); err == nil {
			gauge("ram", mem)
		}
	}
	if disk, err := diskUsage("/"); err == nil {
		gauge("disk", float64(disk.UsedPct))
	}
	if len(gauges) > 0 {
		lines = append(lines, "")
		lines = append(lines, gauges...)
	}

	var state []string
	if units, err := failedUnits(ctx); err == nil {
		if len(units) == 0 {
			state = append(state, "✓ all services running")
		} else {
			state = append(state, "✗ "+plural(len(units), "failed unit"))
		}
	}
	if req, _, _ := rebootRequired(); req {
		state = append(state, "↯ reboot required")
	}
	lines = append(lines, "")
	lines = append(lines, state...)

	buttons := []InlineButton{button("◉ Status", "v:status"), button("∿ Graphs", "v:stats"), button("≡ Top", "v:top"), button("◈ Services", "v:svc")}
	if hasCommand("docker") {
		buttons = append(buttons, button("⊞ Docker", "v:docker"))
	}
	buttons = append(buttons, button("↓ Updates", "v:updates"))
	if fileExists(backupBin) {
		buttons = append(buttons, button("⊡ Backup", "v:backup"))
	}
	buttons = append(buttons, button("⊘ Bans", "v:bans"), button("? Help", "v:help"))
	rows := chunkButtons(buttons, 2)
	// The router adds ↻ Refresh; the destructive action sits next to it.
	if rb, ok := d.actionButton("↯ Reboot", action{kind: actReboot}); ok {
		rows = append(rows, []InlineButton{rb})
	}
	return view{text: strings.Join(lines, "\n"), rows: rows}
}

// ── Status and graphs ──────────────────────────────────────

func (d *daemon) viewStatus(ctx context.Context, r viewReq) view {
	text := d.head("◉", "Status") + "\n\n" + renderStatus(collectStatus(ctx), htmlFmt, d.cfg.DiskPercent) + "\n" + updated()
	return view{text: text, rows: [][]InlineButton{{button("∿ Graphs", "v:stats")}}}
}

func (d *daemon) viewStats(ctx context.Context, r viewReq) view {
	spec, ok := findRange(r.param(0))
	if !ok {
		spec, _ = findRange("24h")
	}
	s := loadSeries(d.cfg.MetricsDir, spec, time.Now())
	var ranges []InlineButton
	for _, rs := range rangeSpecs {
		label := rs.Name
		if rs.Name == spec.Name {
			label = "• " + label + " •"
		}
		ranges = append(ranges, button(label, "v:stats:"+rs.Name))
	}
	rows := [][]InlineButton{ranges}
	if r.chat.Type == "private" && d.widgetsAvailable() {
		rows = append(rows, []InlineButton{button("◫ Interactive", "w:"+spec.Name)})
	}
	return view{text: statsText(s, htmlFmt), rows: rows}
}

// ── Top ────────────────────────────────────────────────────

type procRow struct {
	PID, Comm string
	CPU, Mem  float64
	RSS       uint64 // KiB
}

// parsePS parses `ps -eo pid,comm,%cpu,%mem,rss --no-headers`.
func parsePS(out string) []procRow {
	var rows []procRow
	for _, line := range strings.Split(out, "\n") {
		f := strings.Fields(line)
		if len(f) < 5 {
			continue
		}
		n := len(f)
		cpu, err1 := strconv.ParseFloat(f[n-3], 64)
		mem, err2 := strconv.ParseFloat(f[n-2], 64)
		rss, err3 := strconv.ParseUint(f[n-1], 10, 64)
		if err1 != nil || err2 != nil || err3 != nil {
			continue
		}
		comm := strings.Join(f[1:n-3], " ")
		if comm == "ps" {
			continue
		}
		rows = append(rows, procRow{PID: f[0], Comm: comm, CPU: cpu, Mem: mem, RSS: rss})
	}
	return rows
}

// procTable renders aligned rows: command, cpu %, memory (numbers right-aligned).
func procTable(rows []procRow) []string {
	lines := []string{fmt.Sprintf("%-15s %5s %7s", "process", "cpu", "memory")}
	for i, r := range rows {
		if i == topRows {
			break
		}
		lines = append(lines, fmt.Sprintf("%-15s %4.0f%% %7s", clip(r.Comm, 15), r.CPU, humanBytes(r.RSS*1024)))
	}
	return lines
}

func (d *daemon) viewTop(ctx context.Context, r viewReq) view {
	parts := []string{d.head("≡", "Top"), ""}
	for _, t := range []struct{ title, sort string }{{"by cpu", "-%cpu"}, {"by memory", "-rss"}} {
		out, err := runCmd(ctx, "ps", "-eo", "pid,comm,%cpu,%mem,rss", "--sort="+t.sort, "--no-headers")
		if err != nil {
			parts = append(parts, "▲ "+esc(shortErr(err)))
			break
		}
		parts = append(parts, "<b>"+t.title+"</b>", pre(procTable(parsePS(out))))
	}
	parts = append(parts, "<i>cpu: average over process lifetime</i>")
	return view{text: strings.Join(parts, "\n")}
}

// ── Docker ─────────────────────────────────────────────────

type container struct {
	ID, Name, Status, State string
}

func parseContainers(out string) []container {
	var cs []container
	for _, line := range strings.Split(strings.TrimSpace(out), "\n") {
		f := strings.Split(line, "\t")
		if len(f) == 4 {
			cs = append(cs, container{ID: f[0], Name: f[1], Status: f[2], State: f[3]})
		}
	}
	return cs
}

// mark is the container's state symbol: ● running, ○ stopped, ▲ trouble.
func (c container) mark() string {
	switch {
	case strings.Contains(c.Status, "unhealthy"), c.State == "restarting", c.State == "dead":
		return "▲"
	case c.State == "running":
		return "●"
	}
	return "○"
}

var (
	parenRe = regexp.MustCompile(`\s*\([^)]*\)`)
	unitsRe = strings.NewReplacer("about a minute", "1m", "about an hour", "1h", "less than a second", "0s",
		" seconds", "s", " second", "s", " minutes", "m", " minute", "m", " hours", "h", " hour", "h",
		" days", "d", " day", "d", " weeks", "w", " week", "w", " months", "mo", " month", "mo")
)

// shortStatus turns "Up 3 days (healthy)" into "up 3d" and
// "Exited (0) 5 hours ago" into "exited 5h ago".
func shortStatus(s string) string {
	s = strings.ToLower(parenRe.ReplaceAllString(s, ""))
	if strings.HasPrefix(s, "restarting") {
		return "restarting"
	}
	return clip(unitsRe.Replace(s), 18)
}

func (d *daemon) viewDocker(ctx context.Context, r viewReq) view {
	head := d.head("⊞", "Docker")
	if !hasCommand("docker") {
		return view{text: head + "\n\nDocker is not installed."}
	}
	out, err := runCmd(ctx, "docker", "ps", "-a", "--format", "{{.ID}}\t{{.Names}}\t{{.Status}}\t{{.State}}")
	if err != nil {
		return view{text: head + "\n\n▲ " + esc(shortErr(err))}
	}
	cs := parseContainers(out)
	if len(cs) == 0 {
		return view{text: head + "\n\nNo containers."}
	}
	running := 0
	var rows []string
	var buttons []InlineButton
	for _, c := range cs {
		if c.State == "running" {
			running++
		}
		rows = append(rows, fmt.Sprintf("%s %-12s %s", c.mark(), clip(c.Name, 12), shortStatus(c.Status)))
		if len(buttons) < maxListButtons {
			if b, ok := navButton(c.mark()+" "+clip(c.Name, 20), "docker/c:"+c.ID); ok {
				buttons = append(buttons, b)
			}
		}
	}
	text := fmt.Sprintf("%s\n\n%s\n<i>%d of %d running · tap one for details</i>", head, pre(rows), running, len(cs))
	return view{text: text, rows: chunkButtons(buttons, 2)}
}

func (d *daemon) viewContainer(ctx context.Context, r viewReq) view {
	id := r.param(1)
	if !containerIDRe.MatchString(id) {
		return view{text: d.head("⊞", "Container") + "\n\n▲ Invalid container id"}
	}
	out, err := runCmd(ctx, "docker", "inspect", "--format",
		"{{.Name}}\t{{.Config.Image}}\t{{.State.Status}}\t{{.State.StartedAt}}\t{{.RestartCount}}\t{{if .State.Health}}{{.State.Health.Status}}{{end}}", id)
	if err != nil {
		return view{text: d.head("⊞", "Container") + "\n\n▲ " + esc(shortErr(err))}
	}
	f := strings.Split(strings.TrimSpace(out), "\t")
	for len(f) < 6 {
		f = append(f, "")
	}
	name := strings.TrimPrefix(f[0], "/")
	kv := []string{fmt.Sprintf("%-8s %s", "image", clip(f[1], 24)), fmt.Sprintf("%-8s %s", "state", f[2])}
	if f[5] != "" {
		kv = append(kv, fmt.Sprintf("%-8s %s", "health", f[5]))
	}
	if t, err := time.Parse(time.RFC3339Nano, f[3]); err == nil && f[2] == "running" {
		kv = append(kv, fmt.Sprintf("%-8s %s", "up", formatDuration(time.Since(t))))
	}
	kv = append(kv, fmt.Sprintf("%-8s %s", "restarts", f[4]))
	lines := []string{d.head("⊞", name), "", pre(kv)}
	if r.logs {
		if logs, err := runCmdCombined(ctx, "docker", "logs", "--tail", "5", id); err == nil && strings.TrimSpace(logs) != "" {
			lines = append(lines, "<b>last lines</b>", "<pre>"+esc(tailToFit(strings.TrimSpace(logs), 1500))+"</pre>")
		}
	}
	var row []InlineButton
	ref := name
	if len("a:rc:"+ref) > callbackMaxLen {
		ref = id
	}
	if b, ok := d.actionButton("↺ Restart", action{kind: actRestartContainer, arg: ref}); ok {
		row = append(row, b)
	}
	if b, ok := navButton("▤ Logs", r.path+"/logs"); ok && r.logs {
		row = append(row, b)
	}
	return view{text: strings.Join(lines, "\n"), rows: [][]InlineButton{row}}
}

func (d *daemon) viewContainerLogs(ctx context.Context, r viewReq) view {
	id := r.param(1)
	head := d.head("▤", "Logs")
	if !containerIDRe.MatchString(id) {
		return view{text: head + "\n\n▲ Invalid container id"}
	}
	out, err := runCmdCombined(ctx, "docker", "logs", "--tail", strconv.Itoa(defaultLogLines), "--timestamps", id)
	if err != nil {
		return view{text: head + "\n\n▲ " + esc(shortErr(err))}
	}
	if out = strings.TrimSpace(out); out == "" {
		return view{text: head + "\n\nNo log lines."}
	}
	return view{text: head + "\n<i>container " + esc(id[:12]) + " · last lines</i>\n<pre>" + esc(tailToFit(out, 3500)) + "</pre>"}
}

// ── Services ───────────────────────────────────────────────

// parsePropBlocks parses `systemctl show` output for several units.
func parsePropBlocks(out string) []map[string]string {
	var blocks []map[string]string
	for _, chunk := range strings.Split(strings.TrimSpace(out), "\n\n") {
		if p := parseProps(chunk); len(p) > 0 {
			blocks = append(blocks, p)
		}
	}
	return blocks
}

// unitMark: ● active, ○ inactive, ✗ failed, ◌ changing.
func unitMark(state string) string {
	switch state {
	case "active":
		return "●"
	case "failed":
		return "✗"
	case "activating", "deactivating", "reloading":
		return "◌"
	}
	return "○"
}

func shortUnit(u string) string { return strings.TrimSuffix(u, ".service") }

func (d *daemon) viewServices(ctx context.Context, r viewReq) view {
	lines := []string{d.head("◈", "Services"), ""}
	var rows, units []string
	failed, ferr := failedUnits(ctx)
	switch {
	case ferr != nil:
		lines = append(lines, "▲ "+esc(shortErr(ferr)))
	case len(failed) == 0:
		lines = append(lines, "✓ no failed units")
	default:
		lines = append(lines, "✗ <b>"+plural(len(failed), "failed unit")+"</b>")
		for _, u := range failed {
			rows = append(rows, fmt.Sprintf("✗ %-20s %s", clip(shortUnit(u), 20), "failed"))
		}
		units = append(units, failed...)
	}
	args := append([]string{"show", "-p", "Id", "-p", "LoadState", "-p", "ActiveState", "-p", "SubState"}, watchedServices...)
	if out, err := runCmd(ctx, "systemctl", args...); err == nil {
		for _, p := range parsePropBlocks(out) {
			if p["LoadState"] != "loaded" {
				continue
			}
			rows = append(rows, fmt.Sprintf("%s %-20s %s", unitMark(p["ActiveState"]), clip(shortUnit(p["Id"]), 20), clip(p["SubState"], 8)))
			units = append(units, p["Id"])
		}
	}
	if len(rows) > 0 {
		lines = append(lines, pre(rows))
	}
	var buttons []InlineButton
	seen := map[string]bool{}
	for _, u := range units {
		if seen[u] || len(buttons) == maxListButtons {
			continue
		}
		seen[u] = true
		if b, ok := navButton(clip(shortUnit(u), 20), "svc/u:"+u); ok {
			buttons = append(buttons, b)
		}
	}
	if len(buttons) > 0 {
		lines = append(lines, "<i>tap a service for details</i>")
	}
	return view{text: strings.Join(lines, "\n"), rows: chunkButtons(buttons, 2)}
}

func (d *daemon) viewUnit(ctx context.Context, r viewReq) view {
	unit := r.param(1)
	if !validUnit(unit) {
		return view{text: d.head("◈", "Service") + "\n\n▲ Invalid unit name"}
	}
	head := d.head("◈", unit)
	p, err := unitProps(ctx, unit, "Description", "LoadState", "ActiveState", "SubState", "ActiveEnterTimestamp", "NRestarts", "MemoryCurrent")
	if err != nil {
		return view{text: head + "\n\n▲ " + esc(shortErr(err))}
	}
	if p["LoadState"] == "not-found" {
		return view{text: head + "\n\n▲ Unit not found"}
	}
	lines := []string{head}
	if p["Description"] != "" {
		lines = append(lines, "<i>"+esc(clip(p["Description"], 40))+"</i>")
	}
	kv := []string{fmt.Sprintf("%-8s %s %s (%s)", "state", unitMark(p["ActiveState"]), p["ActiveState"], p["SubState"])}
	if since := p["ActiveEnterTimestamp"]; since != "" && since != "n/a" {
		if t, err := time.Parse("Mon 2006-01-02 15:04:05 MST", since); err == nil {
			since = t.Format("Jan 02 15:04") + " · " + formatDuration(time.Since(t))
		}
		kv = append(kv, fmt.Sprintf("%-8s %s", "since", clip(since, 24)))
	}
	if mem, err := strconv.ParseUint(p["MemoryCurrent"], 10, 64); err == nil {
		kv = append(kv, fmt.Sprintf("%-8s %s", "memory", humanBytes(mem)))
	}
	if n := p["NRestarts"]; n != "" && n != "0" {
		kv = append(kv, fmt.Sprintf("%-8s %s", "restarts", n))
	}
	lines = append(lines, "", pre(kv))
	if r.logs {
		if logs, err := runCmd(ctx, "journalctl", "-u", unit, "-n", "5", "--no-pager", "-o", "cat"); err == nil && strings.TrimSpace(logs) != "" {
			lines = append(lines, "<b>last lines</b>", "<pre>"+esc(tailToFit(strings.TrimSpace(logs), 1500))+"</pre>")
		}
	}
	var row []InlineButton
	if strings.HasSuffix(unit, ".service") { // only services can be restarted
		if b, ok := d.actionButton("↺ Restart", action{kind: actRestartUnit, arg: unit}); ok {
			row = append(row, b)
		}
	}
	if b, ok := navButton("▤ Logs", r.path+"/logs"); ok && r.logs {
		row = append(row, b)
	}
	return view{text: strings.Join(lines, "\n"), rows: [][]InlineButton{row}}
}

func (d *daemon) viewUnitLogs(ctx context.Context, r viewReq) view {
	unit := r.param(1)
	if !validUnit(unit) {
		return view{text: d.head("▤", "Logs") + "\n\n▲ Invalid unit name"}
	}
	head := d.head("▤", unit)
	lines := defaultLogLines
	if n, err := strconv.Atoi(r.param(2)); err == nil && n > 0 {
		if n > maxLogLines {
			n = maxLogLines
		}
		lines = n
	}
	out, err := runCmdTimeout(ctx, 20*time.Second, "journalctl", "-u", unit, "-n", strconv.Itoa(lines), "--no-pager", "-o", "short-iso")
	if err != nil {
		return view{text: head + "\n\n▲ " + esc(shortErr(err))}
	}
	out = strings.TrimSpace(out)
	if out == "" || out == "-- No entries --" {
		return view{text: head + "\n\nNo log entries."}
	}
	return view{text: fmt.Sprintf("%s\n<i>last %d lines</i>\n<pre>%s</pre>", head, lines, esc(tailToFit(out, 3500)))}
}

// ── Updates ────────────────────────────────────────────────

type aptUpgrade struct {
	Name, Version string
	Security      bool
}

// parseAptUpgradable parses `apt list --upgradable`.
func parseAptUpgradable(out string) []aptUpgrade {
	var ups []aptUpgrade
	for _, line := range strings.Split(out, "\n") {
		f := strings.Fields(line)
		if len(f) < 2 || !strings.Contains(f[0], "/") || !strings.Contains(line, "upgradable") {
			continue
		}
		name, suites, _ := strings.Cut(f[0], "/")
		ups = append(ups, aptUpgrade{Name: name, Version: f[1], Security: strings.Contains(suites, "-security")})
	}
	return ups
}

func (d *daemon) viewUpdates(ctx context.Context, r viewReq) view {
	head := d.head("↓", "Updates")
	out, err := runCmdTimeout(ctx, time.Minute, "apt", "list", "--upgradable")
	if err != nil {
		return view{text: head + "\n\n▲ " + esc(shortErr(err))}
	}
	ups := parseAptUpgradable(out)
	security := 0
	for _, u := range ups {
		if u.Security {
			security++
		}
	}
	lines := []string{head, ""}
	if len(ups) == 0 {
		lines = append(lines, "✓ everything is up to date")
	} else {
		lines = append(lines, fmt.Sprintf("<b>%s</b> · %d security", plural(len(ups), "package"), security))
		var rows []string
		for i, u := range ups {
			if i == maxUpdatesShown {
				rows = append(rows, fmt.Sprintf("… %d more", len(ups)-i))
				break
			}
			mark := " "
			if u.Security {
				mark = "◆"
			}
			rows = append(rows, mark+" "+clip(u.Name, 30))
		}
		lines = append(lines, pre(rows))
		if security > 0 {
			lines = append(lines, "<i>◆ security update</i>")
		}
	}
	if st, err := os.Stat(aptStampFile); err == nil {
		lines = append(lines, "<i>lists refreshed "+formatDuration(time.Since(st.ModTime()))+" ago</i>")
	}
	var rows [][]InlineButton
	if len(ups) > 0 {
		if b, ok := d.actionButton("↓ Install", action{kind: actUpdates}); ok {
			rows = append(rows, []InlineButton{b})
		}
	}
	return view{text: strings.Join(lines, "\n"), rows: rows}
}

// ── Backup ─────────────────────────────────────────────────

type snapshot struct {
	Time    time.Time `json:"time"`
	ID      string    `json:"id"`
	ShortID string    `json:"short_id"`
	Paths   []string  `json:"paths"`
}

// lastSnapshots parses `restic snapshots --json` and returns the newest n,
// oldest first (restic 0.12 has no --latest).
func lastSnapshots(data []byte, n int) ([]snapshot, error) {
	var snaps []snapshot
	if err := json.Unmarshal(data, &snaps); err != nil {
		return nil, err
	}
	sort.Slice(snaps, func(i, j int) bool { return snaps[i].Time.Before(snaps[j].Time) })
	if len(snaps) > n {
		snaps = snaps[len(snaps)-n:]
	}
	return snaps, nil
}

func (d *daemon) viewBackup(ctx context.Context, r viewReq) view {
	head := d.head("⊡", "Backup")
	if !fileExists(backupBin) {
		return view{text: head + "\n\nBackups are not configured."}
	}
	lines := []string{head, ""}
	if p, err := unitProps(ctx, backupUnit, "ActiveState", "Result"); err == nil && p["ActiveState"] != "" {
		switch {
		case isRunningState(p["ActiveState"]):
			lines = append(lines, "● a backup is running now")
		case p["Result"] == "success":
			lines = append(lines, "✓ last run succeeded")
		case p["Result"] != "":
			lines = append(lines, "✗ last run: "+esc(p["Result"]))
		}
	}
	if last, ok, err := readBackupStamp(backupStampFile); err == nil && ok {
		lines = append(lines, backupAgeLine(last, time.Now(), d.cfg.BackupAge))
	}
	// --no-lock: listing must work while a prune holds the repository lock.
	out, err := runCmdTimeout(ctx, 90*time.Second, backupBin, "snapshots", "--json", "--no-lock")
	var snaps []snapshot
	if err == nil {
		snaps, err = lastSnapshots([]byte(out), 5)
	}
	switch {
	case err != nil:
		lines = append(lines, "▲ "+esc(shortErr(err)))
	case len(snaps) == 0:
		lines = append(lines, "No snapshots yet.")
	default:
		rows := []string{"latest snapshots"}
		for i := len(snaps) - 1; i >= 0; i-- {
			s := snaps[i]
			id := s.ShortID
			if id == "" && len(s.ID) >= 8 {
				id = s.ID[:8]
			}
			rows = append(rows, s.Time.Local().Format("Jan 02 15:04")+"  "+id)
		}
		lines = append(lines, pre(rows))
	}
	if p, err := unitProps(ctx, "server-backup.timer", "NextElapseUSecRealtime"); err == nil {
		if next := p["NextElapseUSecRealtime"]; next != "" && next != "n/a" {
			lines = append(lines, "<i>next run "+esc(next)+"</i>")
		}
	}
	var rows [][]InlineButton
	if b, ok := d.actionButton("▸ Run now", action{kind: actBackup}); ok {
		rows = append(rows, []InlineButton{b})
	}
	return view{text: strings.Join(lines, "\n"), rows: rows}
}

// ── Bans ───────────────────────────────────────────────────

func (d *daemon) viewBans(ctx context.Context, r viewReq) view {
	head := d.head("⊘", "Bans")
	info, present, err := fail2banStatus(ctx)
	switch {
	case !present:
		return view{text: head + "\n\nfail2ban is not installed."}
	case err != nil:
		return view{text: head + "\n\n▲ " + esc(shortErr(err))}
	}
	lines := []string{head, "", fmt.Sprintf("sshd jail · <b>%d</b> banned · %d total", info.Current, info.Total)}
	var buttons []InlineButton
	if len(info.IPs) > 0 {
		ips, extra := info.IPs, 0
		if len(ips) > maxBanList {
			ips, extra = ips[:maxBanList], len(ips)-maxBanList
		}
		if extra > 0 {
			ips = append(ips, fmt.Sprintf("… %d more", extra))
		}
		lines = append(lines, pre(ips))
		for _, ip := range info.IPs {
			if len(buttons) == maxListButtons {
				break
			}
			if b, ok := d.actionButton("✕ "+ip, action{kind: actUnban, arg: ip}); ok {
				buttons = append(buttons, b)
			}
		}
		if len(buttons) > 0 {
			lines = append(lines, "<i>tap an address to unban it</i>")
		}
	}
	return view{text: strings.Join(lines, "\n"), rows: chunkButtons(buttons, 2)}
}

// ── Help ───────────────────────────────────────────────────

var helpLines = [][2]string{
	{"/start", "control panel"},
	{"/status", "server status"},
	{"/stats 24h", "graphs: 1h, 24h, 7d"},
	{"/top", "top processes"},
	{"/docker", "containers"},
	{"/services", "services"},
	{"/logs nginx 50", "unit logs"},
	{"/updates", "package updates"},
	{"/backup", "backups"},
	{"/bans", "fail2ban bans"},
	{"/unban 1.2.3.4", "unban an address"},
	{"/restart nginx", "restart a unit"},
	{"/reboot", "reboot the server"},
}

func (d *daemon) viewHelp(ctx context.Context, r viewReq) view {
	lines := []string{d.head("?", "Help"), "", "Tap the buttons, or type a command:", ""}
	for _, h := range helpLines {
		lines = append(lines, esc(h[0])+" — "+esc(h[1]))
	}
	if d.cfg.MessageTTL > 0 {
		lines = append(lines, "", "<i>messages close "+formatDuration(d.cfg.MessageTTL)+" after the last tap</i>", "<i>/start keeps one control panel</i>")
	}
	return view{text: strings.Join(lines, "\n")}
}
