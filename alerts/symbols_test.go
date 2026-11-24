package main

import (
	"context"
	"go/ast"
	"go/parser"
	"go/token"
	"html"
	"math"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"
)

// The bot uses monochrome symbols only. Many symbols have an emoji
// presentation (⚙ ⚠ ✔ ✅ ▶ ⬅ ↩ ▪ ◻ ⏳ ℹ ♻ …) and become color emoji on phones;
// U+FE0F forces that. Everything the bot sends may only use runes below
// U+2000 (letters, digits, ASCII), general punctuation, box drawing, block
// elements and this vocabulary:
//
//	⌂ host  ◉ status  ∿ graphs  ≡ top  ◈ services  ⊞ docker  ⊡ backup
//	↓ updates  ⊘ bans/denied  ? help  ↯ reboot  ↻ refresh  ↺ restart
//	← back  ☰ menu  ▤ logs  ▸ run  ◷ scheduled
//	✓ ok/confirm/resolved  ✗ failed  ✕ cancel/close  ▲ warning  ○ info/stopped
//	● running/online  ◌ in progress  → login  ▰▱ countdown
const allowedSymbols = "⌂◉∿≡◈⊞⊡↓⊘↯↻↺←→☰▤▸◷✓✗✕▲○●◌▰▱"

func symbolAllowed(r rune) bool {
	switch {
	case r == 0xFE0F || r == 0x00A9 || r == 0x00AE: // emoji selector, © ®
		return false
	case r < 0x2000:
		return true
	case r >= 0x2000 && r <= 0x206F: // general punctuation, minus ‼ ⁉
		return r != 0x203C && r != 0x2049
	case r >= 0x2500 && r <= 0x259F: // box drawing, block elements
		return true
	}
	return strings.ContainsRune(allowedSymbols, r)
}

func checkMonochrome(t *testing.T, name, text string) {
	t.Helper()
	text = strings.ReplaceAll(text, serverIcon, "")
	for i, r := range text {
		if !symbolAllowed(r) {
			from := i - 20
			if from < 0 {
				from = 0
			}
			t.Errorf("%s: U+%04X %q is not an allowed monochrome symbol near %q", name, r, r, text[from:i])
		}
	}
}

func checkKeyboard(t *testing.T, name string, kb *InlineKeyboard) {
	t.Helper()
	if kb == nil {
		return
	}
	for _, row := range kb.InlineKeyboard {
		for _, b := range row {
			checkMonochrome(t, name+" button", b.Text)
		}
	}
}

// seedMetrics writes a few hours of samples so charts have content.
func seedMetrics(t *testing.T, dir string) {
	t.Helper()
	now := time.Now()
	for i := 0; i < 300; i++ {
		ts := now.Add(-time.Duration(i) * time.Minute)
		v := 30 + 20*math.Sin(float64(i)/20)
		if err := appendSample(dir, Sample{T: ts.Unix(), CPU: v, Mem: 40 + v/10, Disk: 67 + float64(i%3), RX: v * 1e5, TX: v * 3e4}); err != nil {
			t.Fatal(err)
		}
	}
}

