package main

import (
	"context"
	"errors"
	"fmt"
	"log"
	"math"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

// Metrics history: one header-less CSV per UTC day in METRICS_DIR,
// lines "unix,cpu,mem,swap,load1,disk,rx,tx" (percentages, load, bytes/s).

var (
	procStat   = "/proc/stat"
	procNetDev = "/proc/net/dev"
)

const (
	metricsKeepDays = 8
	dayLayout       = "2006-01-02"
)

type Sample struct {
	T                                   int64
	CPU, Mem, Swap, Load1, Disk, RX, TX float64
}

func (s Sample) csv() string {
	return fmt.Sprintf("%d,%.1f,%.1f,%.1f,%.2f,%.1f,%.0f,%.0f\n", s.T, s.CPU, s.Mem, s.Swap, s.Load1, s.Disk, s.RX, s.TX)
}

func parseSample(line string) (Sample, bool) {
	f := strings.Split(strings.TrimSpace(line), ",")
	if len(f) != 8 {
		return Sample{}, false
	}
	t, err := strconv.ParseInt(f[0], 10, 64)
	if err != nil {
		return Sample{}, false
	}
	var v [7]float64
	for i := range v {
		v[i], err = strconv.ParseFloat(f[i+1], 64)
		if err != nil || math.IsNaN(v[i]) || math.IsInf(v[i], 0) {
			return Sample{}, false
		}
	}
	return Sample{T: t, CPU: v[0], Mem: v[1], Swap: v[2], Load1: v[3], Disk: v[4], RX: v[5], TX: v[6]}, true
}

// ── Sampling ───────────────────────────────────────────────

type cpuTimes struct{ idle, total uint64 }

func parseProcStat(s string) (cpuTimes, error) {
	for _, line := range strings.Split(s, "\n") {
		f := strings.Fields(line)
		if len(f) < 5 || f[0] != "cpu" {
			continue
		}
		var t cpuTimes
		// user nice system idle iowait irq softirq steal (guest is already in user)
		for i, x := range f[1:] {
			if i >= 8 {
				break
			}
			n, err := strconv.ParseUint(x, 10, 64)
			if err != nil {
				return cpuTimes{}, err
			}
			t.total += n
			if i == 3 || i == 4 {
				t.idle += n
			}
		}
		return t, nil
	}
	return cpuTimes{}, errors.New("no cpu line in /proc/stat")
}

func cpuPercent(prev, cur cpuTimes) float64 {
	if cur.total <= prev.total {
		return 0
	}
	total := float64(cur.total - prev.total)
	idle := 0.0
	if cur.idle > prev.idle {
		idle = float64(cur.idle - prev.idle)
	}
	return clampPct((total - idle) / total * 100)
}

func clampPct(v float64) float64 {
	return math.Max(0, math.Min(100, v))
}

// parseNetDev returns rx/tx byte counters per interface.
func parseNetDev(s string) map[string][2]uint64 {
	out := map[string][2]uint64{}
	for _, line := range strings.Split(s, "\n") {
		name, rest, ok := strings.Cut(line, ":")
		if !ok {
			continue
		}
		f := strings.Fields(rest)
		if len(f) < 9 {
			continue
		}
		rx, err1 := strconv.ParseUint(f[0], 10, 64)
		tx, err2 := strconv.ParseUint(f[8], 10, 64)
		if err1 == nil && err2 == nil {
			out[strings.TrimSpace(name)] = [2]uint64{rx, tx}
		}
	}
	return out
}

var sysClassNet = "/sys/class/net"

// countedIfaces picks the interfaces whose traffic counts: physical NICs
// (they have a device link), so tunnels and bridges (tailscale0, wg0, br-*,
// vmbr0, cni0, …) are not counted twice. Without any (containers), it falls
// back to excluding the usual virtual names.
func countedIfaces(names []string) map[string]bool {
	out := map[string]bool{}
	for _, n := range names {
		if _, err := os.Stat(filepath.Join(sysClassNet, n, "device")); err == nil {
			out[n] = true
		}
	}
	if len(out) > 0 {
		return out
	}
	for _, n := range names {
		if netIfaceIncluded(n) {
			out[n] = true
		}
	}
	return out
}

// netIfaceIncluded skips loopback and container/VM bridges (their traffic is
// already counted on the physical interface).
func netIfaceIncluded(name string) bool {
	if name == "lo" {
		return false
	}
	for _, p := range []string{"veth", "docker", "br-", "virbr"} {
		if strings.HasPrefix(name, p) {
			return false
		}
	}
	return true
}

func parseMeminfoKB(s string) map[string]uint64 {
	vals := map[string]uint64{}
	for _, line := range strings.Split(s, "\n") {
		f := strings.Fields(line)
		if len(f) < 2 || !strings.HasSuffix(f[0], ":") {
			continue
		}
		if n, err := strconv.ParseUint(f[1], 10, 64); err == nil {
			vals[strings.TrimSuffix(f[0], ":")] = n
		}
	}
	return vals
}

func memSwapPercent(meminfo string) (mem, swap float64, err error) {
	v := parseMeminfoKB(meminfo)
	total, avail := v["MemTotal"], v["MemAvailable"]
	if total == 0 {
		return 0, 0, errors.New("MemTotal not found")
	}
	if avail <= total {
		mem = float64(total-avail) / float64(total) * 100
	}
	if st, sf := v["SwapTotal"], v["SwapFree"]; st > 0 && sf <= st {
		swap = float64(st-sf) / float64(st) * 100
	}
	return mem, swap, nil
}

// sampler turns cumulative counters into rates; the first call is a baseline.
type sampler struct {
	prevCPU cpuTimes
	prevNet map[string][2]uint64
	prevAt  time.Time
	ready   bool
}

func (s *sampler) sample(now time.Time) (Sample, bool, error) {
	data, err := os.ReadFile(procStat)
	if err != nil {
		return Sample{}, false, err
	}
	cpu, err := parseProcStat(string(data))
	if err != nil {
		return Sample{}, false, err
	}
	netData, _ := os.ReadFile(procNetDev)
	net := parseNetDev(string(netData))

	prevCPU, prevNet, prevAt, ready := s.prevCPU, s.prevNet, s.prevAt, s.ready
	s.prevCPU, s.prevNet, s.prevAt, s.ready = cpu, net, now, true
	if !ready {
		return Sample{}, false, nil
	}

	smp := Sample{T: now.Unix(), CPU: cpuPercent(prevCPU, cpu)}
	var rx, tx uint64
	names := make([]string, 0, len(net))
	for name := range net {
		names = append(names, name)
	}
	counted := countedIfaces(names)
	for name, cur := range net {
		prev, ok := prevNet[name]
		if !ok || !counted[name] {
			continue
		}
		if cur[0] >= prev[0] {
			rx += cur[0] - prev[0]
		}
		if cur[1] >= prev[1] {
			tx += cur[1] - prev[1]
		}
	}
	if secs := now.Sub(prevAt).Seconds(); secs > 0 {
		smp.RX, smp.TX = float64(rx)/secs, float64(tx)/secs
	}
	if data, err := os.ReadFile(procMeminfo); err == nil {
		smp.Mem, smp.Swap, _ = memSwapPercent(string(data))
	}
	if data, err := os.ReadFile(procLoadavg); err == nil {
		if f := strings.Fields(string(data)); len(f) > 0 {
			smp.Load1, _ = strconv.ParseFloat(f[0], 64)
		}
	}
	if disk, err := diskUsage("/"); err == nil { // used+avail > 0, or an error
		// Not UsedPct: that is rounded up to whole percent, too coarse to
		// turn back into bytes on a big disk.
		smp.Disk = float64(disk.Used) / float64(disk.Used+disk.Avail) * 100
	}
	return smp, true, nil
}

// ── Storage ────────────────────────────────────────────────

func metricsFile(dir string, t time.Time) string {
	return filepath.Join(dir, t.UTC().Format(dayLayout)+".csv")
}

func appendSample(dir string, s Sample) error {
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	f, err := os.OpenFile(metricsFile(dir, time.Unix(s.T, 0)), os.O_WRONLY|os.O_APPEND|os.O_CREATE, 0o644)
	if err != nil {
		return err
	}
	if _, err := f.WriteString(s.csv()); err != nil {
		f.Close()
		return err
	}
	return f.Close()
}

// rotateMetrics deletes day files older than metricsKeepDays.
func rotateMetrics(dir string, now time.Time) error {
	entries, err := os.ReadDir(dir)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	cutoff := now.UTC().Truncate(24*time.Hour).AddDate(0, 0, -metricsKeepDays)
	for _, e := range entries {
		day, err := time.Parse(dayLayout, strings.TrimSuffix(e.Name(), ".csv"))
		if err != nil || !strings.HasSuffix(e.Name(), ".csv") || !day.Before(cutoff) {
			continue
		}
		if err := os.Remove(filepath.Join(dir, e.Name())); err != nil {
			return err
		}
	}
	return nil
}

func (d *daemon) metricsLoop(ctx context.Context) {
	var s sampler
	logErr := errLogger("metrics")
	_, _, err := s.sample(time.Now())
	logErr(err)
	logErr(rotateMetrics(d.cfg.MetricsDir, time.Now()))
	lastRotate := time.Now()

	ticker := time.NewTicker(d.cfg.MetricsInterval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case now := <-ticker.C:
			d.heartbeat(now)
			smp, ok, err := s.sample(now)
			if err == nil && ok {
				err = appendSample(d.cfg.MetricsDir, smp)
			}
			logErr(err)
			if now.Sub(lastRotate) >= time.Hour {
				logErr(rotateMetrics(d.cfg.MetricsDir, now))
				lastRotate = now
			}
		}
	}
}

