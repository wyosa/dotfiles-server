package main

import (
	"errors"
	"strings"
	"testing"
)

func keys(ps []Problem) string {
	var ks []string
	for _, p := range ps {
		ks = append(ks, p.Key)
	}
	return strings.Join(ks, ",")
}

func TestDiffState(t *testing.T) {
	st := newAlertState()
	a, r, st := diffState(st, []checkResult{
		{prefix: "unit:", problems: []Problem{{Key: "unit:a"}, {Key: "unit:b"}}},
		{prefix: "reboot", problems: []Problem{{Key: "reboot"}}},
	})
	if keys(a) != "unit:a,unit:b,reboot" || len(r) != 0 {
		t.Fatalf("first: alerts=%s resolved=%s", keys(a), keys(r))
	}

	// Same problems: nothing new. unit:a clears; the reboot check fails (state kept).
	a, r, st = diffState(st, []checkResult{
		{prefix: "unit:", problems: []Problem{{Key: "unit:b"}}},
		{prefix: "reboot", err: errors.New("boom")},
	})
	if len(a) != 0 || keys(r) != "unit:a" {
		t.Fatalf("second: alerts=%s resolved=%s", keys(a), keys(r))
	}
	if _, ok := st.active["reboot"]; !ok {
		t.Fatal("failed check must keep its problems")
	}

	a, r, _ = diffState(st, []checkResult{
		{prefix: "unit:"},
		{prefix: "reboot"},
	})
	if len(a) != 0 || keys(r) != "reboot,unit:b" {
		t.Fatalf("third: alerts=%s resolved=%s", keys(a), keys(r))
	}
}

func TestDiffStateClearAfter(t *testing.T) {
	p := Problem{Key: "docker:restarting:web", ClearAfter: 3}
	_, _, st := diffState(newAlertState(), []checkResult{{prefix: "docker:", problems: []Problem{p}}})
	for i := 1; i <= 2; i++ {
		var r []Problem
		_, r, st = diffState(st, []checkResult{{prefix: "docker:"}})
		if len(r) != 0 {
			t.Fatalf("resolved after %d clean checks", i)
		}
	}
	// Seen again: the miss counter resets and no new alert is sent.
	a, _, st := diffState(st, []checkResult{{prefix: "docker:", problems: []Problem{p}}})
	if len(a) != 0 || st.misses[p.Key] != 0 {
		t.Fatalf("flap produced alert=%s misses=%d", keys(a), st.misses[p.Key])
	}
	for i := 1; i <= 3; i++ {
		var r []Problem
		_, r, st = diffState(st, []checkResult{{prefix: "docker:"}})
		if (i == 3) != (len(r) == 1) {
			t.Fatalf("check %d: resolved=%s", i, keys(r))
		}
	}
}

func TestDiskHysteresis(t *testing.T) {
	disk := func(pct int) []Disk { return []Disk{{Mount: "/data", UsedPct: pct, Avail: 1 << 30}} }
	active := map[string]Problem{}
	if len(diskProblems(disk(89), 90, active)) != 0 {
		t.Error("89% must not alert")
	}
	ps := diskProblems(disk(90), 90, active)
	if len(ps) != 1 || ps[0].Alert != "▲ <b>Disk is almost full</b>\n<code>/data · 90% used · 1.0G free</code>" {
		t.Fatalf("90%%: %+v", ps)
	}
	active[ps[0].Key] = ps[0]
	if len(diskProblems(disk(86), 90, active)) != 1 {
		t.Error("86% must stay active (hysteresis)")
	}
	if len(diskProblems(disk(84), 90, active)) != 0 {
		t.Error("84% must resolve")
	}
}

func TestAlertItemsAndText(t *testing.T) {
	items := alertItems([]Problem{{Alert: "A1"}, {Alert: "A2"}}, []Problem{{Resolved: "R1"}})
	if strings.Join(items, "|") != "A1|A2|R1" {
		t.Errorf("items = %q", items)
	}
	if one := alertText("▲ <b>x</b>\n<code>y</code>"); one != "▲ <b>x</b>\n<code>y</code>" {
		t.Errorf("single = %q", one)
	}
	if many := alertText("a", "b"); many != "a\n\nb" {
		t.Errorf("batch = %q", many)
	}
	if a := alert("▲", "Disk is <almost> full", "/data · 91%", ""); a != "▲ <b>Disk is &lt;almost&gt; full</b>\n<code>/data · 91%</code>" {
		t.Errorf("alert = %q", a)
	}
}
