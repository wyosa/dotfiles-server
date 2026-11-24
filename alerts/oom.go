package main

import (
	"context"
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"
)

// OOM kills from the kernel log and systemd-oomd. Kills within oomWindow are
// reported together.

var (
	oomWindow = 60 * time.Second

	// "Out of memory: Killed process 1234 (nginx) total-vm:…, anon-rss:1234kB, …"
	// "Memory cgroup out of memory: Killed process 1234 (nginx) …"
	oomKernelRe = regexp.MustCompile(`[Oo]ut of memory: Killed process (\d+) \((.+?)\)`)
	anonRSSRe   = regexp.MustCompile(`anon-rss:(\d+)kB`)
	// systemd-oomd: "Killed /system.slice/foo.service due to memory pressure for …"
	oomdRe = regexp.MustCompile(`^Killed (\S+) due to (memory|swap)`)
)

const (
	maxOOMListed = 5
	oomdUnit     = "systemd-oomd.service"
)

type oomKill struct {
	Name string
	PID  string
	RSS  uint64 // bytes; 0 when unknown
}

func (k oomKill) line() string {
	s := k.Name
	if k.PID != "" {
		s += " (pid " + k.PID + ")"
	}
	if k.RSS > 0 {
		s += " · " + compactSize(float64(k.RSS))
	}
	return s
}

// parseOOM recognises a kill in a kernel or systemd-oomd log line.
func parseOOM(e journalEntry) (oomKill, bool) {
	text := e.text()
	if m := oomKernelRe.FindStringSubmatch(text); m != nil {
		k := oomKill{PID: m[1], Name: m[2]}
		if r := anonRSSRe.FindStringSubmatch(text); r != nil {
			if kb, err := strconv.ParseUint(r[1], 10, 64); err == nil {
				k.RSS = kb * 1024
			}
		}
		return k, true
	}
	if e.Unit == oomdUnit {
		if m := oomdRe.FindStringSubmatch(strings.TrimSpace(text)); m != nil {
			name := m[1][strings.LastIndex(m[1], "/")+1:]
			return oomKill{Name: name}, true
		}
	}
	return oomKill{}, false
}

// oomText is one alert for a group of kills.
func oomText(kills []oomKill) string {
	if len(kills) == 1 {
		return alert("▲", "Out of memory — a process was killed", kills[0].line())
	}
	var details []string
	for i, k := range kills {
		if i == maxOOMListed {
			details = append(details, fmt.Sprintf("+%d more", len(kills)-i))
			break
		}
		details = append(details, k.line())
	}
	return alert("▲", fmt.Sprintf("Out of memory — %d processes killed", len(kills)), details...)
}

// oomBatch collects kills and sends them oomWindow after the first one.
type oomBatch struct {
	mu    sync.Mutex
	kills []oomKill
	timer *time.Timer
}

func (b *oomBatch) add(k oomKill, flush func()) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.kills = append(b.kills, k)
	if b.timer == nil {
		b.timer = time.AfterFunc(oomWindow, flush)
	}
}

func (b *oomBatch) take() []oomKill {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.timer != nil {
		b.timer.Stop()
		b.timer = nil
	}
	k := b.kills
	b.kills = nil
	return k
}

func (b *oomBatch) empty() bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	return len(b.kills) == 0
}

// watchOOM reports OOM kills (ALERT_OOM).
func (d *daemon) watchOOM(ctx context.Context) {
	var batch oomBatch
	flush := func() {
		if kills := batch.take(); len(kills) > 0 {
			d.sendOrQueue(ctx, oomText(kills))
		}
	}
	// Trusted fields only: a user can't log as the kernel or from this unit.
	d.watchJournal(ctx, journalWatch{
		name:    "oom",
		filters: []string{"_TRANSPORT=kernel", "+", "_SYSTEMD_UNIT=" + oomdUnit},
		cursor:  func(st *botState) *string { return &st.KernelCursor },
		handle: func(e journalEntry) bool {
			if k, ok := parseOOM(e); ok {
				batch.add(k, func() { d.goTask(flush) })
			}
			return false
		},
		idle: batch.empty,
		stop: func() {
			// Shutting down mid-window: queue what we have (it is persisted).
			if kills := batch.take(); len(kills) > 0 {
				d.queueAlert(oomText(kills))
			}
		},
	})
}