// errLogger logs an error only when it differs from the previous one.
func errLogger(name string) func(error) {
	last := ""
	return func(err error) {
		msg := ""
		if err != nil {
			msg = err.Error()
		}
		if msg != last && msg != "" {
			log.Printf("%s: %s", name, msg)
		}
		last = msg
	}
}

// ── Ranges ─────────────────────────────────────────────────

type rangeSpec struct {
	Name   string
	Points int
	Step   time.Duration
	Tick   time.Duration // time axis: a label every Tick before now
	Title  string
}

var rangeSpecs = []rangeSpec{
	{Name: "1h", Points: 60, Step: time.Minute, Tick: 15 * time.Minute, Title: "1 hour"},
	{Name: "24h", Points: 96, Step: 15 * time.Minute, Tick: 6 * time.Hour, Title: "24 hours"},
	{Name: "7d", Points: 84, Step: 2 * time.Hour, Tick: 24 * time.Hour, Title: "7 days"},
}

// findRange accepts 1h/24h/7d and a few aliases.
func findRange(name string) (rangeSpec, bool) {
	switch strings.ToLower(strings.TrimSpace(name)) {
	case "1h", "h", "hour":
		name = "1h"
	case "24h", "1d", "d", "day", "":
		name = "24h"
	case "7d", "1w", "w", "week":
		name = "7d"
	}
	for _, r := range rangeSpecs {
		if r.Name == name {
			return r, true
		}
	}
	return rangeSpecs[1], false
}

