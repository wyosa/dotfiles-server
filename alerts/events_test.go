package main

import (
	"strings"
	"testing"
)

func TestEventText(t *testing.T) {
	cases := map[string]string{
		"ban ip=203.0.113.50 jail=sshd failures=3": "⊘ <b>IP blocked after failed logins</b>\n<code>203.0.113.50 · sshd · 3 attempts</code>",
		"ban ip=2001:db8::1 jail=sshd failures=0":  "⊘ <b>IP blocked after failed logins</b>\n<code>2001:db8::1 · sshd</code>",
		"ban ip=203.0.113.50 failures=1":           "⊘ <b>IP blocked after failed logins</b>\n<code>203.0.113.50 · 1 attempt</code>",
		"ban ip=203.0.113.50 jail= failures=":      "⊘ <b>IP blocked after failed logins</b>\n<code>203.0.113.50</code>",
		"backup-failed":                            "✗ <b>Backup failed</b>\n<code>journalctl -u server-backup</code>",
		"backup-failed detail=restic:_exit_<1>":    "✗ <b>Backup failed</b>\n<code>journalctl -u server-backup</code>\n<code>restic:_exit_&lt;1&gt;</code>",
		"auto-reboot":                              "↯ <b>Rebooting to finish updates</b>\n<code>back in a few minutes</code>",
		"auto-reboot pkgs=linux-image-6.8":         "↯ <b>Rebooting to finish updates</b>\n<code>back in a few minutes</code>\n<code>linux-image-6.8</code>",
	}
	for in, want := range cases {
		got, err := eventText(strings.Fields(in))
		if err != nil || got != want {
			t.Errorf("%s:\n got %q (%v)\nwant %q", in, got, err, want)
		}
	}
	for _, bad := range []string{"", "reboot", "ban", "ban ip=nope", "ban ip=1.2.3.4 port=22", "ban ip=1.2.3.4 failures=x",
		"ban ip=1.2.3.4 jail=a;b", "backup-failed oops", "backup-failed ip=1.2.3.4", "auto-reboot detail=x"} {
		if _, err := eventText(strings.Fields(bad)); err == nil {
			t.Errorf("%q accepted", bad)
		}
	}
}

func TestCmdEventUsageErrors(t *testing.T) {
	for _, args := range [][]string{{}, {"nope"}, {"ban", "ip=1.2.3.4", "bad"}} {
		if code := cmdEvent(args); code != 2 {
			t.Errorf("%v: exit %d, want 2", args, code)
		}
	}
	if code := cmdEvent([]string{"-h"}); code != 0 {
		t.Errorf("-h: exit %d", code)
	}
}

func TestFitList(t *testing.T) {
	pkgs := []string{"linux-image-6.12.0-1-amd64", "libc6", "openssl", "libssl3t64", "systemd"}
	got := fitList(pkgs, ", ", 32)
	if got != "linux-image-6.12.0-1-amd64 +4 more" && len([]rune(got)) > 34 {
		t.Errorf("fitList = %q", got)
	}
	if fitList([]string{"curl", "libcurl4t64"}, " ", 32) != "curl libcurl4t64" {
		t.Error("short list must be kept")
	}
	if got := fitList([]string{"a", "b", "c", "d"}, ", ", 9); got != "a, b +2 more" && len([]rune(got)) > 12 {
		t.Errorf("fitList small = %q", got)
	}
}

// The resolved disk alert shows the usage at resolution time.
func TestDiskResolvedUsesCurrentUsage(t *testing.T) {
	full := Disk{Mount: "/data", UsedPct: 91, Avail: 2 << 30}
	st := newAlertState()
	_, _, st = diffState(st, []checkResult{{prefix: "disk:", problems: []Problem{diskProblem(full, 1)}}})
	now := Disk{Mount: "/data", UsedPct: 80, Avail: 5 << 30}
	_, resolved, _ := diffState(st, []checkResult{{prefix: "disk:", resolved: map[string]string{"disk:/data": diskProblem(now, 0).Resolved}}})
	if len(resolved) != 1 || resolved[0].Resolved != "✓ <b>Disk space is OK again</b>\n<code>/data · 80% used</code>" {
		t.Errorf("resolved = %+v", resolved)
	}
}
