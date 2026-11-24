package main

import (
	"fmt"
	"math"
	"strings"
	"time"
)

// A chart is one line of block characters in inline <code>, as wide as a
// Telegram Desktop message gets (msgMaxWidth 430 px ≈ 50 monospace
// characters). A phone shows ~34, so there the chart lines wrap. Several
// lines per chart look broken: clients leave gaps between lines and seams
// between columns.
const (
	sparkBlocks = "▁▂▃▄▅▆▇█"
	chartWidth  = 44   // data columns
	chartLabel  = 4    // top of the scale left of the chart: "100%", "5.3G"
	chartAxis   = "▕"  // between the scale and the data
	minPctSpan  = 10.0 // percentage points: small wobbles stay small

	chartLineMax = chartLabel + 1 + chartWidth
)

// resample stretches or reduces vals to exactly width points, keeping the
// maximum of each group so peaks stay visible (NaN = gap).
func resample(vals []float64, width int) []float64 {
	out := make([]float64, width)
	n := len(vals)
	for i := range out {
		out[i] = math.NaN()
		if n == 0 {
			continue
		}
		from, to := i*n/width, (i+1)*n/width
		if to <= from {
			to = from + 1
		}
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

// sparkline draws vals scaled to lo..hi in chartWidth block characters. The
// lowest level is ▁, so a zero still shows a baseline; a gap (NaN) is blank.
func sparkline(vals []float64, lo, hi float64) string {
	blocks := []rune(sparkBlocks)
	var b strings.Builder
	for _, v := range resample(vals, chartWidth) {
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

// chartLine puts the top of the scale in front of the sparkline: " 36%▕▃▅█▂".
func chartLine(vals []float64, lo, hi float64, label func(float64) string) string {
	return fmt.Sprintf("%*s%s%s", chartLabel, label(hi), chartAxis, sparkline(vals, lo, hi))
}

// agoLabel: "-45m", "-18h", "-2d", in the unit of the axis ticks.
func agoLabel(d, tick time.Duration) string {
	switch {
	case tick%(24*time.Hour) == 0:
		return fmt.Sprintf("-%dd", d/(24*time.Hour))
	case tick%time.Hour == 0:
		return fmt.Sprintf("-%dh", d/time.Hour)
	}
	return fmt.Sprintf("-%dm", d/time.Minute)
}

// timeAxis labels the chart columns with the time before now, so it reads
// the same in every time zone: "-24h  -18h  -12h  -6h  now". A label that
// would touch its neighbour is left out.
func timeAxis(spec rangeSpec) string {
	row := []rune(strings.Repeat(" ", chartWidth))
	taken := make([]bool, chartWidth)
	place := func(col int, text string) {
		r := []rune(text)
		start := col - len(r)/2
		if start < 0 {
			start = 0
		} else if start > chartWidth-len(r) {
			start = chartWidth - len(r)
		}
		for i := start - 1; i <= start+len(r); i++ {
			if i >= 0 && i < chartWidth && taken[i] {
				return
			}
		}
		for i, c := range r {
			row[start+i] = c
			taken[start+i] = true
		}
	}
	total := time.Duration(spec.Points) * spec.Step
	col := func(ago time.Duration) int {
		return int(math.Round(float64(total-ago) / float64(total) * float64(chartWidth-1)))
	}
	tick := spec.Tick
	if tick <= 0 {
		tick = total
	}
	place(0, agoLabel(total, tick))
	place(chartWidth-1, "now")
	for ago := total - tick; ago > 0; ago -= tick {
		place(col(ago), agoLabel(ago, tick))
	}
	return strings.Repeat(" ", chartLabel+len([]rune(chartAxis))) + strings.TrimRight(string(row), " ")
}

// ramLine: "now 3.6/12GB · avg 5.3GB · max 8.0GB" (percent without sizes).
func ramLine(st seriesStats, of, total float64) string {
	if of <= 0 || total <= 0 {
		return "now " + formatPct(st.MemNow) + " · avg " + formatPct(st.MemAvg) + " · max " + formatPct(st.MemMax)
	}
	u, b := unitOf(total), func(pct float64) float64 { return pct / 100 * of }
	return "now " + usedOf(b(st.MemNow), total) + " · avg " + u.size(b(st.MemAvg)) + " · max " + u.size(b(st.MemMax))
}

// diskLine: "now 56/85GB · +3.4GB", used now and the growth over the range.
func diskLine(st seriesStats, of, total float64) string {
	if of <= 0 || total <= 0 {
		return "now " + formatPct(st.DiskNow) + " · " + signedPct(st.DiskNow-st.DiskFirst)
	}
	u, b := unitOf(total), func(pct float64) float64 { return pct / 100 * of }
	return "now " + usedOf(b(st.DiskNow), total) + " · " + u.delta(b(st.DiskNow-st.DiskFirst))
}

// bytesScale labels the top of a percentage chart in bytes ("5.3G") when
// the size behind it is known.
func bytesScale(of float64) func(float64) string {
	if of <= 0 {
		return formatPct
	}
	return func(pct float64) string { return shortSize(pct / 100 * of) }
}

// statsText is the text chart: the Graphs view and the CLI. The period is
// under the title; the charts share one time axis under the last of them.
func statsText(s Series, f textFmt) string {
	b := func(t string) string {
		if f.html {
			return "<b>" + esc(t) + "</b>"
		}
		return t
	}
	head := "∿ " + b("Graphs") + "\n\n" + b(s.Spec.Title)
	st := s.Stats
	if st.Samples == 0 {
		return head + "\n\nNo metrics yet: samples are taken every minute."
	}
	lines := []string{head}
	add := func(name, values string, chart ...string) {
		lines = append(lines, "", b(name)+"  "+f.esc(values))
		for _, l := range chart {
			lines = append(lines, f.code(l))
		}
	}
	cpuLo, cpuHi := pctScale(s.CPU)
	add("CPU", "now "+formatPct(st.CPUNow)+" · avg "+formatPct(st.CPUAvg)+" · max "+formatPct(st.CPUMax),
		chartLine(s.CPU, cpuLo, cpuHi, formatPct))
	memLo, memHi := pctScale(s.Mem)
	add("RAM", ramLine(st, s.MemOf, s.MemTotal), chartLine(s.Mem, memLo, memHi, bytesScale(s.MemOf)))
	if st.DiskMax > 0 {
		diskLo, diskHi := pctScale(s.Disk)
		add("Disk", diskLine(st, s.DiskOf, s.DiskTotal), chartLine(s.Disk, diskLo, diskHi, bytesScale(s.DiskOf)))
	}
	add("Net", "avg "+formatRate(st.NetAvg)+" · peak "+formatRate(st.NetMax),
		chartLine(s.Net, 0, seriesMax(s.Net), shortSize), timeAxis(s.Spec))
	return strings.Join(lines, "\n")
}
