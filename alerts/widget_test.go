package main

import (
	"bytes"
	"compress/zlib"
	"encoding/json"
	"math"
	"strings"
	"testing"
	"time"
)

func TestWidgetHTMLLimits(t *testing.T) {
	if n := len(widgetHTML); n < 1 || n > 32768 {
		t.Fatalf("html is %d bytes, limit 32768", n)
	}
	var buf bytes.Buffer
	w, _ := zlib.NewWriterLevel(&buf, 9)
	_, _ = w.Write([]byte(widgetHTML))
	_ = w.Close()
	if buf.Len() > 4096 {
		t.Fatalf("html compresses to %d bytes, limit 4096", buf.Len())
	}
	t.Logf("widget.html: %d bytes, %d compressed", len(widgetHTML), buf.Len())
	for _, banned := range []string{"fetch(", "XMLHttpRequest", "WebSocket", "vh;", "vh}", "<input", "<select", "clipPath", "<mask", "<marker", "<filter", "getImageData", "overflow:scroll", "overflow:auto", "http://", "https://"} {
		if strings.Contains(widgetHTML, banned) {
			t.Errorf("widget.html uses %q, which widgets do not allow", banned)
		}
	}
}

// fullSeries has data in every bucket with extreme values.
func fullSeries(spec rangeSpec) Series {
	s := Series{Spec: spec, End: time.Unix(1_763_700_000, 0)}
	for i := 0; i < spec.Points; i++ {
		s.CPU = append(s.CPU, float64(i%101))
		s.Mem = append(s.Mem, 100)
		s.Net = append(s.Net, float64(i)*1e7)
	}
	s.Stats = seriesStats{Samples: 10080, CPUAvg: 55.55, CPUMax: 100, MemAvg: 99.99, MemMax: 100, NetAvg: 123456789.4, NetMax: 9876543210}
	return s
}

func TestPayloadSizeAndRoundTrip(t *testing.T) {
	host := strings.Repeat("очень-длинное-имя<&>", 10)
	for _, spec := range rangeSpecs {
		p := encodePayload(host, fullSeries(spec))
		if len(p) > widgetDataMax {
			t.Errorf("%s payload is %d bytes, limit %d", spec.Name, len(p), widgetDataMax)
		}
		var w widgetPayload
		if err := json.Unmarshal([]byte(p), &w); err != nil {
			t.Fatalf("%s: %v", spec.Name, err)
		}
		if w.V != 1 || w.Range != spec.Name || len(w.CPU) != spec.Points || len(w.Mem) != spec.Points || len(w.Net) != spec.Points || len(w.Stats) != 6 {
			t.Errorf("%s: bad payload %s", spec.Name, p)
		}
		if w.Step != int64(spec.Step/time.Second) || len([]rune(w.Host)) != maxPayloadHost {
			t.Errorf("%s: step=%d host=%q", spec.Name, w.Step, w.Host)
		}
		t.Logf("%s payload: %d bytes", spec.Name, len(p))
	}
}

func TestQuantize(t *testing.T) {
	q := quantize([]float64{0, 50, 100, math.NaN(), 150, -3}, 100)
	if q != "Ag_._A" {
		t.Errorf("quantize = %q", q)
	}
	back := dequantize(q)
	if back[0] != 0 || back[2] != 1 || !math.IsNaN(back[3]) || math.Abs(back[1]-0.5) > 1.0/63 {
		t.Errorf("dequantize = %v", back)
	}
	if quantize([]float64{5}, 0) != "A" {
		t.Error("zero scale must give level 0")
	}
}

func TestEmptyPayload(t *testing.T) {
	spec, _ := findRange("24h")
	p := encodePayload("srv", loadSeries(t.TempDir(), spec, time.Now()))
	if !strings.Contains(p, `"a":[-1,-1,-1,-1,-1,-1]`) || !strings.Contains(p, strings.Repeat(".", 96)) {
		t.Errorf("empty payload = %s", p)
	}
}

func TestSparklineAndStatsText(t *testing.T) {
	if got := sparkline([]float64{0, 100, math.NaN(), 50}, 100, 10); got != "▁█ ▅" {
		t.Errorf("sparkline = %q", got)
	}
	vals := make([]float64, 96)
	if got := sparkline(vals, 100, 32); len([]rune(got)) != 32 {
		t.Errorf("96 points → %d chars", len([]rune(got)))
	}
	s := fullSeries(rangeSpecs[1])
	html := statsText(s, htmlFmt)
	if !strings.Contains(html, "<pre>CPU ") || !strings.Contains(html, "peak 9.2 GB/s") || !strings.Contains(html, "last 24 hours") {
		t.Errorf("stats text:\n%s", html)
	}
	if plain := statsText(s, plainFmt); strings.Contains(plain, "<") {
		t.Errorf("plain contains tags:\n%s", plain)
	}
	if !strings.Contains(statsText(Series{Spec: rangeSpecs[0]}, htmlFmt), "No metrics yet") {
		t.Error("empty series text")
	}
	if c := statsCaption("a<b", s); !strings.Contains(c, "a&lt;b") || utf16Len(c) > 1024 {
		t.Errorf("caption = %q", c)
	}
}

func TestFormatRate(t *testing.T) {
	for v, want := range map[float64]string{0: "0 B/s", 512: "512 B/s", 1536: "1.5 KB/s", 20 * 1024 * 1024: "20 MB/s"} {
		if got := formatRate(v); got != want {
			t.Errorf("formatRate(%v) = %q, want %q", v, got, want)
		}
	}
}

func TestPreviewHTML(t *testing.T) {
	html, err := previewHTML("dark", "7d", map[string]string{"7d": `{"v":1}`})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(html, "window.TelegramWidget=") || !strings.Contains(html, `colorScheme:"dark"`) || strings.Index(html, "TelegramWidget=") > strings.Index(html, "const W=window.TelegramWidget") {
		t.Error("stub must be defined before the widget script")
	}
	if _, err := previewHTML("sepia", "24h", nil); err == nil {
		t.Error("unknown theme accepted")
	}
}
