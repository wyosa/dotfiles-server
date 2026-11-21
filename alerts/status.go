package main

import (
	"context"
	"fmt"
	"os"
	"runtime"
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
	return s
}

func shortErr(err error) string {
	msg := err.Error()
	if len(msg) > 120 {
		msg = msg[:120] + "…"
	}
	return msg
}

// renderStatus renders the /status body as Telegram HTML or plain text.
func renderStatus(s statusInfo, f textFmt, diskThreshold int) string {
	var b strings.Builder
	line := func(format string, a ...interface{}) {
		fmt.Fprintf(&b, format+"\n", a...)
	}
	unknown := func(err error) string { return "unknown (" + f.esc(shortErr(err)) + ")" }

	if s.UptimeErr != nil {
		line("⏱ Uptime: %s", unknown(s.UptimeErr))
	} else {
		line("⏱ Uptime: %s", formatDuration(s.Uptime))
	}

	if s.LoadErr != nil {
		line("📊 Load: %s", unknown(s.LoadErr))
	} else {
		line("📊 Load: %s %s %s (%s)", s.Load[0], s.Load[1], s.Load[2], plural(s.CPUs, "CPU"))
	}

	if s.MemErr != nil {
		line("🧠 Memory: %s", unknown(s.MemErr))
	} else {
		used := s.MemTotal - s.MemAvail
		line("🧠 Memory: %s / %s (%d%%)", humanBytes(used), humanBytes(s.MemTotal), usedPercent(used, s.MemAvail))
	}

	switch {
	case s.DiskErr != nil:
		line("💾 Disks: %s", unknown(s.DiskErr))
	case len(s.Disks) == 0:
		line("💾 Disks: none found")
	default:
		line("💾 Disks:")
		for _, d := range s.Disks {
			warn := ""
			if diskThreshold > 0 && d.UsedPct >= diskThreshold {
				warn = " ⚠️"
			}
			line("   %s — %d%% used, %s free%s", f.code(d.Mount), d.UsedPct, humanBytes(d.Avail), warn)
		}
	}

	switch {
	case s.UnitsErr != nil:
		line("⚙️ Failed units: %s", unknown(s.UnitsErr))
	case len(s.Units) == 0:
		line("⚙️ Failed units: none")
	default:
		names := make([]string, len(s.Units))
		for i, u := range s.Units {
			names[i] = f.code(u)
		}
		line("⚙️ Failed units: %s", joinCapped(names, 15, ", "))
	}

	if s.Reboot {
		if len(s.RebootPkgs) > 0 {
			line("🔄 Reboot required: yes (%s)", f.esc(joinCapped(s.RebootPkgs, 10, ", ")))
		} else {
			line("🔄 Reboot required: yes")
		}
	} else {
		line("🔄 Reboot required: no")
	}

	if s.HasDocker {
		if s.DockerErr != nil {
			line("🐳 Docker: %s", unknown(s.DockerErr))
		} else {
			line("🐳 Docker: %d/%d running", s.DockerRunning, s.DockerTotal)
		}
	}

	if s.HasF2B {
		if s.F2BErr != nil {
			line("🚫 Fail2ban sshd: %s", unknown(s.F2BErr))
		} else {
			line("🚫 Fail2ban sshd: %d banned now, %d total", s.F2B.Current, s.F2B.Total)
		}
	}

	return strings.TrimRight(b.String(), "\n")
}
