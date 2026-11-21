package main

import (
	"path/filepath"
	"strings"
	"testing"
)

const oldRun = `2026-11-19 06:10:01,100 INFO Starting unattended upgrades script
2026-11-19 06:10:01,200 INFO Allowed origins are: origin=Debian,codename=trixie,label=Debian-Security
2026-11-19 06:10:05,300 INFO Packages that will be upgraded: curl libcurl4t64
2026-11-19 06:10:30,400 INFO All upgrades installed
`

func TestParseUpgradeRunSuccess(t *testing.T) {
	run, ok := parseUpgradeRun(oldRun)
	if !ok || !run.Success || strings.Join(run.Packages, " ") != "curl libcurl4t64" || len(run.Errors) != 0 {
		t.Fatalf("run = %+v", run)
	}
	msg, send := run.message(true)
	want := "📦 Unattended upgrades: 2 packages\n<code>curl libcurl4t64</code>\n✅ All upgrades installed\n🔄 Reboot required"
	if !send || msg != want {
		t.Errorf("msg = %q", msg)
	}
}

func TestParseUpgradeRunUsesLastRun(t *testing.T) {
	log := oldRun + `2026-11-20 06:10:01,100 INFO Starting unattended upgrades script
2026-11-20 06:10:01,200 INFO Allowed origins are: origin=Debian
2026-11-20 06:10:03,000 INFO No packages found that can be upgraded unattended and no pending auto-removals
`
	run, ok := parseUpgradeRun(log)
	if !ok || !strings.HasPrefix(run.Start, "2026-11-20") || len(run.Packages) != 0 {
		t.Fatalf("run = %+v", run)
	}
	if _, send := run.message(false); send {
		t.Error("nothing upgraded: must not send")
	}
}

func TestParseUpgradeRunErrors(t *testing.T) {
	log := `2026-11-20 06:10:01,100 INFO Starting unattended upgrades script
2026-11-20 06:10:05,300 INFO Packages that will be upgraded: openssl
2026-11-20 06:10:09,000 ERROR Installing the upgrades failed!
2026-11-20 06:10:09,001 ERROR error message: 'E:Sub-process /usr/bin/dpkg returned an error code (1)'
`
	run, _ := parseUpgradeRun(log)
	msg, send := run.message(false)
	if !send || !strings.Contains(msg, "1 package\n") || !strings.Contains(msg, "⚠️ Errors:\n<pre>Installing the upgrades failed!\nerror message: &#39;E:Sub-process") {
		t.Errorf("msg = %q", msg)
	}

	onlyErr, _ := parseUpgradeRun("x INFO Starting unattended upgrades script\nx ERROR Lock could not be acquired\n")
	msg, send = onlyErr.message(false)
	if !send || !strings.HasPrefix(msg, "⚠️ Unattended upgrades failed:") {
		t.Errorf("msg = %q", msg)
	}
}

func TestParseUpgradeRunDryRunAndEmpty(t *testing.T) {
	log := `x INFO Starting unattended upgrades script
x INFO Option --dry-run given, *not* performing real actions
x INFO Packages that will be upgraded: curl
x INFO All upgrades installed
`
	run, _ := parseUpgradeRun(log)
	if _, send := run.message(false); send {
		t.Error("dry run must not be reported")
	}
	if _, ok := parseUpgradeRun("nothing here\n"); ok {
		t.Error("log without a run")
	}
}

func TestReportedRunState(t *testing.T) {
	path := filepath.Join(t.TempDir(), "sub", "last-run")
	if readReportedRun(path) != "" {
		t.Error("missing state should be empty")
	}
	if err := writeReportedRun(path, "2026-11-20 start"); err != nil {
		t.Fatal(err)
	}
	if readReportedRun(path) != "2026-11-20 start" {
		t.Error("state not saved")
	}
}
