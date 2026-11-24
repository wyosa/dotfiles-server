package main

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"testing"
	"time"
)

// The menu is the server: its address and what it is.
func TestMenuText(t *testing.T) {
	d, _ := newTestDaemon(t, &Config{ChatID: 42})
	text, _, _ := d.render(context.Background(), "menu", rootPath, viewer{chat: privateChat, user: 42})
	id := serverIP()
	if id == "" {
		id = "srv"
	}
	want := serverIcon + " <b>" + id + "</b> / " + cpuModel() + " / " + plural(runtime.NumCPU(), "core")
	if !strings.HasPrefix(text, want) || strings.Contains(text, "\n") || strings.Contains(text, "(") {
		t.Errorf("menu = %q, want %q…", text, want)
	}
}

// fakeBackup installs a server-backup that lists two snapshots.
func fakeBackup(t *testing.T) {
	t.Helper()
	script := filepath.Join(t.TempDir(), "server-backup")
	json := `[{"time":"2026-11-23T03:00:00Z","short_id":"aaaa1111"},{"time":"2026-11-24T03:00:00Z","short_id":"bbbb2222"}]`
	if err := os.WriteFile(script, []byte("#!/bin/sh\necho '"+json+"'\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	old := backupBin
	backupBin = script
	t.Cleanup(func() { backupBin = old })
}

// Snapshot times carry the zone and fit the table.
func TestBackupSnapshotClocks(t *testing.T) {
	fakeBackup(t)
	d, _ := newTestDaemon(t, &Config{ChatID: 42})
	text, _, _ := d.render(context.Background(), "backup", rootPath, viewer{chat: privateChat, user: 42})
	want := "<b>Backup</b>\n\n<code>latest snapshots\n" + clockDate(time.Date(2026, 11, 24, 3, 0, 0, 0, time.UTC)) + "  bbbb2222\n" +
		clockDate(time.Date(2026, 11, 23, 3, 0, 0, 0, time.UTC)) + "  aaaa1111</code>"
	if !strings.Contains(text, want) {
		t.Errorf("backup view:\n%s", text)
	}
}

// Updates: names and new versions in a table as wide as Top's; security
// first, with headings only when there are both kinds.
func TestUpdateGroups(t *testing.T) {
	ups := parseAptUpgradable("Listing...\nkrb5-locales/stable-security 1.21.3-5+deb13u2 all [upgradable from: 1.21.3-5+deb13u1]\nlibgssapi-krb5-2/stable-security 1.21.3-5+deb13u2 arm64 [upgradable from: 1.21.3-5+deb13u1]\nlinux-libc-dev/stable-security 6.12.118-1 all [upgradable from: 6.12.117-1]\n")
	got := strings.Join(updateGroups(ups), "\n")
	want := "\n<code>krb5-locales     1.21.3-5+deb13u2\nlibgssapi-krb5-2 1.21.3-5+deb13u2\nlinux-libc-dev   6.12.118-1</code>"
	if got != want {
		t.Errorf("security only:\n%q\nwant\n%q", got, want)
	}
	ups = append(ups, aptUpgrade{Name: "a-very-long-package-name-indeed", Version: "1:2.3.4-0ubuntu0.24.04.1"})
	got = strings.Join(updateGroups(ups), "\n")
	if !strings.Contains(got, "\n<b>security</b>\n<code>krb5-locales") || !strings.Contains(got, "\n\n<b>other</b>\n<code>a-very-long-package… 1:2.3.4-0ubu…</code>") {
		t.Errorf("both kinds:\n%s", got)
	}
	for _, l := range updateRows(ups) {
		if n := len([]rune(l)); n > tableWidth {
			t.Errorf("row has %d chars: %q", n, l)
		}
	}
	many := make([]aptUpgrade, maxUpdatesShown+5)
	for i := range many {
		many[i] = aptUpgrade{Name: fmt.Sprintf("pkg%d", i), Version: "1.0"}
	}
	if got := updateGroups(many); got[len(got)-1] != "<i>… 5 more</i>" || strings.Count(got[1], "\n") != maxUpdatesShown-1 {
		t.Errorf("capped: %q", got[len(got)-1])
	}
}

// fakeFail2ban installs a fail2ban-client whose sshd jail bans ips; unbanip
// calls are recorded in the returned file.
func fakeFail2ban(t *testing.T, ips ...string) string {
	t.Helper()
	dir := t.TempDir()
	calls := filepath.Join(dir, "calls")
	script := "#!/bin/sh\necho \"$@\" >> " + calls + "\n" +
		"if [ \"$1\" = status ]; then printf 'Status for the jail: sshd\\n|- Filter\\n`- Actions\\n   |- Currently banned:\\t" +
		strconv.Itoa(len(ips)) + "\\n   |- Total banned:\\t" + strconv.Itoa(len(ips)+3) + "\\n   `- Banned IP list:\\t" + strings.Join(ips, " ") + "\\n'; else echo 1; fi\n"
	if err := os.WriteFile(filepath.Join(dir, "fail2ban-client"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	return calls
}

// Bans: newest first in two columns, blank lines around the list.
func TestBansView(t *testing.T) {
	fakeFail2ban(t, "203.0.113.17", "192.0.2.10", "198.51.100.199")
	d, _ := newTestDaemon(t, &Config{ChatID: 42, ActionsAllowed: true})
	text, kb, _ := d.render(context.Background(), "bans", rootPath, viewer{chat: privateChat, user: 42})
	want := "sshd jail · <b>3</b> banned / 6 total\n\n<code>198.51.100.199  192.0.2.10\n203.0.113.17</code>\n\n<i>send an address here to unban it</i>"
	if !strings.HasSuffix(text, want) {
		t.Errorf("bans:\n%s", text)
	}
	if got := keyboardData(t, map[string]interface{}{"reply_markup": kb}); len(got) != 2 {
		t.Errorf("only Menu and Refresh, got %v", got)
	}

	many := make([]string, 100)
	for i := range many {
		many[i] = fmt.Sprintf("10.0.%d.%d", i/250, i%250)
	}
	fakeFail2ban(t, many...)
	text, _, _ = d.render(context.Background(), "bans", rootPath, viewer{chat: privateChat, user: 42})
	if !strings.Contains(text, "<code>10.0.0.99  10.0.0.98\n") || strings.Count(text, "\n") > 25 || !strings.Contains(text, "<i>… 70 more</i>") {
		t.Errorf("many bans:\n%s", text)
	}
	if got := columns([]string{"2001:db8::1:2:3:4", "2001:db8::5"}, tableWidth); len(got) != 2 {
		t.Errorf("long addresses get one column: %q", got)
	}
}
