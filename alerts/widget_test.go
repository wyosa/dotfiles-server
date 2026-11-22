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

func TestSparklineScaling(t *testing.T) {
	if got := sparkline([]float64{0, 100, math.NaN(), 50}, 0, 100); got != "▁█ ▅" {
		t.Errorf("sparkline = %q", got)
	}
	// 96 and 60 points are resampled to sparkWidth characters.
	for _, n := range []int{60, 84, 96} {
		if got := sparkline(make([]float64, n), 0, 100); len([]rune(got)) != sparkWidth {
			t.Errorf("%d points → %d chars", n, len([]rune(got)))
		}
	}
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
	// Own min..max: a 20→60% series uses the full block range.
	if got := sparkline([]float64{20, 60}, 20, 60); got != "▁█" {
		t.Errorf("scaled = %q", got)
	}
	r := resample([]float64{1, 3, math.NaN(), math.NaN(), 5, 7}, 3)
	if r[0] != 3 || !math.IsNaN(r[1]) || r[2] != 7 { // max per group keeps peaks
		t.Errorf("resample = %v", r)
	}
}

func TestStatsText(t *testing.T) {
	s := fullSeries(rangeSpecs[1])
	s.Stats.CPUNow, s.Stats.MemNow = 12, 37
	html := statsText(s, htmlFmt)
	for _, want := range []string{"∿ <b>Graphs</b>\n\n<b>CPU</b>  now 12% · avg 56% · max 100%\n<code>", "\n\n<b>RAM</b>", "peak 9.2 GB/s\n<code>", "</code>\n\n<i>last 24 h · "} {
		if !strings.Contains(html, want) {
			t.Errorf("missing %q in:\n%s", want, html)
		}
	}
	if strings.Contains(html, "<pre>") {
		t.Error("sparklines must be inline code, not <pre>")
	}
	if plain := statsText(s, plainFmt); strings.Contains(plain, "<") {
		t.Errorf("plain contains tags:\n%s", plain)
	}
	if !strings.Contains(statsText(Series{Spec: rangeSpecs[0]}, htmlFmt), "No metrics yet") {
		t.Error("empty series text")
	}
	if c := statsCaption(s); !strings.HasPrefix(c, "∿ <b>Graphs</b>\nCPU avg") || utf16Len(c) > 1024 {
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

// dequantize is what widget.html does with a quantized series.
func dequantize(s string) []float64 {
	out := make([]float64, len(s))
	for i := 0; i < len(s); i++ {
		if j := strings.IndexByte(payloadAlphabet, s[i]); j >= 0 {
			out[i] = float64(j) / 63
		} else {
			out[i] = math.NaN()
		}
	}
	return out
}