// Every kind of message the bot sends, rendered with real code.
func allMessages(t *testing.T) map[string]string {
	t.Helper()
	d, _ := newTestDaemon(t, &Config{ChatID: 42, ActionsAllowed: true})
	d.cfg.ServerName = "test-server"
	seedMetrics(t, d.cfg.MetricsDir)
	fakeBackup(t)
	ctx := context.Background()
	msgs := map[string]string{}

	paths := []string{"menu", "status", "stats", "stats:1h", "stats:7d", "top", "docker", "docker/c:0123456789ab",
		"docker/c:0123456789ab/logs", "svc", "svc/u:ssh.service", "svc/u:ssh.service/logs:5", "updates", "backup", "bans", "help"}
	for _, p := range paths {
		text, kb, ok := d.render(ctx, p, rootPath, viewer{chat: privateChat, user: 42})
		if !ok {
			t.Fatalf("render %s", p)
		}
		msgs["view "+p] = text
		checkKeyboard(t, "view "+p, kb)
	}
	for _, a := range []action{{kind: actReboot}, {kind: actRestartUnit, arg: "nginx.service"}, {kind: actRestartContainer, arg: "web"},
		{kind: actUpdates}, {kind: actBackup}, {kind: actUnban, arg: "203.0.113.7"}} {
		text, kb := d.confirmView(a, "0123456789abcdef", "")
		if a.kind == actReboot {
			text, kb = d.confirmView(a, "0123456789abcdef", "▲ A backup is running right now\n▲ Updates are being installed\n<i>rebooting now may break them</i>")
		}
		msgs["confirm "+a.kind] = text
		msgs["progress "+a.kind] = a.progress()
		checkKeyboard(t, "confirm "+a.kind, kb)
	}
	res := d.resultText(result{head: "✓ <b>nginx.service</b> restarted", detail: "now active"})
	msgs["result"] = withCountdown(res, 110*time.Second, 2*time.Minute)
	checkKeyboard(t, "result", closeKeyboard("✕ Close"))
	checkKeyboard(t, "alert", closeKeyboard("✕ Dismiss"))

	disk := diskProblem(Disk{Mount: "/data", UsedPct: 91, Avail: 2 << 30}, 1)
	inodes := inodeProblem(Disk{Mount: "/var", Files: 100, Ffree: 8}, 1)
	prev := alive{Boot: "b1", Last: 1_700_000_000}
	now := time.Unix(1_700_000_000+20*60, 0)
	for name, item := range map[string]string{
		"disk": disk.Alert, "disk resolved": disk.Resolved,
		"unit": unitProblem("nginx.service").Alert, "unit resolved": unitProblem("nginx.service").Resolved,
		"reboot": rebootProblem([]string{"linux-image-6.12"}).Alert, "reboot resolved": rebootProblem(nil).Resolved,
		"docker unhealthy": dockerProblem("web", false).Alert, "docker restarting": dockerProblem("web", true).Alert,
		"docker resolved":  dockerProblem("web", false).Resolved,
		"startup":          startupMessage(alive{}, "b1", now, time.Hour),
		"boot":             startupMessage(alive{Boot: "b1", Last: prev.Last, Stop: prev.Last + 30}, "b2", now, 15*time.Minute),
		"crash":            startupMessage(prev, "b2", now, 8*time.Minute),
		"disk nearly full": diskProblem(Disk{Mount: "/data", UsedPct: 96, Avail: 1 << 30}, 2).Alert,
		"disk full":        diskProblem(Disk{Mount: "/data", UsedPct: 99, Avail: 200 << 20}, 3).Alert,
		"inodes":           inodes.Alert, "inodes resolved": inodes.Resolved,
		"inodes nearly": inodeProblem(Disk{Mount: "/var", Files: 100, Ffree: 4}, 2).Alert,
		"inodes out":    inodeProblem(Disk{Mount: "/var", Files: 100, Ffree: 0}, 3).Alert,
		"oom one":       oomText([]oomKill{{Name: "nginx", PID: "1234", RSS: 1288 << 20}}),
		"oom many":      oomText([]oomKill{{Name: "nginx", PID: "1"}, {Name: "php-fpm", PID: "2"}, {Name: "a", PID: "3"}, {Name: "b", PID: "4"}, {Name: "c", PID: "5"}, {Name: "d", PID: "6"}, {Name: "e", PID: "7"}}),
		"disk gone":     alert("○", "Disk no longer mounted", "/mnt/backup"),
		"ssh login":     sshLogin{Method: "publickey", User: "deploy", IP: "203.0.113.7", Port: "51234"}.message(),
	} {
		msgs["alert "+name] = alertText(item)
	}
	msgs["alert batch"] = alertText(disk.Alert, unitProblem("nginx.service").Resolved)
	for name, run := range map[string]upgradeRun{
		"ok":         {Packages: []string{"curl", "libcurl4t64"}, Success: true},
		"errors":     {Packages: []string{"openssl"}, Errors: []string{"Installing the upgrades failed!"}},
		"unfinished": {Packages: []string{"openssl"}},
		"failed":     {Errors: []string{"Lock could not be acquired"}},
	} {
		body, ok := run.message()
		if !ok {
			t.Fatalf("upgrades %s: nothing to send", name)
		}
		msgs["upgrades "+name] = alertText(body)
	}
	spec, _ := findRange("24h")
	s := loadSeries(d.cfg.MetricsDir, spec, time.Now())
	msgs["stats plain"] = statsText(s, plainFmt)
	msgs["status plain"] = renderStatus(collectStatus(ctx), plainFmt, 90)
	msgs["status ssh"] = renderStatus(statusInfo{CPUs: 4, Load: [3]string{"0.4", "0.3", "0.2"}, SSH: "passwords allowed ▲"}, htmlFmt, 90)
	for _, c := range botCommands {
		msgs["command "+c.Command] = c.Description
	}
	for name, args := range map[string][]string{
		"ban":           {"ban", "ip=203.0.113.50", "jail=sshd", "failures=3"},
		"backup failed": {"backup-failed", "detail=exit status 1"},
	} {
		text, err := eventText(args)
		if err != nil {
			t.Fatal(err)
		}
		msgs["event "+name] = text
	}
	msgs["event usage"] = eventUsage
	return msgs
}

func TestMonochromeOutput(t *testing.T) {
	msgs := allMessages(t)
	if len(msgs) < 50 {
		t.Fatalf("only %d messages rendered", len(msgs))
	}
	for name, text := range msgs {
		checkMonochrome(t, name, text)
	}
}

