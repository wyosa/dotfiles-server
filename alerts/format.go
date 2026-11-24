package main

import (
	"fmt"
	"html"
	"math"
	"regexp"
	"strings"
	"time"
)

const telegramMaxLen = 4096

// serverIcon is the only colour emoji the bot uses: it marks the host in the
// panel title. U+FE0F makes every client draw it as an emoji. Everything else
// stays monochrome (see symbols_test.go).
const serverIcon = "\U0001F5A5\uFE0F"

func esc(s string) string { return html.EscapeString(s) }

// alertText joins alert items with blank lines. One bot serves one server,
// so alerts don't repeat the host name.
func alertText(items ...string) string {
	return strings.Join(items, "\n\n")
}

// alert formats one alert: a plain-language headline for people, then
// technical details, each in <code> (escaped here).
func alert(symbol, headline string, details ...string) string {
	text := symbol + " <b>" + esc(headline) + "</b>"
	for _, d := range details {
		if d != "" {
			text += "\n<code>" + esc(d) + "</code>"
		}
	}
	return text
}

// fitList joins as many items as fit in max runes and adds "+N more" for
// the rest; a first item that is too long on its own is clipped.
func fitList(items []string, sep string, max int) string {
	if len(items) == 0 {
		return ""
	}
	more := func(n int) string {
		if n == 0 {
			return ""
		}
		return fmt.Sprintf(" +%d more", n)
	}
	for n := len(items); n >= 1; n-- {
		s := strings.Join(items[:n], sep) + more(len(items)-n)
		if len([]rune(s)) <= max {
			return s
		}
	}
	suffix := more(len(items) - 1)
	room := max - len([]rune(suffix))
	if room < 2 {
		room = 2
	}
	return clip(items[0], room) + suffix
}

// title is the first line of every view: "◉ <b>Status</b>".
func title(symbol, name string) string {
	return symbol + " <b>" + esc(name) + "</b>"
}

// bar draws a percentage as cells, e.g. the countdown ▰▰▰▱.
func bar(pct float64, cells int, full, empty string) string {
	n := int(math.Round(pct / 100 * float64(cells)))
	if n < 0 {
		n = 0
	} else if n > cells {
		n = cells
	}
	return strings.Repeat(full, n) + strings.Repeat(empty, cells-n)
}

// table renders aligned rows as one inline <code> span: monospace without
// the frame and "copy" bar clients draw around <pre> (kept for logs).
func table(lines []string) string {
	return "<code>" + esc(strings.Join(lines, "\n")) + "</code>"
}

// columns lays items out in two columns, row by row, when two fit in width;
// otherwise one per line.
func columns(items []string, width int) []string {
	w := 0
	for _, it := range items {
		if n := len([]rune(it)); n > w {
			w = n
		}
	}
	if 2*w+2 > width {
		return items
	}
	var rows []string
	for i := 0; i < len(items); i += 2 {
		if i+1 < len(items) {
			rows = append(rows, fmt.Sprintf("%-*s  %s", w, items[i], items[i+1]))
		} else {
			rows = append(rows, items[i])
		}
	}
	return rows
}

// clip shortens s to n runes with an ellipsis.
func clip(s string, n int) string {
	if r := []rune(s); len(r) > n {
		return string(r[:n-1]) + "…"
	}
	return s
}

// textFmt renders the same text as Telegram HTML or as plain text.
type textFmt struct{ html bool }

var (
	htmlFmt  = textFmt{html: true}
	plainFmt = textFmt{html: false}
)

func (f textFmt) esc(s string) string {
	if f.html {
		return esc(s)
	}
	return s
}

func (f textFmt) code(s string) string {
	if f.html {
		return "<code>" + esc(s) + "</code>"
	}
	return s
}

// clockDate is a date and time with the server's zone, "Nov 24 20:32 UTC":
// the reader may live in another one. (Telegram's <tg-time> shows each
// reader's own time, but clients draw it as a link, in another colour and
// style than its line: readerDate is for where that was asked for.)
func clockDate(t time.Time) string { return t.Local().Format("Jan 02 15:04 MST") }

