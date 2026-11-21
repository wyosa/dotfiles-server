package main

import (
	"context"
	"errors"
	"os"
	"strconv"
	"strings"
	"time"
)

// server-backup writes the time of the last fully successful run here
// (unix seconds). Variable for tests.
var backupStampFile = "/var/lib/server-backup/last-success"

const backupOverdueKey = "backup:overdue"

// readBackupStamp returns the time of the last successful backup; ok is false
// when there is no stamp yet. Unparsable content falls back to the mtime.
func readBackupStamp(path string) (last time.Time, ok bool, err error) {
	data, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return time.Time{}, false, nil
	}
	if err != nil {
		return time.Time{}, false, err
	}
	if n, err := strconv.ParseInt(strings.TrimSpace(string(data)), 10, 64); err == nil && n > 0 {
		return time.Unix(n, 0), true, nil
	}
	st, err := os.Stat(path)
	if err != nil {
		return time.Time{}, false, err
	}
	return st.ModTime(), true, nil
}

func backupAge(last, now time.Time) time.Duration {
	if age := now.Sub(last); age > 0 {
		return age
	}
	return 0 // clock moved back
}

// backupAgeCheck: overdue once the last success is older than maxAge. A
// failed run alerts on its own; this catches the runs that never happened
// (timer stopped, server off at backup time, a hook hanging forever).
func backupAgeCheck(last, now time.Time, maxAge time.Duration) checkOutput {
	ago := "last success " + formatDuration(backupAge(last, now)) + " ago"
	resolved := alert("✓", "Backups are on time again", ago)
	out := checkOutput{resolved: map[string]string{backupOverdueKey: resolved}}
	if backupAge(last, now) > maxAge {
		out.problems = []Problem{{
			Key:      backupOverdueKey,
			Alert:    alert("▲", "Backup is overdue", ago, "/backup"),
			Resolved: resolved,
		}}
	}
	return out
}

// checkBackupAge only judges configured backups with a known last success;
// if backups were removed meanwhile, an active alert is dropped silently.
func (d *daemon) checkBackupAge(_ context.Context, _ map[string]Problem) (checkOutput, error) {
	silent := checkOutput{resolved: map[string]string{backupOverdueKey: ""}}
	if !fileExists(backupBin) {
		return silent, nil
	}
	last, ok, err := readBackupStamp(backupStampFile)
	if err != nil {
		return checkOutput{}, err
	}
	if !ok {
		return silent, nil
	}
	return backupAgeCheck(last, time.Now(), d.cfg.BackupAge), nil
}

// backupAgeLine is the /backup view line for the last success.
func backupAgeLine(last, now time.Time, maxAge time.Duration) string {
	age := backupAge(last, now)
	text := "last success " + formatDuration(age) + " ago"
	if maxAge > 0 && age > maxAge {
		return "▲ " + text + " · overdue"
	}
	return "<i>" + text + "</i>"
}
