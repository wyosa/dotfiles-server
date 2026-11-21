package main

import (
	"fmt"
	"math"
	"strings"
	"time"
)

const (
	sparkBlocks = "▁▂▃▄▅▆▇█"
	sparkWidth  = 28   // fits a phone screen in <code> without wrapping
	minPctSpan  = 10.0 // percentage points: small wobbles stay small
)

// resample reduces vals to width points, keeping the maximum of each group
// so peaks stay visible (NaN = gap).
func resample(vals []float64, width int) []float64 {
	n := len(vals)
	if n <= width {
		return vals
	}
	out := make([]float64, width)
	for i := range out {
		from, to := i*n/width, (i+1)*n/width
		if to <= from {
			to = from + 1
		}
		out[i] = math.NaN()
		for _, v := range vals[from:to] {
			if !math.IsNaN(v) && (math.IsNaN(out[i]) || v > out[i]) {
				out[i] = v
			}
		}
	}
	return out
}

// pctScale is the display range for a percentage series: its own min..max,
// widened to at least minPctSpan points and kept within 0..100.
func pctScale(vals []float64) (lo, hi float64) {
	lo, hi = math.Inf(1), math.Inf(-1)
	for _, v := range vals {
		if !math.IsNaN(v) {
			lo, hi = math.Min(lo, v), math.Max(hi, v)
		}
	}
	if math.IsInf(lo, 0) {
		return 0, 100
	}
	if span := hi - lo; span < minPctSpan {
		mid := (lo + hi) / 2
		lo, hi = mid-minPctSpan/2, mid+minPctSpan/2
	}
	if lo < 0 {
		lo, hi = 0, hi-lo
	}
	if hi > 100 {
		lo, hi = math.Max(0, lo-(hi-100)), 100
	}
	return lo, hi
}

// sparkline draws vals scaled to lo..hi in sparkWidth characters; gaps are spaces.
func sparkline(vals []float64, lo, hi float64) string {
	blocks := []rune(sparkBlocks)
	var b strings.Builder
	for _, v := range resample(vals, sparkWidth) {
		if math.IsNaN(v) {
			b.WriteRune(' ')
			continue
		}
		level := 0
		if hi > lo {
			level = int(math.Round((v - lo) / (hi - lo) * 7))
		}
		if level < 0 {
			level = 0
		} else if level > 7 {
			level = 7
		}
		b.WriteRune(blocks[level])
	}
	return b.String()
}

func formatPct(v float64) string {
	return fmt.Sprintf("%.0f%%", v)
}

func formatRate(bps float64) string {
	units := []string{"B/s", "KB/s", "MB/s", "GB/s"}
	i := 0
	for bps >= 1024 && i < len(units)-1 {
		bps /= 1024
		i++
	}
	if i > 0 && bps < 10 {
		return fmt.Sprintf("%.1f %s", bps, units[i])
	}
	return fmt.Sprintf("%.0f %s", bps, units[i])
}

// rangeFooter shows the period covered, in the server's time zone.
func rangeFooter(s Series) string {
	start := s.End.Add(-time.Duration(s.Spec.Points) * s.Spec.Step)
	layout := "15:04"
	if s.Spec.Step >= time.Hour {
		layout = "Mon 15:04"
	}
	return start.Local().Format(layout) + " → " + s.End.Local().Format(layout)
}

// statsText is the text chart: the Graphs view, groups, and the CLI.
func statsText(s Series, f textFmt) string {
	b := func(t string) string {
		if f.html {
			return "<b>" + esc(t) + "</b>"
		}
		return t
	}
	code := func(t string) string {
		if f.html {
			return "<code>" + t + "</code>"
		}
		return t
	}
	italic := func(t string) string {
		if f.html {
			return "<i>" + esc(t) + "</i>"
		}
		return t
	}
	head := "∿ " + b("Graphs")
	st := s.Stats
	if st.Samples == 0 {
		return head + "\n\nNo metrics yet: samples are taken every minute.\n\n" + italic(s.Spec.Title)
	}
	cpuLo, cpuHi := pctScale(s.CPU)
	memLo, memHi := pctScale(s.Mem)
	return strings.Join([]string{
		head,
		"",
		b("CPU") + "  now " + formatPct(st.CPUNow) + " · avg " + formatPct(st.CPUAvg) + " · max " + formatPct(st.CPUMax),
		code(sparkline(s.CPU, cpuLo, cpuHi)),
		"",
		b("RAM") + "  now " + formatPct(st.MemNow) + " · avg " + formatPct(st.MemAvg) + " · max " + formatPct(st.MemMax),
		code(sparkline(s.Mem, memLo, memHi)),
		"",
		b("Net") + "  avg " + formatRate(st.NetAvg) + " · peak " + formatRate(st.NetMax),
		code(sparkline(s.Net, 0, seriesMax(s.Net))),
		"",
		italic(s.Spec.Title + " · " + rangeFooter(s)),
	}, "\n")
}

// statsCaption is shown under the widget, and instead of it in clients
// without widget support.
func statsCaption(s Series) string {
	head := title("∿", "Graphs")
	st := s.Stats
	if st.Samples == 0 {
		return head + "\nNo metrics yet."
	}
	return fmt.Sprintf("%s\nCPU avg %s · max %s\nRAM avg %s · max %s\nNet avg %s · peak %s\n<i>%s</i>", head,
		formatPct(st.CPUAvg), formatPct(st.CPUMax), formatPct(st.MemAvg), formatPct(st.MemMax),
		formatRate(st.NetAvg), formatRate(st.NetMax), esc(s.Spec.Title))
}
