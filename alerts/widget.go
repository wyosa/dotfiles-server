package main

import (
	"bytes"
	"context"
	_ "embed"
	"encoding/json"
	"fmt"
	"log"
	"math"
	"strings"
	"time"
)

// widgetHTML is the chart shown with sendWidget (Bot API 10.4). It reads its
// data from chat_data and switches ranges with TelegramWidget.request("r:7d").
//
//go:embed widget.html
var widgetHTML string

const (
	widgetWidth   = 420
	widgetHeight  = 300
	widgetDataMax = 1024 // chat_data and answerWidgetQuery data limit, bytes
	// 64 quantization levels, one URL-safe character per point; '.' is a gap.
	payloadAlphabet = "ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789-_"
	payloadGap      = '.'
	maxPayloadHost  = 40
)

// widgetPayload is the compact JSON the widget decodes (keep in sync with widget.html).
type widgetPayload struct {
	V     int       `json:"v"`
	Host  string    `json:"h"`
	Range string    `json:"r"`
	End   int64     `json:"e"` // unix time, end of the last bucket
	Step  int64     `json:"s"` // bucket size, seconds
	CPU   string    `json:"c"` // percent, quantized
	Mem   string    `json:"m"`
	Net   string    `json:"n"` // relative to NetScale
	Scale float64   `json:"q"` // bytes/s at the top of the net series
	Stats []float64 `json:"a"` // cpu avg/max, mem avg/max, net avg/peak; -1 = no data
}

func quantize(vals []float64, scale float64) string {
	b := make([]byte, len(vals))
	for i, v := range vals {
		if math.IsNaN(v) {
			b[i] = payloadGap
			continue
		}
		q := 0
		if scale > 0 {
			q = int(math.Round(v / scale * 63))
		}
		if q < 0 {
			q = 0
		} else if q > 63 {
			q = 63
		}
		b[i] = payloadAlphabet[q]
	}
	return string(b)
}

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

func round1(v float64) float64 { return math.Round(v*10) / 10 }

func encodePayload(host string, s Series) string {
	if r := []rune(host); len(r) > maxPayloadHost {
		host = string(r[:maxPayloadHost-1]) + "…"
	}
	scale := seriesMax(s.Net)
	st := s.Stats
	stats := []float64{-1, -1, -1, -1, -1, -1}
	if st.Samples > 0 {
		stats = []float64{round1(st.CPUAvg), round1(st.CPUMax), round1(st.MemAvg), round1(st.MemMax), math.Round(st.NetAvg), math.Round(st.NetMax)}
	}
	p := widgetPayload{
		V: 1, Host: host, Range: s.Spec.Name, End: s.End.Unix(), Step: int64(s.Spec.Step / time.Second),
		CPU: quantize(s.CPU, 100), Mem: quantize(s.Mem, 100), Net: quantize(s.Net, scale),
		Scale: math.Round(scale), Stats: stats,
	}
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	_ = enc.Encode(p) // cannot fail for this struct
	return strings.TrimSpace(buf.String())
}

func (d *daemon) loadRangePayload(name string) (string, bool) {
	spec, ok := findRange(name)
	if !ok {
		return "", false
	}
	return encodePayload(d.cfg.ServerName, loadSeries(d.cfg.MetricsDir, spec, time.Now())), true
}

// sendStats sends the chart widget in a private chat; in groups (widgets are
// private-only) or when sendWidget fails it sends sparklines instead.
func (d *daemon) sendStats(ctx context.Context, chat Chat, rng string) {
	spec, _ := findRange(rng)
	s := loadSeries(d.cfg.MetricsDir, spec, time.Now())
	if chat.Type == "private" {
		_, err := d.tg.SendWidget(ctx, map[string]interface{}{
			"chat_id":       chat.ID,
			"html":          widgetHTML,
			"width":         widgetWidth,
			"height":        widgetHeight,
			"chat_data":     encodePayload(d.cfg.ServerName, s),
			"caption":       statsCaption(d.cfg.ServerName, s),
			"parse_mode":    "HTML",
			"allow_queries": true,
		})
		if err == nil {
			return
		}
		log.Printf("sendWidget: %v (sending text instead)", err)
	}
	d.reply(ctx, statsText(s, htmlFmt), rangeKeyboard(spec.Name))
}

// handleWidgetQuery answers range requests from the chart. Every query is
// answered; an empty answer makes the widget show an error.
func (d *daemon) handleWidgetQuery(ctx context.Context, q *WidgetQuery) {
	data := ""
	switch {
	case !d.cfg.canQuery(q.From.ID):
		log.Printf("widget query from user %d ignored (not the owner or an admin)", q.From.ID)
	case strings.HasPrefix(q.Data, "r:"):
		if p, ok := d.loadRangePayload(q.Data[2:]); ok && len(p) <= widgetDataMax {
			data = p
		}
	default:
		log.Printf("unknown widget query %q", q.Data)
	}
	if err := d.tg.AnswerWidgetQuery(ctx, q.ID, data); err != nil {
		log.Printf("answerWidgetQuery: %v", err)
	}
}

func rangeKeyboard(current string) *InlineKeyboard {
	var row []InlineButton
	for _, r := range rangeSpecs {
		label := r.Name
		if r.Name == current {
			label = "• " + label + " •"
		}
		row = append(row, button(label, "m:stats:"+r.Name))
	}
	return keyboard(row)
}

// ── Desktop preview ────────────────────────────────────────

var previewThemes = map[string]map[string]string{
	"light": {
		"bg_color": "#ffffff", "text_color": "#000000", "hint_color": "#999999", "link_color": "#2481cc",
		"button_color": "#2481cc", "button_text_color": "#ffffff", "secondary_bg_color": "#efeff3",
		"accent_text_color": "#2481cc", "destructive_text_color": "#e53935", "section_separator_color": "#e7e7e7",
	},
	"dark": {
		"bg_color": "#17212b", "text_color": "#f5f5f5", "hint_color": "#708499", "link_color": "#6ab3f3",
		"button_color": "#5288c1", "button_text_color": "#ffffff", "secondary_bg_color": "#232e3c",
		"accent_text_color": "#6ab2f2", "destructive_text_color": "#ec3942", "section_separator_color": "#111921",
	},
}

// previewHTML returns the widget with a stub window.TelegramWidget that
// behaves like the client: theme variables, chatData and request(). The page
// is sized like the widget frame (sendWidget width × height).
func previewHTML(theme, initial string, data map[string]string) (string, error) {
	params, ok := previewThemes[theme]
	if !ok {
		return "", fmt.Errorf("unknown theme %q (light or dark)", theme)
	}
	dataJSON, _ := json.Marshal(data)
	paramsJSON, _ := json.Marshal(params)
	stub := fmt.Sprintf(`<style>html{width:%dpx;height:%dpx}</style>
<script>
(function(){
var D=%s,P=%s,root=document.documentElement;
for(var k in P)root.style.setProperty('--tg-theme-'+k.replace(/_/g,'-'),P[k]);
window.TelegramWidget={colorScheme:%q,themeParams:P,chatData:D[%q]||null,publicData:null,
onEvent:function(){},ready:function(){},
request:function(q){return new Promise(function(ok,no){setTimeout(function(){
var r=D[String(q).slice(2)];if(r)ok({result:r});else{var e=new Error('no data');e.name='WidgetRequestError';e.code='FAILED';no(e)}},300)})}};
})();
</script>`, widgetWidth, widgetHeight, dataJSON, paramsJSON, theme, initial)
	return strings.Replace(widgetHTML, "<head>", "<head>\n"+stub, 1), nil
}