type seriesStats struct {
	Samples                 int
	LastT                   int64   // newest sample
	CPUNow, MemNow, DiskNow float64 // values of the newest sample
	DiskFirst               float64 // disk of the oldest sample: growth over the range
	CPUAvg, CPUMax          float64
	MemAvg, MemMax          float64
	DiskAvg, DiskMax        float64 // root filesystem, % used
	NetAvg, NetMax          float64 // rx+tx, bytes/s
}

// Series is a metrics range aggregated into buckets; NaN marks a gap.
type Series struct {
	Spec                rangeSpec
	CPU, Mem, Disk, Net []float64
	Stats               seriesStats
	// Bytes behind 100% of Mem and Disk, and the totals shown (installed
	// RAM, filesystem size). 0 = unknown: show percentages.
	MemOf, MemTotal, DiskOf, DiskTotal float64
}

// withSizes adds today's RAM and root disk sizes. Older samples are
// converted with them too: right unless the server was resized meanwhile.
func withSizes(s Series) Series {
	if data, err := os.ReadFile(procMeminfo); err == nil {
		if total, _, err := parseMeminfo(string(data)); err == nil {
			s.MemOf, s.MemTotal = float64(total), installedRAM(float64(total))
		}
	}
	if d, err := diskUsage("/"); err == nil {
		s.DiskOf, s.DiskTotal = float64(d.Used+d.Avail), float64(d.Total) // df: Use% is of used+avail
	}
	return s
}

