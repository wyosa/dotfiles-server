package main

import (
	"math"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestParseProcStatAndCPUPercent(t *testing.T) {
	prev, err := parseProcStat("cpu  100 0 100 700 100 0 0 0 0 0\ncpu0 1 2 3 4\n")
	if err != nil {
		t.Fatal(err)
	}
	cur, _ := parseProcStat("cpu  250 0 250 1300 200 0 0 0 0 0\n")
	// delta total 1000, idle (idle+iowait) 700 → 30%
	if got := cpuPercent(prev, cur); math.Abs(got-30) > 0.001 {
		t.Errorf("cpu = %v", got)
	}
	if cpuPercent(cur, cur) != 0 {
		t.Error("no delta must be 0")
	}
	if _, err := parseProcStat("intr 1 2 3"); err == nil {
		t.Error("expected error")
	}
}

func TestParseNetDev(t *testing.T) {
	data := `Inter-|   Receive                                                |  Transmit
 face |bytes    packets errs drop fifo frame compressed multicast|bytes    packets errs drop fifo colls carrier compressed
    lo: 1000 10 0 0 0 0 0 0 1000 10 0 0 0 0 0 0
  eth0: 5000 50 0 0 0 0 0 0 7000 70 0 0 0 0 0 0
docker0: 99 1 0 0 0 0 0 0 99 1 0 0 0 0 0 0
`
	got := parseNetDev(data)
	if got["eth0"] != [2]uint64{5000, 7000} || got["lo"] != [2]uint64{1000, 1000} || len(got) != 3 {
		t.Errorf("got %v", got)
	}
	for name, want := range map[string]bool{"eth0": true, "ens3": true, "wg0": true, "lo": false, "veth12ab": false, "docker0": false, "br-1a2b": false, "virbr0": false} {
		if netIfaceIncluded(name) != want {
			t.Errorf("netIfaceIncluded(%s) != %v", name, want)
		}
	}
}

func TestMemSwapPercent(t *testing.T) {
	mem, swap, err := memSwapPercent("MemTotal: 1000 kB\nMemAvailable: 250 kB\nSwapTotal: 200 kB\nSwapFree: 150 kB\n")
	if err != nil || mem != 75 || swap != 25 {
		t.Errorf("mem=%v swap=%v err=%v", mem, swap, err)
	}
	if _, swap, _ := memSwapPercent("MemTotal: 1000 kB\nMemAvailable: 250 kB\nSwapTotal: 0 kB\nSwapFree: 0 kB\n"); swap != 0 {
		t.Error("no swap must be 0%")
	}
}

func writeFixture(t *testing.T, path *string, content string) {
	t.Helper()
	old := *path
	*path = filepath.Join(t.TempDir(), filepath.Base(old))
	if err := os.WriteFile(*path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { *path = old })
}

func TestSampler(t *testing.T) {
	writeFixture(t, &procStat, "cpu  100 0 100 800 0 0 0 0\n")
	writeFixture(t, &procNetDev, "eth0: 1000 0 0 0 0 0 0 0 2000 0 0 0 0 0 0 0\nlo: 5 0 0 0 0 0 0 0 5 0 0 0 0 0 0 0\n")
	writeFixture(t, &procMeminfo, "MemTotal: 1000 kB\nMemAvailable: 400 kB\n")
	writeFixture(t, &procLoadavg, "0.42 0.30 0.20 1/100 123\n")

	var s sampler
	t0 := time.Unix(1_700_000_000, 0)
	if _, ok, err := s.sample(t0); ok || err != nil {
		t.Fatalf("baseline: ok=%v err=%v", ok, err)
	}
	if err := os.WriteFile(procStat, []byte("cpu  150 0 150 900 0 0 0 0\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(procNetDev, []byte("eth0: 7000 0 0 0 0 0 0 0 2600 0 0 0 0 0 0 0\nlo: 999 0 0 0 0 0 0 0 999 0 0 0 0 0 0 0\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	smp, ok, err := s.sample(t0.Add(60 * time.Second))
	if !ok || err != nil {
		t.Fatalf("ok=%v err=%v", ok, err)
	}
	if smp.CPU != 50 || smp.Mem != 60 || smp.Load1 != 0.42 || smp.RX != 100 || smp.TX != 10 || smp.T != t0.Unix()+60 {
		t.Errorf("sample = %+v", smp)
	}
}

func TestSampleCSVRoundTrip(t *testing.T) {
	s := Sample{T: 1700000000, CPU: 12.34, Mem: 50, Swap: 1.5, Load1: 0.257, Disk: 61, RX: 1234.4, TX: 99.6}
	line := s.csv()
	if line != "1700000000,12.3,50.0,1.5,0.26,61.0,1234,100\n" {
		t.Errorf("csv = %q", line)
	}
	back, ok := parseSample(line)
	if !ok || back.CPU != 12.3 || back.RX != 1234 {
		t.Errorf("parse = %+v %v", back, ok)
	}
	for _, bad := range []string{"", "1,2,3", "x,1,1,1,1,1,1,1", "1,NaN,1,1,1,1,1,1"} {
		if _, ok := parseSample(bad); ok {
			t.Errorf("parsed %q", bad)
		}
	}
}

func TestLoadSeriesBucketsAndGaps(t *testing.T) {
	dir := t.TempDir()
	now := time.Date(2026, 11, 21, 0, 30, 20, 0, time.UTC) // crosses midnight for 1h
	spec, _ := findRange("1h")
	// One sample per minute for the last 60 minutes, except a 10-minute gap.
	for i := 0; i < 60; i++ {
		if i >= 20 && i < 30 {
			continue
		}
		ts := now.Add(-time.Duration(i) * time.Minute)
		s := Sample{T: ts.Unix(), CPU: 10, Mem: 40, RX: 1000, TX: 1000}
		if i == 5 {
			s.CPU, s.RX = 90, 9000
		}
		if err := appendSample(dir, s); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := os.Stat(filepath.Join(dir, "2026-11-20.csv")); err != nil {
		t.Errorf("previous UTC day file missing: %v", err)
	}
	s := loadSeries(dir, spec, now)
	if len(s.CPU) != 60 || s.End != time.Date(2026, 11, 21, 0, 31, 0, 0, time.UTC) {
		t.Fatalf("len=%d end=%s", len(s.CPU), s.End)
	}
	gaps := 0
	for _, v := range s.CPU {
		if math.IsNaN(v) {
			gaps++
		}
	}
	if gaps < 10 || gaps > 11 {
		t.Errorf("gaps = %d, want 10 (+1 for the window edge)", gaps)
	}
	st := s.Stats
	if st.Samples != 50 || st.CPUMax != 90 || st.MemMax != 40 || st.NetMax != 10000 {
		t.Errorf("stats = %+v", st)
	}
	if math.Abs(st.CPUAvg-(49*10+90)/50.0) > 1e-9 {
		t.Errorf("cpu avg = %v", st.CPUAvg)
	}

	spec7, _ := findRange("week")
	week := loadSeries(dir, spec7, now)
	if len(week.CPU) != 84 || week.Spec.Step != 2*time.Hour || week.Stats.Samples != 50 {
		t.Errorf("7d: len=%d samples=%d", len(week.CPU), week.Stats.Samples)
	}
	empty := loadSeries(filepath.Join(dir, "missing"), spec, now)
	if empty.Stats.Samples != 0 || !math.IsNaN(empty.CPU[0]) {
		t.Error("missing dir must give an empty series")
	}
}

func TestRotateMetrics(t *testing.T) {
	dir := t.TempDir()
	now := time.Date(2026, 11, 21, 12, 0, 0, 0, time.UTC)
	for _, name := range []string{"2026-11-12.csv", "2026-11-13.csv", "2026-11-14.csv", "2026-11-21.csv", "notes.txt"} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte("x\n"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if err := rotateMetrics(dir, now); err != nil {
		t.Fatal(err)
	}
	entries, _ := os.ReadDir(dir)
	var left []string
	for _, e := range entries {
		left = append(left, e.Name())
	}
	if strings.Join(left, " ") != "2026-11-13.csv 2026-11-14.csv 2026-11-21.csv notes.txt" {
		t.Errorf("left = %v", left)
	}
	if err := rotateMetrics(filepath.Join(dir, "nope"), now); err != nil {
		t.Errorf("missing dir: %v", err)
	}
}

func TestFindRange(t *testing.T) {
	for in, want := range map[string]string{"": "24h", "1h": "1h", "HOUR": "1h", "day": "24h", "7d": "7d", "week": "7d"} {
		if r, ok := findRange(in); !ok || r.Name != want {
			t.Errorf("findRange(%q) = %s %v", in, r.Name, ok)
		}
	}
	if _, ok := findRange("1y"); ok {
		t.Error("1y accepted")
	}
	points := map[string]int{"1h": 60, "24h": 96, "7d": 84}
	for _, r := range rangeSpecs {
		if r.Points != points[r.Name] {
			t.Errorf("%s points = %d", r.Name, r.Points)
		}
	}
}