// Toasts and rare paths are string literals: check them all at the source.
func TestSourceLiteralsMonochrome(t *testing.T) {
	files, _ := filepath.Glob("*.go")
	fset := token.NewFileSet()
	for _, f := range files {
		if strings.HasSuffix(f, "_test.go") {
			continue
		}
		file, err := parser.ParseFile(fset, f, nil, 0)
		if err != nil {
			t.Fatal(err)
		}
		ast.Inspect(file, func(n ast.Node) bool {
			if lit, ok := n.(*ast.BasicLit); ok && lit.Kind == token.STRING {
				if s, err := strconv.Unquote(lit.Value); err == nil {
					checkMonochrome(t, fset.Position(lit.Pos()).String(), s)
				}
			}
			return true
		})
	}
}

var (
	preRe     = regexp.MustCompile(`(?s)<pre>(.*?)</pre>`)
	codeRe    = regexp.MustCompile(`(?s)<code>([^<]*\n[^<]*)</code>`) // a table: multi-line code
	tagRe2    = regexp.MustCompile(`<[^>]+>`)
	chartRe   = regexp.MustCompile(`(?m)^<code>[^<]*</code>$`)
	hhmmRe    = regexp.MustCompile(`\b\d{2}:\d{2}\b`)
	zoneRe    = regexp.MustCompile(`^ ([A-Z]{2,5}|[+-]\d{2,4})\b`)
	countRe   = regexp.MustCompile(`closes in \d+:\d{2}`)
	toolErrRe = regexp.MustCompile(`(?m)^▲ .*$`)
	desktopW  = 50 // monospace characters in a Telegram Desktop message (msgMaxWidth 430 px)
)

// Lines must fit a phone: ~40 proportional characters, 34 in tables.
// Charts are the exception: they take the width of a desktop message.
func TestLinesFitAPhone(t *testing.T) {
	msgs := allMessages(t)
	if chartLineMax > desktopW {
		t.Errorf("chart lines are %d characters, a desktop message fits %d", chartLineMax, desktopW)
	}
	for _, name := range []string{"view stats", "view stats:1h", "view stats:7d"} {
		lines := chartRe.FindAllString(msgs[name], -1)
		if len(lines) != 5 { // CPU, RAM, Disk, Net and the time axis
			t.Errorf("%s: %d chart lines", name, len(lines))
		}
		for _, l := range lines {
			if n := len([]rune(html.UnescapeString(tagRe2.ReplaceAllString(l, "")))); n > chartLineMax {
				t.Errorf("%s: chart line has %d chars: %q", name, n, l)
			}
		}
	}
	// The menu title "🖥️ name (cpu / cores / RAM / disk)" may wrap like prose.
	for _, name := range []string{"view status", "view stats", "view top", "view svc", "view help",
		"confirm reboot", "confirm restart-unit", "result", "alert disk", "alert disk resolved", "alert ssh login", "alert startup",
		"alert boot", "alert crash", "alert unit", "alert reboot", "alert docker unhealthy", "upgrades ok", "upgrades errors", "event ban", "event backup failed",
		"alert disk nearly full", "alert disk full", "alert inodes", "alert inodes resolved", "alert inodes nearly", "alert inodes out", "alert oom one", "alert oom many", "status ssh"} {
		text := msgs[name]
		for _, m := range append(preRe.FindAllStringSubmatch(text, -1), codeRe.FindAllStringSubmatch(text, -1)...) {
			for _, l := range strings.Split(html.UnescapeString(m[1]), "\n") {
				if n := len([]rune(l)); n > 34 {
					t.Errorf("%s: table line has %d chars: %q", name, n, l)
				}
			}
		}
		plain := codeRe.ReplaceAllString(preRe.ReplaceAllString(text, ""), "")
		if strings.HasPrefix(name, "view stats") {
			plain = chartRe.ReplaceAllString(plain, "")
		}
		limit := 40
		if strings.HasPrefix(name, "view stats") { // desktop-wide anyway, for its charts
			limit = desktopW
		}
		for _, l := range strings.Split(html.UnescapeString(tagRe2.ReplaceAllString(plain, "")), "\n") {
			if strings.HasPrefix(l, "▲ ") { // environment errors in the test container
				continue
			}
			if n := len([]rune(l)); n > limit {
				t.Errorf("%s: line has %d chars: %q", name, n, l)
			}
		}
	}
}

// Times of day carry the server's zone ("20:32 UTC"): the reader may live
// in another one. Logs (<pre>) and tool errors ("▲ …") keep theirs.
func TestTimesShowTheirZone(t *testing.T) {
	times := 0
	for name, text := range allMessages(t) {
		text = countRe.ReplaceAllString(preRe.ReplaceAllString(text, ""), "")
		text = toolErrRe.ReplaceAllString(text, "")
		for _, m := range hhmmRe.FindAllStringIndex(text, -1) {
			rest := text[m[1]:]
			times++
			if !zoneRe.MatchString(rest) {
				t.Errorf("%s: %q has no zone:\n%s", name, text[m[0]:m[1]], text)
			}
		}
	}
	if times < 2 { // the backup snapshots
		t.Errorf("only %d times rendered", times)
	}
}