// readerDate shows t as the reader's Telegram does, in their time zone and
// language: "November 25, 2026 at 03:42" (Bot API 9.5 <tg-time>; there is
// no short month). Clients draw it like a link, so it doesn't go inside
// <i>. Older clients show the server time with its zone.
func readerDate(t time.Time) string {
	return fmt.Sprintf(`<tg-time unix="%d" format="Dt">%s</tg-time>`, t.Unix(), esc(t.Local().Format("Jan 02, 2006 at 15:04 MST")))
}

var (
	tagRe    = regexp.MustCompile(`<(/?)([a-zA-Z0-9-]+)[^>]*>`)
	anyTagRe = regexp.MustCompile(`<[^>]*>`)
)

const (
	ellipsis    = "…"
	closeBudget = 100 // room for "…" and closing tags
)

func utf16Len(s string) int {
	n := 0
	for _, r := range s {
		if r >= 0x10000 {
			n += 2
		} else {
			n++
		}
	}
	return n
}

// truncateMessage keeps an HTML message within Telegram's limit (counted in
// UTF-16 units) without cutting a tag or entity and closes open tags.
func truncateMessage(s string, limit int) string {
	if utf16Len(s) <= limit {
		return s
	}
	budget := limit - closeBudget
	n, cut := 0, len(s)
	for i, r := range s {
		w := 1
		if r >= 0x10000 {
			w = 2
		}
		if n+w > budget {
			cut = i
			break
		}
		n += w
	}
	t := s[:cut]
	if i := strings.LastIndex(t, "<"); i > strings.LastIndex(t, ">") {
		t = t[:i]
	}
	if i := strings.LastIndex(t, "&"); i > strings.LastIndex(t, ";") {
		t = t[:i]
	}
	var open []string
	for _, m := range tagRe.FindAllStringSubmatch(t, -1) {
		if m[1] == "" {
			open = append(open, m[2])
		} else if len(open) > 0 && open[len(open)-1] == m[2] {
			open = open[:len(open)-1]
		}
	}
	t += ellipsis
	for i := len(open) - 1; i >= 0; i-- {
		t += "</" + open[i] + ">"
	}
	return t
}

// htmlToPlain strips tags and entities (fallback when Telegram rejects HTML).
func htmlToPlain(s string) string {
	return html.UnescapeString(anyTagRe.ReplaceAllString(s, ""))
}

func formatDuration(d time.Duration) string {
	if d < time.Minute {
		return fmt.Sprintf("%ds", int(d.Seconds()))
	}
	days := int(d.Hours()) / 24
	hours := int(d.Hours()) % 24
	mins := int(d.Minutes()) % 60
	switch {
	case days > 0:
		return fmt.Sprintf("%dd %dh", days, hours)
	case hours > 0:
		return fmt.Sprintf("%dh %dm", hours, mins)
	default:
		return fmt.Sprintf("%dm", mins)
	}
}

func plural(n int, word string) string {
	if n == 1 {
		return fmt.Sprintf("1 %s", word)
	}
	return fmt.Sprintf("%d %ss", n, word)
}

// tailToFit keeps the last lines of text whose HTML-escaped size fits in
// limit UTF-16 units; very long lines are shortened.
func tailToFit(text string, limit int) string {
	lines := strings.Split(strings.TrimRight(text, "\n"), "\n")
	var kept []string
	size := 0
	for i := len(lines) - 1; i >= 0; i-- {
		l := lines[i]
		if r := []rune(l); len(r) > 300 {
			l = string(r[:300]) + "…"
		}
		n := utf16Len(esc(l)) + 1
		if size+n > limit {
			break
		}
		size += n
		kept = append(kept, l)
	}
	for i, j := 0, len(kept)-1; i < j; i, j = i+1, j-1 {
		kept[i], kept[j] = kept[j], kept[i]
	}
	return strings.Join(kept, "\n")
}
