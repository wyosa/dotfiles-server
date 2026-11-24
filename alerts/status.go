package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"runtime"
	"strconv"
	"strings"
	"time"
)

type statusInfo struct {
	Uptime    time.Duration
	UptimeErr error

	Load    [3]string
	LoadErr error
	CPUs    int

	MemTotal, MemAvail uint64
	MemErr             error

	Disks   []Disk
	DiskErr error

	Units    []string
	UnitsErr error

	Reboot     bool
	RebootPkgs []string

	HasDocker                  bool
	DockerRunning, DockerTotal int
	DockerErr                  error

	HasF2B bool
	F2B    fail2banInfo
	F2BErr error

	SSH string // "keys only" / "passwords allowed ▲"; "" when unknown
}

func collectStatus(ctx context.Context) statusInfo {
	s := statusInfo{CPUs: runtime.NumCPU()}
	s.Uptime, s.UptimeErr = readUptime()
	if data, err := os.ReadFile(procLoadavg); err != nil {
		s.LoadErr = err
	} else {
		s.Load, s.LoadErr = parseLoadavg(string(data))
	}
	if data, err := os.ReadFile(procMeminfo); err != nil {
		s.MemErr = err
	} else {
		s.MemTotal, s.MemAvail, s.MemErr = parseMeminfo(string(data))
	}
	s.Disks, s.DiskErr = listDisks()
	s.Units, s.UnitsErr = failedUnits(ctx)
	s.Reboot, s.RebootPkgs, _ = rebootRequired()
	if s.HasDocker = hasCommand("docker"); s.HasDocker {
		s.DockerRunning, s.DockerTotal, s.DockerErr = dockerCounts(ctx)
	}
	s.F2B, s.HasF2B, s.F2BErr = fail2banStatus(ctx)
	s.SSH, _ = sshPosture(ctx)
	return s
}

// shortErr is an error for people: missing tools read "X is not installed".
func shortErr(err error) string {
	var execErr *exec.Error
	if errors.As(err, &execErr) && errors.Is(execErr.Err, exec.ErrNotFound) {
		return execErr.Name + " is not installed"
	}
	return clip(err.Error(), 120)
}

// statusRows are the key/value rows of the status table.
func statusRows(s statusInfo, diskThreshold int) [][2]string {
	var rows [][2]string
	add := func(k, v string) { rows = append(rows, [2]string{k, v}) }
	unknown := func(err error) string { return "? " + clip(shortErr(err), 23) }

	if s.UptimeErr != nil {
		add("uptime", unknown(s.UptimeErr))
	} else {
		add("uptime", formatDuration(s.Uptime))
	}
	if s.LoadErr != nil {
		add("load", unknown(s.LoadErr))
	} else {
		add("load", loadVerdict(s.Load[0], s.CPUs))
	}
	if s.MemErr != nil {
		add("memory", unknown(s.MemErr))
	} else {
		used := s.MemTotal - s.MemAvail
		add("memory", fmt.Sprintf("%s · %d%%", usedOf(float64(used), installedRAM(float64(s.MemTotal))), usedPercent(used, s.MemAvail)))
	}
	switch {
	case s.DiskErr != nil:
		add("disk", unknown(s.DiskErr))
	case len(s.Disks) == 0:
		add("disk", "no local disks")
	}
	for _, d := range s.Disks {
		v := fmt.Sprintf("%s · %d%%", usedOf(float64(d.Used), float64(d.Total)), d.UsedPct)
		if diskThreshold > 0 && d.UsedPct >= diskThreshold {
			v += " ▲"
		}
		add(mountKey(d.Mount), v)
	}
	switch {
	case s.UnitsErr != nil:
		add("units", unknown(s.UnitsErr))
	case len(s.Units) == 0:
		add("units", "✓ all running")
	default:
		for i, u := range s.Units {
			k := ""
			if i == 0 {
				k = "units"
			}
			if i == 5 {
				add(k, fmt.Sprintf("… %d more", len(s.Units)-i))
				break
			}
			add(k, "✗ "+clip(u, 24))
		}
	}
	if s.Reboot {
		add("reboot", "↯ required")
	} else {
		add("reboot", "not needed")
	}
	if s.HasDocker {
		if s.DockerErr != nil {
			add("docker", unknown(s.DockerErr))
		} else {
			add("docker", fmt.Sprintf("%d of %d running", s.DockerRunning, s.DockerTotal))
		}
	}
	if s.HasF2B {
		if s.F2BErr != nil {
			add("bans", unknown(s.F2BErr))
		} else {
			add("bans", fmt.Sprintf("%d now · %d total", s.F2B.Current, s.F2B.Total))
		}
	}
	if s.SSH != "" {
		add("ssh", s.SSH)
	}
	return rows
}

var sshRunDir = "/run/sshd" // sshd -T refuses to run without it

// sshPosture tells whether SSH accepts passwords, from `sshd -T`.
func sshPosture(ctx context.Context) (string, error) {
	bin := "/usr/sbin/sshd"
	if !fileExists(bin) {
		p, err := exec.LookPath("sshd")
		if err != nil {
			return "", err
		}
		bin = p
	}
	if !fileExists(sshRunDir) {
		_ = os.MkdirAll(sshRunDir, 0o755)
	}
	out, err := runCmdTimeout(ctx, 5*time.Second, bin, "-T")
	if err != nil {
		return "", err
	}
	return parseSSHPosture(out), nil
}

// parseSSHPosture: passwords count as allowed when password or
// keyboard-interactive (PAM) authentication is on.
func parseSSHPosture(out string) string {
	for _, line := range strings.Split(out, "\n") {
		f := strings.Fields(strings.ToLower(line))
		if len(f) != 2 || f[1] != "yes" {
			continue
		}
		switch f[0] {
		case "passwordauthentication", "kbdinteractiveauthentication", "challengeresponseauthentication":
			return "passwords allowed ▲"
		}
	}
	return "keys only"
}

// renderStatus renders the status table: a <pre> block for Telegram, plain
// text for the CLI.
func renderStatus(s statusInfo, f textFmt, diskThreshold int) string {
	var lines []string
	for _, r := range statusRows(s, diskThreshold) {
		lines = append(lines, fmt.Sprintf("%-8s %s", r[0], r[1]))
	}
	if f.html {
		return table(lines)
	}
	return strings.Join(lines, "\n")
}

// mountKey fits a mount point in the 8-column key: long paths keep their
// end ("/var/log/audit" → "…/audit"), which tells mounts apart.
func mountKey(m string) string {
	if len([]rune(m)) <= 8 {
		return m
	}
	last := m[strings.LastIndex(m, "/")+1:]
	return "…/" + clip(last, 6)
}

// loadVerdict turns the 1-minute load average (processes running or waiting
// for a CPU) into words: compared with the number of cores it is meaningful,
// on its own it is not.
func loadVerdict(load1 string, cpus int) string {
	v, err := strconv.ParseFloat(load1, 64)
	if err != nil || cpus <= 0 {
		return load1
	}
	verdict := "ok"
	switch {
	case v >= 2*float64(cpus):
		verdict = "overloaded"
	case v >= float64(cpus):
		verdict = "busy"
	}
	return fmt.Sprintf("%.1f of %s · %s", v, plural(cpus, "core"), verdict)
}
