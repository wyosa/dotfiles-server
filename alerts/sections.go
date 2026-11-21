package main

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"sort"
	"strconv"
	"strings"
	"time"
)

// Read-only views for the bot. Views that offer actions return a keyboard;
// action buttons are shown only when actions are enabled.

const (
	maxBanList       = 50
	maxActionButtons = 10
	maxUpdatesShown  = 30
	defaultLogLines  = 30
	maxLogLines      = 100
	topRows          = 8
)

var (
	aptStampFile    = "/var/lib/apt/periodic/update-success-stamp"
	watchedServices = []string{"ssh.service", "docker.service", "fail2ban.service", "ufw.service", "unattended-upgrades.service", "server-backup.timer", "server-alerts.service"}
)

// actionButtons builds up to maxActionButtons buttons for actions on items.
func (d *daemon) actionButtons(kind, icon string, items []string) [][]InlineButton {
	if !d.cfg.ActionsAllowed {
		return nil
	}
	var buttons []InlineButton
	for _, it := range items {
		if len(buttons) == maxActionButtons {
			break
		}
		if data := (action{kind: kind, arg: it}).callbackData(); data != "" {
			buttons = append(buttons, button(icon+" "+it, data))
		}
	}
	return chunkButtons(buttons, 2)
}

// ── Menu ───────────────────────────────────────────────────

func (d *daemon) menuText() string {
	var parts []string
	if up, err := readUptime(); err == nil {
		parts = append(parts, "⏱ "+formatDuration(up))
	}
	if data, err := os.ReadFile(procLoadavg); err == nil {
		if load, err := parseLoadavg(string(data)); err == nil {
			parts = append(parts, "load "+load[0])
		}
	}
	if data, err := os.ReadFile(procMeminfo); err == nil {
		if mem, _, err := memSwapPercent(string(data)); err == nil {
			parts = append(parts, "RAM "+formatPct(mem))
		}
	}
	if disk, err := diskUsage("/"); err == nil {
		parts = append(parts, fmt.Sprintf("disk %d%%", disk.UsedPct))
	}
	text := "Choose a section:"
	if len(parts) > 0 {
		text = esc(strings.Join(parts, " · ")) + "\n" + text
	}
	return text
}

