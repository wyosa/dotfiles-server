package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"log"
	"os/exec"
	"regexp"
	"strings"
	"time"
)

// Journal watchers follow journalctl -o json from a persisted cursor, so
// events while the bot was down are still reported. Alerts that can't be
// sent go to the retry queue; the cursor is saved only when nothing is held
// in memory.

// journalWatch describes one watcher.
type journalWatch struct {
	name    string
	filters []string                   // journalctl matches, e.g. -t sshd
	cursor  func(st *botState) *string // where its cursor lives in the state
	handle  func(e journalEntry) bool  // called for every entry; true: save the cursor now
	idle    func() bool                // nothing buffered: the cursor may be saved
	stop    func()                     // on exit: hand buffered events to the queue
}

// journalEntry is one line of `journalctl -o json`. MESSAGE is a string, or
// an array of bytes when it isn't valid UTF-8.
type journalEntry struct {
	Message json.RawMessage `json:"MESSAGE"`
	Ident   string          `json:"SYSLOG_IDENTIFIER"`
	Cursor  string          `json:"__CURSOR"`
}

func (e journalEntry) text() string {
	var s string
	if json.Unmarshal(e.Message, &s) == nil {
		return s
	}
	var b []byte
	var nums []int
	if json.Unmarshal(e.Message, &nums) == nil {
		for _, n := range nums {
			b = append(b, byte(n))
		}
	}
	return string(b)
}

// journalArgs resumes after the saved cursor, or starts at the end.
func journalArgs(filters []string, cursor string) []string {
	args := append([]string{"-f", "-o", "json"}, filters...)
	if cursor != "" {
		return append(args, "--after-cursor="+cursor)
	}
	return append(args, "-n", "0")
}

// watchJournal restarts journalctl with backoff when it exits.
func (d *daemon) watchJournal(ctx context.Context, w journalWatch) {
	const minBackoff, maxBackoff = 5 * time.Second, 5 * time.Minute
	backoff := minBackoff
	for {
		started := time.Now()
		err := d.followJournal(ctx, w)
		if ctx.Err() != nil {
			return
		}
		if time.Since(started) > time.Minute {
			backoff = minBackoff
		}
		log.Printf("%s watcher: %v (restart in %s)", w.name, err, backoff)
		if sleepCtx(ctx, backoff) != nil {
			return
		}
		if backoff *= 2; backoff > maxBackoff {
			backoff = maxBackoff
		}
	}
}

func (d *daemon) followJournal(ctx context.Context, w journalWatch) error {
	var cursor string
	d.store.read(func(st *botState) { cursor = *w.cursor(st) })
	saved := cursor
	save := func() {
		if cursor != saved && w.idle() {
			c := cursor
			d.store.update(func(st *botState) { *w.cursor(st) = c })
			saved = cursor
		}
	}
	defer func() {
		if w.stop != nil {
			w.stop()
		}
		save()
	}()

	cmd := exec.CommandContext(ctx, "journalctl", journalArgs(w.filters, cursor)...)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return err
	}
	if err := cmd.Start(); err != nil {
		return err
	}
	sc := bufio.NewScanner(stdout)
	sc.Buffer(make([]byte, 64*1024), 1024*1024)
	lastSave := time.Now()
	for sc.Scan() {
		var e journalEntry
		if json.Unmarshal(sc.Bytes(), &e) != nil {
			continue
		}
		if e.Cursor != "" {
			cursor = e.Cursor
		}
		if w.handle(e) || time.Since(lastSave) > 30*time.Second {
			save()
			lastSave = time.Now()
		}
	}
	err = cmd.Wait()
	msg := strings.TrimSpace(stderr.String())
	if strings.Contains(strings.ToLower(msg), "cursor") {
		cursor = "" // rotated away: start at the end next time
		saved = "-"
	}
	if msg != "" {
		return fmt.Errorf("journalctl exited: %v: %s", err, msg)
	}
	return fmt.Errorf("journalctl exited: %v", err)
}

// sendOrQueue posts an alert now, or queues it for the monitor to retry.
func (d *daemon) sendOrQueue(ctx context.Context, item string) {
	if err := d.postAlert(ctx, item); err != nil {
		log.Printf("send alert: %v (queued)", err)
		d.queueAlert(item)
	}
}

// ── SSH logins ─────────────────────────────────────────────

// OpenSSH 9.8+ (Debian 13) logs authentication as sshd-session.
var acceptedRe = regexp.MustCompile(`^Accepted (\S+) for (\S+) from (\S+) port (\d+)`)

type sshLogin struct {
	Method, User, IP, Port string
}

func parseAccepted(line string) (sshLogin, bool) {
	m := acceptedRe.FindStringSubmatch(strings.TrimSpace(line))
	if m == nil {
		return sshLogin{}, false
	}
	return sshLogin{Method: m[1], User: m[2], IP: m[3], Port: m[4]}, true
}

func (l sshLogin) message() string {
	return alert("→", "New SSH login", l.User+" from "+l.IP+" · "+l.Method)
}

// watchSSH reports successful SSH logins.
func (d *daemon) watchSSH(ctx context.Context) {
	d.watchJournal(ctx, journalWatch{
		name:    "ssh login",
		filters: []string{"-t", "sshd", "-t", "sshd-session"},
		cursor:  func(st *botState) *string { return &st.JournalCursor },
		handle: func(e journalEntry) bool {
			login, ok := parseAccepted(e.text())
			if ok {
				d.sendOrQueue(ctx, login.message())
			}
			return ok
		},
		idle: func() bool { return true },
	})
}
