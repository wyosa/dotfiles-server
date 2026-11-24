package main

import (
	"math"
	"strings"
	"testing"
	"time"
)

// chartLineMax is the widest chart line: scale, axis, data.
const chartLineMax = chartLabel + 1 + chartWidth

// fullSeries has data in every bucket with extreme values.
func fullSeries(spec rangeSpec) Series {
	s := Series{Spec: spec}
	for i := 0; i < spec.Points; i++ {
		s.CPU = append(s.CPU, float64(i%101))
		s.Mem = append(s.Mem, 100)
		s.Net = append(s.Net, float64(i)*1e7)
		s.Disk = append(s.Disk, 60+float64(i%9))
	}
	s.Stats = seriesStats{Samples: 10080, CPUAvg: 55.55, CPUMax: 100, MemAvg: 99.99, MemMax: 100, DiskNow: 67, DiskMax: 68, NetAvg: 123456789.4, NetMax: 9876543210}
	return s
}

func TestSparkline(t *testing.T) {
	// 4 values stretched to 44 columns: 11 each. 0 is the ▁ baseline, a gap
	// is blank.
	rep := strings.Repeat
	if got, want := sparkline([]float64{0, 100, math.NaN(), 50}, 0, 100), rep("▁", 11)+rep("█", 11)+rep(" ", 11)+rep("▅", 11); got != want {
		t.Errorf("sparkline = %q", got)
	}
	for _, n := range []int{0, 10, 60, 84, 96} {
		if got := sparkline(make([]float64, n), 0, 100); len([]rune(got)) != chartWidth {
			t.Errorf("%d points → %d columns", n, len([]rune(got)))
		}
	}
	// Own min..max: a 20→60% series uses the full block range.
	if got := sparkline([]float64{20, 60}, 20, 60); !strings.HasPrefix(got, "▁") || !strings.HasSuffix(got, "█") {
		t.Errorf("scaled = %q", got)
	}
	if l := chartLine([]float64{20, 60}, 20, 60, formatPct); !strings.HasPrefix(l, " 60%▕▁") || len([]rune(l)) != chartLineMax {
		t.Errorf("chart line = %q", l)
	}
}

func TestPctScaleAndResample(t *testing.T) {
	// A flat-ish series gets at least a 10-point span: 36..38% stays low-contrast.
	lo, hi := pctScale([]float64{36, 37, 38, math.NaN()})
	if hi-lo != minPctSpan || lo != 32 {
		t.Errorf("pctScale = %v..%v", lo, hi)
	}
	if lo, hi := pctScale([]float64{1, 2}); lo != 0 || hi != 10 {
		t.Errorf("near zero: %v..%v", lo, hi)
	}
	if lo, hi := pctScale([]float64{97, 99}); lo != 90 || hi != 100 {
		t.Errorf("near 100: %v..%v", lo, hi)
	}
	if lo, hi := pctScale([]float64{5, 80}); lo != 5 || hi != 80 {
		t.Errorf("wide: %v..%v", lo, hi)
	}
	r := resample([]float64{1, 3, math.NaN(), math.NaN(), 5, 7}, 3)
	if r[0] != 3 || !math.IsNaN(r[1]) || r[2] != 7 { // max per group keeps peaks
		t.Errorf("resample = %v", r)
	}
	if r := resample([]float64{1, 2}, 4); r[0] != 1 || r[1] != 1 || r[2] != 2 || r[3] != 2 {
		t.Errorf("stretch = %v", r)
	}
	if r := resample(nil, 2); !math.IsNaN(r[0]) || !math.IsNaN(r[1]) {
		t.Errorf("empty = %v", r)
	}
}

