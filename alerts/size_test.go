package main

import (
	"testing"
)

// Sizes: binary units read KB/MB/GB, one decimal below 10.
func TestSizes(t *testing.T) {
	for v, want := range map[float64]string{0: "0 B", 12303924 * 1024: "12 GB", 7.6 * (1 << 30): "7.6 GB", 85 * (1 << 30): "85 GB", 1.8 * (1 << 40): "1.8 TB"} {
		if got := formatSize(v); got != want {
			t.Errorf("formatSize(%v) = %q, want %q", v, got, want)
		}
	}
	for v, want := range map[float64]string{0: "0 B/s", 512: "512 B/s", 1536: "1.5 KB/s", 20 * 1024 * 1024: "20 MB/s"} {
		if got := formatRate(v); got != want {
			t.Errorf("formatRate(%v) = %q, want %q", v, got, want)
		}
	}
	for v, want := range map[float64]string{512: "512B", 1536: "1.5KB", 21_582_000_000: "20GB", 3 << 40: "3TB", 8 << 30: "8GB", 7.6 * (1 << 30): "7.6GB"} {
		if got := compactSize(v); got != want {
			t.Errorf("compactSize(%v) = %s, want %s", v, got, want)
		}
	}
	gb := float64(1 << 30)
	for _, c := range []struct{ got, want string }{
		{usedOf(3.6*gb, 12*gb), "3.6/12GB"},
		{usedOf(56*gb, 85*gb), "56/85GB"},
		{usedOf(0.9*gb, 8*gb), "0.9/8GB"},
		{usedOf(300<<20, 1.8*(1<<40)), "0.0/1.8TB"},
		{unitOf(12 * gb).delta(3.4 * gb), "+3.4GB"},
		{unitOf(85 * gb).delta(-34 * gb), "-34GB"},
		{unitOf(85 * gb).delta(10 << 20), "±0GB"},
		{signedPct(2.2), "+2%"},
		{signedPct(-0.2), "±0%"},
	} {
		if c.got != c.want {
			t.Errorf("got %q, want %q", c.got, c.want)
		}
	}
	for v, want := range map[float64]string{0: "0", 512: "512B", 999: "999B", 1000: "1.0K", 68000: "66K", 1.5 * 1024 * 1024: "1.5M", 950e6: "906M"} {
		if got := shortSize(v); got != want {
			t.Errorf("shortSize(%v) = %q, want %q", v, got, want)
		}
	}
	for v := 1.0; v < 1e13; v *= 1.37 {
		if got := shortSize(v); len(got) > chartLabel {
			t.Errorf("shortSize(%v) = %q is wider than the scale", v, got)
		}
	}
}