func (d *daemon) menuKeyboard() *InlineKeyboard {
	buttons := []InlineButton{
		button("📊 Status", "m:status"), button("📈 Graphs", "m:stats"),
		button("🔥 Top", "m:top"),
	}
	if hasCommand("docker") {
		buttons = append(buttons, button("🐳 Docker", "m:docker"))
	}
	buttons = append(buttons, button("⚙️ Services", "m:services"), button("📦 Updates", "m:updates"))
	if fileExists(backupBin) {
		buttons = append(buttons, button("💾 Backup", "m:backup"))
	}
	buttons = append(buttons, button("🚫 Bans", "m:bans"))
	rows := chunkButtons(buttons, 2)
	if d.cfg.ActionsAllowed {
		rows = append(rows, []InlineButton{button("🔄 Reboot", "rb")})
	}
	return keyboard(rows...)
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

func procTable(rows []procRow) string {
	var b strings.Builder
	fmt.Fprintf(&b, "%7s %-14s %5s %6s\n", "PID", "COMMAND", "CPU%", "RSS")
	for i, r := range rows {
		if i == topRows {
			break
		}
		comm := r.Comm
		if c := []rune(comm); len(c) > 14 {
			comm = string(c[:13]) + "…"
		}
		fmt.Fprintf(&b, "%7s %-14s %5.1f %6s\n", r.PID, comm, r.CPU, humanBytes(r.RSS*1024))
	}
	return strings.TrimRight(b.String(), "\n")
}

func topView(ctx context.Context) string {
	var parts []string
	for _, t := range []struct{ title, sort string }{{"🔥 <b>Top by CPU</b>", "-%cpu"}, {"🧠 <b>Top by memory</b>", "-rss"}} {
		out, err := runCmd(ctx, "ps", "-eo", "pid,comm,%cpu,%mem,rss", "--sort="+t.sort, "--no-headers")
		if err != nil {
			return "⚠️ " + esc(shortErr(err))
		}
		parts = append(parts, t.title+"\n<pre>"+esc(procTable(parsePS(out)))+"</pre>")
	}
	return strings.Join(parts, "\n") + "\n<i>CPU% is the average over each process lifetime.</i>"
}

// ── Docker ─────────────────────────────────────────────────

func (d *daemon) dockerView(ctx context.Context) (string, *InlineKeyboard) {
	if !hasCommand("docker") {
		return "🐳 Docker is not installed", nil
	}
	out, err := runCmd(ctx, "docker", "ps", "-a", "--format", "{{.Names}}\t{{.Status}}")
	if err != nil {
		return "⚠️ " + esc(shortErr(err)), nil
	}
	var names []string
	var b strings.Builder
	for _, line := range strings.Split(strings.TrimSpace(out), "\n") {
		name, status, ok := strings.Cut(line, "\t")
		if !ok {
			continue
		}
		names = append(names, name)
		icon := "⚪"
		switch {
		case strings.Contains(status, "unhealthy"), strings.HasPrefix(status, "Restarting"):
			icon = "🔴"
		case strings.HasPrefix(status, "Up"):
			icon = "🟢"
		}
		fmt.Fprintf(&b, "%s <code>%s</code> %s\n", icon, esc(name), esc(status))
	}
	if len(names) == 0 {
		return "🐳 No containers", nil
	}
	return "🐳 <b>Containers</b>\n" + strings.TrimRight(b.String(), "\n"), keyboard(d.actionButtons(actRestartContainer, "🔄", names)...)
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

func (d *daemon) servicesView(ctx context.Context) (string, *InlineKeyboard) {
	var b strings.Builder
	b.WriteString("⚙️ <b>Services</b>\n")
	args := append([]string{"show", "-p", "Id", "-p", "LoadState", "-p", "ActiveState", "-p", "SubState"}, watchedServices...)
	if out, err := runCmd(ctx, "systemctl", args...); err != nil {
		b.WriteString("⚠️ " + esc(shortErr(err)) + "\n")
	} else {
		for _, p := range parsePropBlocks(out) {
			if p["LoadState"] != "loaded" {
				continue
			}
			icon := "⚪"
			switch p["ActiveState"] {
			case "active":
				icon = "🟢"
			case "failed":
				icon = "🔴"
			case "activating", "deactivating", "reloading":
				icon = "🟡"
			}
			fmt.Fprintf(&b, "%s <code>%s</code> %s (%s)\n", icon, esc(p["Id"]), esc(p["ActiveState"]), esc(p["SubState"]))
		}
	}
	units, err := failedUnits(ctx)
	switch {
	case err != nil:
		b.WriteString("\n⚠️ Failed units: " + esc(shortErr(err)))
	case len(units) == 0:
		b.WriteString("\n✅ No failed units")
	default:
		names := make([]string, len(units))
		for i, u := range units {
			names[i] = "<code>" + esc(u) + "</code>"
		}
		b.WriteString("\n❌ <b>Failed units</b>: " + joinCapped(names, 20, ", "))
		b.WriteString("\nLogs: <code>/logs &lt;unit&gt;</code>")
	}
	return b.String(), keyboard(d.actionButtons(actRestartUnit, "🔄", units)...)
}

// ── Logs ───────────────────────────────────────────────────

func logsView(ctx context.Context, args []string) string {
	if len(args) == 0 {
		return "Usage: <code>/logs nginx [lines]</code> (up to " + strconv.Itoa(maxLogLines) + " lines)"
	}
	unit := args[0]
	if !validUnit(unit) {
		return "⚠️ Invalid unit name"
	}
	lines := defaultLogLines
	if len(args) > 1 {
		n, err := strconv.Atoi(args[1])
		if err != nil || n < 1 {
			return "⚠️ Lines must be a number from 1 to " + strconv.Itoa(maxLogLines)
		}
		if n > maxLogLines {
			n = maxLogLines
		}
		lines = n
	}
	out, err := runCmdTimeout(ctx, 20*time.Second, "journalctl", "-u", unit, "-n", strconv.Itoa(lines), "--no-pager", "-o", "short-iso")
	if err != nil {
		return "⚠️ " + esc(shortErr(err))
	}
	out = strings.TrimSpace(out)
	if out == "" || out == "-- No entries --" {
		return "📜 No log entries for <code>" + esc(unit) + "</code>"
	}
	return fmt.Sprintf("📜 <b>%s</b> (last %d lines)\n<pre>%s</pre>", esc(unit), lines, esc(tailToFit(out, 3600)))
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

func (d *daemon) updatesView(ctx context.Context) (string, *InlineKeyboard) {
	out, err := runCmdTimeout(ctx, time.Minute, "apt", "list", "--upgradable")
	if err != nil {
		return "⚠️ " + esc(shortErr(err)), nil
	}
	ups := parseAptUpgradable(out)
	security := 0
	for _, u := range ups {
		if u.Security {
			security++
		}
	}
	var b strings.Builder
	if len(ups) == 0 {
		b.WriteString("📦 No pending updates")
	} else {
		fmt.Fprintf(&b, "📦 <b>%s</b> upgradable, %d security\n", plural(len(ups), "package"), security)
		var lines []string
		for i, u := range ups {
			if i == maxUpdatesShown {
				lines = append(lines, fmt.Sprintf("… and %d more", len(ups)-i))
				break
			}
			mark := "  "
			if u.Security {
				mark = "🔒"
			}
			lines = append(lines, mark+" "+u.Name+" "+u.Version)
		}
		b.WriteString("<pre>" + esc(strings.Join(lines, "\n")) + "</pre>")
	}
	if st, err := os.Stat(aptStampFile); err == nil {
		b.WriteString("\n<i>Package lists refreshed " + formatDuration(time.Since(st.ModTime())) + " ago</i>")
	}
	var kb *InlineKeyboard
	if len(ups) > 0 && d.cfg.ActionsAllowed {
		kb = keyboard([]InlineButton{button("⬆️ Install security updates", "up")})
	}
	return b.String(), kb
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

func (d *daemon) backupView(ctx context.Context) (string, *InlineKeyboard) {
	if !fileExists(backupBin) {
		return "💾 Backups are not configured", nil
	}
	var b strings.Builder
	b.WriteString("💾 <b>Backups</b>\n")
	out, err := runCmdTimeout(ctx, 90*time.Second, backupBin, "snapshots", "--json")
	var snaps []snapshot
	if err == nil {
		snaps, err = lastSnapshots([]byte(out), 5)
	}
	switch {
	case err != nil:
		b.WriteString("⚠️ " + esc(shortErr(err)) + "\n")
	case len(snaps) == 0:
		b.WriteString("No snapshots yet\n")
	default:
		var lines []string
		for _, s := range snaps {
			id := s.ShortID
			if id == "" && len(s.ID) >= 8 {
				id = s.ID[:8]
			}
			lines = append(lines, id+"  "+s.Time.Local().Format("2006-01-02 15:04")+"  "+strings.Join(s.Paths, " "))
		}
		b.WriteString("<pre>" + esc(strings.Join(lines, "\n")) + "</pre>\n")
	}
	if p, err := unitProps(ctx, backupUnit, "ActiveState", "Result"); err == nil && p["ActiveState"] != "" {
		state := p["ActiveState"]
		if !isRunningState(state) {
			state = "last result: " + p["Result"]
		}
		b.WriteString("Service: " + esc(state) + "\n")
	}
	if p, err := unitProps(ctx, "server-backup.timer", "NextElapseUSecRealtime"); err == nil {
		if next := p["NextElapseUSecRealtime"]; next != "" && next != "n/a" {
			b.WriteString("Next run: " + esc(next) + "\n")
		}
	}
	var kb *InlineKeyboard
	if d.cfg.ActionsAllowed {
		kb = keyboard([]InlineButton{button("▶️ Run backup now", "bk")})
	}
	return strings.TrimRight(b.String(), "\n"), kb
}

// ── Bans ───────────────────────────────────────────────────

func (d *daemon) bansView(ctx context.Context) (string, *InlineKeyboard) {
	info, present, err := fail2banStatus(ctx)
	switch {
	case !present:
		return "🚫 fail2ban is not installed", nil
	case err != nil:
		return "⚠️ fail2ban: " + esc(shortErr(err)), nil
	}
	var b strings.Builder
	fmt.Fprintf(&b, "🚫 <b>Fail2ban sshd</b>\nCurrently banned: %d\nTotal banned: %d", info.Current, info.Total)
	if len(info.IPs) > 0 {
		ips, extra := info.IPs, 0
		if len(ips) > maxBanList {
			ips, extra = ips[:maxBanList], len(ips)-maxBanList
		}
		b.WriteString("\n<pre>" + esc(strings.Join(ips, "\n")) + "</pre>")
		if extra > 0 {
			fmt.Fprintf(&b, "\n… and %d more", extra)
		}
		b.WriteString("\nUnban: <code>/unban &lt;ip&gt;</code>")
	}
	return b.String(), keyboard(d.actionButtons(actUnban, "✅ Unban", info.IPs)...)
}