func loadSeries(dir string, spec rangeSpec, now time.Time) Series {
	end := now.Truncate(spec.Step).Add(spec.Step)
	start := end.Add(-time.Duration(spec.Points) * spec.Step)
	s := Series{Spec: spec}
	type acc struct {
		cpu, mem, net, disk float64
		n, diskN            int // disk 0 = not measured (statfs failed)
	}
	buckets := make([]acc, spec.Points)
	st := &s.Stats
	step := int64(spec.Step / time.Second)
	diskSamples, diskT, firstT := 0, int64(0), int64(math.MaxInt64)

	for day := start.UTC().Truncate(24 * time.Hour); day.Before(end); day = day.Add(24 * time.Hour) {
		data, err := os.ReadFile(metricsFile(dir, day))
		if err != nil {
			continue
		}
		for _, line := range strings.Split(string(data), "\n") {
			smp, ok := parseSample(line)
			if !ok || smp.T < start.Unix() || smp.T >= end.Unix() {
				continue
			}
			net := smp.RX + smp.TX
			b := &buckets[(smp.T-start.Unix())/step]
			b.cpu += smp.CPU
			b.mem += smp.Mem
			b.net += net
			b.n++
			st.Samples++
			st.CPUAvg += smp.CPU
			st.MemAvg += smp.Mem
			st.NetAvg += net
			if smp.T >= st.LastT {
				st.LastT, st.CPUNow, st.MemNow = smp.T, smp.CPU, smp.Mem
			}
			st.CPUMax = math.Max(st.CPUMax, smp.CPU)
			st.MemMax = math.Max(st.MemMax, smp.Mem)
			st.NetMax = math.Max(st.NetMax, net)
			if smp.Disk > 0 {
				b.disk += smp.Disk
				b.diskN++
				diskSamples++
				st.DiskAvg += smp.Disk
				st.DiskMax = math.Max(st.DiskMax, smp.Disk)
				if smp.T >= diskT {
					diskT, st.DiskNow = smp.T, smp.Disk
				}
				if smp.T < firstT {
					firstT, st.DiskFirst = smp.T, smp.Disk
				}
			}
		}
	}
	if st.Samples > 0 {
		n := float64(st.Samples)
		st.CPUAvg, st.MemAvg, st.NetAvg = st.CPUAvg/n, st.MemAvg/n, st.NetAvg/n
	}
	if diskSamples > 0 {
		st.DiskAvg /= float64(diskSamples)
	}
	s.CPU = make([]float64, spec.Points)
	s.Mem = make([]float64, spec.Points)
	s.Net = make([]float64, spec.Points)
	s.Disk = make([]float64, spec.Points)
	for i, b := range buckets {
		s.Disk[i] = math.NaN()
		if b.diskN > 0 {
			s.Disk[i] = b.disk / float64(b.diskN)
		}
		if b.n == 0 {
			s.CPU[i], s.Mem[i], s.Net[i] = math.NaN(), math.NaN(), math.NaN()
			continue
		}
		n := float64(b.n)
		s.CPU[i], s.Mem[i], s.Net[i] = b.cpu/n, b.mem/n, b.net/n
	}
	return s
}

// seriesMax is the largest non-gap value (0 when all are gaps).
func seriesMax(vals []float64) float64 {
	m := 0.0
	for _, v := range vals {
		if !math.IsNaN(v) && v > m {
			m = v
		}
	}
	return m
}