func TestTimeAxis(t *testing.T) {
	pad := strings.Repeat(" ", chartLabel+1)
	want := map[string]string{
		"1h":  pad + "-60m     -45m       -30m      -15m       now",
		"24h": pad + "-24h     -18h       -12h       -6h       now",
		"7d":  pad + "-7d  -6d   -5d   -4d    -3d   -2d   -1d  now",
	}
	for _, spec := range rangeSpecs {
		got := timeAxis(spec)
		if got != want[spec.Name] {
			t.Errorf("%s axis:\n%q\nwant\n%q", spec.Name, got, want[spec.Name])
		}
		if n := len([]rune(got)); n != chartLineMax {
			t.Errorf("%s axis is %d columns, charts are %d", spec.Name, n, chartLineMax)
		}
	}
	// Labels that would collide are dropped, "now" and the start stay.
	dense := rangeSpec{Points: 60, Step: time.Minute, Tick: time.Minute}
	if got := timeAxis(dense); !strings.HasPrefix(got, pad+"-60m ") || !strings.HasSuffix(got, " now") || strings.Contains(got, "  -1m") {
		t.Errorf("dense axis = %q", got)
	}
}

func TestStatsText(t *testing.T) {
	s := fullSeries(rangeSpecs[1])
	s.Stats.CPUNow, s.Stats.MemNow, s.Stats.DiskFirst = 12, 37, 66
	html := statsText(s, htmlFmt)
	for _, want := range []string{
		"∿ <b>Graphs</b>\n\n<b>24 hours</b>\n\n<b>CPU</b>  now 12% · avg 56% · max 100%\n<code> 95%▕▁",
		"</code>\n\n<b>RAM</b>  now 37% · avg 100% · max 100%\n<code>100%▕█",
		"</code>\n\n<b>Disk</b>  now 67% · +1%\n<code> 69%▕",
		"peak 9.2 GB/s\n<code>906M▕▁", "█</code>\n<code>     -24h",
	} {
		if !strings.Contains(html, want) {
			t.Errorf("missing %q in:\n%s", want, html)
		}
	}
	if !strings.HasSuffix(html, "now</code>") {
		t.Error("the time axis must end the message")
	}
	if strings.Contains(html, "<pre>") {
		t.Error("charts must be inline code: <pre> adds a frame and padding")
	}
	plain := statsText(s, plainFmt)
	if strings.Contains(plain, "<") || !strings.Contains(plain, "\n 95%▕") {
		t.Errorf("plain:\n%s", plain)
	}
	if !strings.Contains(statsText(Series{Spec: rangeSpecs[0]}, htmlFmt), "No metrics yet") {
		t.Error("empty series text")
	}
}

// RAM and disk are shown in bytes when their size is known.
func TestRAMAndDiskLines(t *testing.T) {
	gb := float64(1 << 30)
	st := seriesStats{MemNow: 30, MemAvg: 44, MemMax: 66.7, DiskNow: 66, DiskFirst: 26}
	if got := ramLine(st, 11.7*gb, 12*gb); got != "now 3.5/12GB · avg 5.1GB · max 7.8GB" {
		t.Errorf("ramLine = %q", got)
	}
	if got := diskLine(st, 85*gb, 85*gb); got != "now 56/85GB · +34GB" {
		t.Errorf("diskLine = %q", got)
	}
	if got := ramLine(st, 0, 0) + " | " + diskLine(st, 0, 0); got != "now 30% · avg 44% · max 67% | now 66% · +40%" {
		t.Errorf("without sizes: %q", got)
	}
	if got := bytesScale(12 * gb)(44); got != "5.3G" {
		t.Errorf("scale = %q", got)
	}
	if got := bytesScale(0)(44); got != "44%" {
		t.Errorf("scale without size = %q", got)
	}

	s := fullSeries(rangeSpecs[1])
	s.MemOf, s.MemTotal, s.DiskOf, s.DiskTotal = 12*gb, 12*gb, 85*gb, 85*gb
	s.Stats.MemNow, s.Stats.DiskFirst = 100, 60
	html := statsText(s, htmlFmt)
	for _, want := range []string{"<b>RAM</b>  now 12/12GB · avg 12GB · max 12GB\n<code> 12G▕", "<b>Disk</b>  now 57/85GB · +6.0GB\n<code> 59G▕"} {
		if !strings.Contains(html, want) {
			t.Errorf("missing %q in:\n%s", want, html)
		}
	}
}
