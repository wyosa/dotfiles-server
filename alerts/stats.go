package main

import (
	"fmt"
	"math"
	"strings"
)

const (
	sparkBlocks = "▁▂▃▄▅▆▇█"
	sparkWidth  = 32
)

// sparkline draws vals (scaled to 0..scale) in at most width characters;
// gaps become spaces.
func sparkline(vals []float64, scale float64, width int) string {
	if len(vals) == 0 || width <= 0 {
		return ""
	}
	blocks := []rune(sparkBlocks)
	group := (len(vals) + width - 1) / width
	var b strings.Builder
	for i := 0; i < len(vals); i += group {
		sum, n := 0.0, 0
		for j := i; j < i+group && j < len(vals); j++ {
			if !math.IsNaN(vals[j]) {
				sum += vals[j]
				n++
			}
		}
		if n == 0 {
			b.WriteRune(' ')
			continue
		}
		level := 0
		if scale > 0 {
			level = int(math.Round(sum / float64(n) / scale * 7))
		}
		if level < 0 {
			level = 0
		} else if level > 7 {
			level = 7
		}
		b.WriteRune(blocks[level])
	}
	return strings.TrimRight(b.String(), " ")
}

func formatPct(v float64) string {
	if v < 10 {
		return fmt.Sprintf("%.1f%%", v)
	}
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

// statsText is the text version of the chart (groups, old clients, CLI).
func statsText(s Series, f textFmt) string {
	title := "📈 " + f.esc("Stats · "+s.Spec.Title)
	if f.html {
		title = "📈 <b>" + esc("Stats · "+s.Spec.Title) + "</b>"
	}
	if s.Stats.Samples == 0 {
		return title + "\nNo metrics yet: samples are collected every minute."
	}
	st := s.Stats
	body := strings.Join([]string{
		"CPU " + sparkline(s.CPU, 100, sparkWidth),
		"    avg " + formatPct(st.CPUAvg) + " · max " + formatPct(st.CPUMax),
		"RAM " + sparkline(s.Mem, 100, sparkWidth),
		"    avg " + formatPct(st.MemAvg) + " · max " + formatPct(st.MemMax),
		"Net " + sparkline(s.Net, seriesMax(s.Net), sparkWidth),
		"    avg " + formatRate(st.NetAvg) + " · peak " + formatRate(st.NetMax),
	}, "\n")
	if f.html {
		return title + "\n<pre>" + esc(body) + "</pre>"
	}
	return title + "\n" + body
}

// statsCaption is shown under the widget, and instead of it in clients
// without widget support.
func statsCaption(host string, s Series) string {
	head := "📈 <b>" + esc(host) + "</b> · " + esc(s.Spec.Title)
	st := s.Stats
	if st.Samples == 0 {
		return head + "\nNo metrics yet."
	}
	return fmt.Sprintf("%s\nCPU avg %s · max %s\nRAM avg %s · max %s\nNet avg %s · peak %s", head,
		formatPct(st.CPUAvg), formatPct(st.CPUMax), formatPct(st.MemAvg), formatPct(st.MemMax),
		formatRate(st.NetAvg), formatRate(st.NetMax))
}
