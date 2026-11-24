package main

import (
	"fmt"
	"math"
	"strings"
)

// Sizes and percentages as the bot shows them. Units are binary (as df -h)
// but read KB/MB/GB; a value below 10 gets one decimal.

func formatPct(v float64) string { return fmt.Sprintf("%.0f%%", v) }

// signedPct: "+2%", "-1%", "±0%".
func signedPct(v float64) string {
	switch {
	case math.Abs(v) < 0.5:
		return "±0%"
	case v < 0:
		return "-" + formatPct(-v)
	}
	return "+" + formatPct(v)
}

// sizeUnit is the unit sizes are shown in, chosen by their total.
type sizeUnit struct {
	div  float64
	name string
}

func unitOf(total float64) sizeUnit {
	names := []string{"B", "KB", "MB", "GB", "TB", "PB"}
	u := sizeUnit{div: 1, name: names[0]}
	for i := 1; i < len(names) && total/u.div >= 1024; i++ {
		u.div *= 1024
		u.name = names[i]
	}
	return u
}

// num: one decimal below 10 ("3.6", "8.0"), whole numbers above ("12").
func (u sizeUnit) num(v float64) string {
	v /= u.div
	if u.div > 1 && v < 9.95 {
		return fmt.Sprintf("%.1f", v)
	}
	return fmt.Sprintf("%.0f", v)
}

// size: "5.3GB".
func (u sizeUnit) size(v float64) string { return u.num(v) + u.name }

// delta: "+3.4GB", "-0.5GB", "±0GB".
func (u sizeUnit) delta(v float64) string {
	if math.Abs(v/u.div) < 0.05 {
		return "±0" + u.name
	}
	if v < 0 {
		return "-" + u.size(-v)
	}
	return "+" + u.size(v)
}

// formatSize: "512 B", "1.5 KB", "12 GB" (with a space: in prose).
func formatSize(n float64) string {
	u := unitOf(n)
	return u.num(n) + " " + u.name
}

func formatRate(bps float64) string { return formatSize(bps) + "/s" }

// compactSize: "4GB", "7.6GB", "512MB" (tables, titles, alerts).
func compactSize(n float64) string {
	u := unitOf(n)
	return strings.TrimSuffix(u.num(n), ".0") + u.name
}

// usedOf: "3.6/12GB", both in the unit of the total.
func usedOf(used, total float64) string {
	return unitOf(total).num(used) + "/" + compactSize(total)
}

// shortSize fits bytes (or bytes/s) in chartLabel characters: "0", "512B",
// "68K", "1.5M", "58G".
func shortSize(n float64) string {
	if n < 0.5 {
		return "0"
	}
	units := "BKMGTP"
	i := 0
	for n >= 999.5 && i < len(units)-1 {
		n /= 1024
		i++
	}
	if i > 0 && n < 9.95 {
		return fmt.Sprintf("%.1f%c", n, units[i])
	}
	return fmt.Sprintf("%.0f%c", n, units[i])
}
