package main

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"log"
	"net"
	"os"
	"regexp"
	"strings"
	"sync"
	"time"
)

// Actions change the server. Each one needs ALLOW_ACTIONS=1, an admin sender
// and a confirmation by the same user within confirmTTL.

const (
	actReboot           = "reboot"
	actRestartUnit      = "restart-unit"
	actRestartContainer = "restart-container"
	actUpdates          = "updates"
	actBackup           = "backup"
	actUnban            = "unban"

	confirmTTL     = 2 * time.Minute
	backupUnit     = "server-backup.service"
	updatesUnit    = "apt-daily-upgrade.service"
	callbackMaxLen = 64
)

var (
	backupBin      = "/usr/local/sbin/server-backup"
	backupPoll     = 10 * time.Second
	backupWatchMax = 3 * time.Hour

	unitRe      = regexp.MustCompile(`^[A-Za-z0-9@._:\-]+$`)
	containerRe = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_.-]*$`)
)

// callback prefixes for buttons that request an action
var actionPrefixes = map[string]string{
	"rb": actReboot, "ru": actRestartUnit, "rc": actRestartContainer,
	"up": actUpdates, "bk": actBackup, "ub": actUnban,
}

type action struct {
	kind, arg string
}

func validUnit(s string) bool {
	return len(s) <= 256 && unitRe.MatchString(s) && !strings.HasPrefix(s, "-")
}

func validContainer(s string) bool {
	return len(s) <= 128 && containerRe.MatchString(s)
}

func fileExists(path string) bool {
	_, err := os.Stat(path)
	return err == nil
}

func (a action) validate() error {
	switch a.kind {
	case actReboot, actUpdates:
		return nil
	case actRestartUnit:
		if !validUnit(a.arg) {
			return errors.New("invalid unit name")
		}
	case actRestartContainer:
		if !validContainer(a.arg) {
			return errors.New("invalid container name")
		}
	case actUnban:
		if net.ParseIP(a.arg) == nil {
			return errors.New("invalid IP address")
		}
	case actBackup:
		if !fileExists(backupBin) {
			return errors.New("backups are not configured")
		}
	default:
		return errors.New("unknown action")
	}
	return nil
}

// callbackData returns the button data for the action, or "" if it is too long.
func (a action) callbackData() string {
	for prefix, kind := range actionPrefixes {
		if kind != a.kind {
			continue
		}
		data := prefix
		if a.arg != "" {
			data += ":" + a.arg
		}
		if len(data) > callbackMaxLen {
			return ""
		}
		return data
	}
	return ""
}

func actionFromCallback(data string) (action, bool) {
	prefix, arg, _ := strings.Cut(data, ":")
	kind, ok := actionPrefixes[prefix]
	return action{kind: kind, arg: arg}, ok
}

func (a action) question() string {
	switch a.kind {
	case actReboot:
		return "🔄 Reboot the server now?"
	case actRestartUnit:
		return "🔄 Restart unit <code>" + esc(a.arg) + "</code>?"
	case actRestartContainer:
		return "🐳 Restart container <code>" + esc(a.arg) + "</code>?"
	case actUpdates:
		return "📦 Install security updates now (unattended-upgrades)?"
	case actBackup:
		return "💾 Run a backup now?"
	case actUnban:
		return "🚫 Unban <code>" + esc(a.arg) + "</code>?"
	}
	return "Run " + esc(a.kind) + "?"
}

func (a action) title() string {
	switch a.kind {
	case actReboot:
		return "Reboot"
	case actRestartUnit:
		return "Restart <code>" + esc(a.arg) + "</code>"
	case actRestartContainer:
		return "Restart container <code>" + esc(a.arg) + "</code>"
	case actUpdates:
		return "Security updates"
	case actBackup:
		return "Backup"
	case actUnban:
		return "Unban <code>" + esc(a.arg) + "</code>"
	}
	return esc(a.kind)
}

// ── Pending confirmations ──────────────────────────────────

type pendingAction struct {
	action  action
	userID  int64
	expires time.Time
}

type pendingStore struct {
	mu    sync.Mutex
	items map[string]pendingAction
}

func newPendingStore() *pendingStore {
	return &pendingStore{items: map[string]pendingAction{}}
}

type takeStatus int

const (
	takeOK takeStatus = iota
	takeMissing
	takeWrongUser
)

func randomNonce() string {
	b := make([]byte, 8)
	if _, err := rand.Read(b); err != nil {
		panic(err) // crypto/rand does not fail on Linux
	}
	return hex.EncodeToString(b)
}

func (s *pendingStore) add(a action, userID int64, now time.Time) string {
	s.mu.Lock()
	defer s.mu.Unlock()
	for k, p := range s.items {
		if now.After(p.expires) {
			delete(s.items, k)
		}
	}
	nonce := randomNonce()
	s.items[nonce] = pendingAction{action: a, userID: userID, expires: now.Add(confirmTTL)}
	return nonce
}

// take returns the pending action if userID requested it; a wrong user does
// not consume it.
func (s *pendingStore) take(nonce string, userID int64, now time.Time) (action, takeStatus) {
	s.mu.Lock()
	defer s.mu.Unlock()
	p, ok := s.items[nonce]
	if !ok || now.After(p.expires) {
		delete(s.items, nonce)
		return action{}, takeMissing
	}
	if p.userID != userID {
		return action{}, takeWrongUser
	}
	delete(s.items, nonce)
	return p.action, takeOK
}

func confirmKeyboard(nonce string) *InlineKeyboard {
	return keyboard([]InlineButton{button("✅ Confirm", "ok:"+nonce), button("✖️ Cancel", "no:"+nonce)})
}

// askAction checks an action and sends the confirmation message. It returns a
// plain-text notice when the action is refused.
func (d *daemon) askAction(ctx context.Context, r request, a action) string {
	if err := a.validate(); err != nil {
		return "⚠️ " + err.Error()
	}
	if !d.cfg.ActionsAllowed {
		return "⛔ Actions are disabled on this server (ALLOW_ACTIONS=0)"
	}
	if !d.cfg.isAdmin(r.userID, r.chat.Type) {
		return "⛔ Not allowed: you are not an admin of this server"
	}
	nonce := d.pending.add(a, r.userID, time.Now())
	d.reply(ctx, a.question()+"\n<i>Expires in 2 minutes.</i>", confirmKeyboard(nonce))
	return ""
}

// resolveAction handles the Confirm/Cancel buttons.
func (d *daemon) resolveAction(ctx context.Context, cq *CallbackQuery, confirm bool, nonce string) {
	msgID := cq.Message.MessageID
	a, st := d.pending.take(nonce, cq.From.ID, time.Now())
	switch st {
	case takeWrongUser:
		d.answer(ctx, cq, "Only the person who asked can confirm or cancel.", true)
		return
	case takeMissing:
		d.answer(ctx, cq, "This request has expired.", false)
		d.edit(ctx, msgID, "⌛ Request expired.")
		return
	}
	if !confirm {
		d.answer(ctx, cq, "Cancelled", false)
		d.edit(ctx, msgID, "✖️ Cancelled: "+a.title())
		return
	}
	if !d.cfg.ActionsAllowed || !d.cfg.isAdmin(cq.From.ID, cq.Message.Chat.Type) {
		d.answer(ctx, cq, "Not allowed", true)
		d.edit(ctx, msgID, "⛔ Not allowed: "+a.title())
		return
	}
	d.answer(ctx, cq, "Running…", false)
	d.edit(ctx, msgID, "⏳ "+a.title()+"…")
	log.Printf("action %s %q confirmed by user %d", a.kind, a.arg, cq.From.ID)
	if result := d.execute(ctx, a, msgID); result != "" {
		d.edit(ctx, msgID, result)
	}
}

func (d *daemon) execute(ctx context.Context, a action, msgID int64) string {
	switch a.kind {
	case actReboot:
		d.edit(ctx, msgID, "🔄 Rebooting…")
		// systemctl, not /sbin/reboot: molly-guard wraps the latter.
		if _, err := runCmdTimeout(ctx, 30*time.Second, "systemctl", "reboot"); err != nil {
			return "❌ Reboot failed: " + esc(shortErr(err))
		}
		return ""

	case actRestartUnit:
		if a.arg == "server-alerts" || a.arg == "server-alerts.service" {
			if _, err := runCmd(ctx, "systemctl", "restart", "--no-block", a.arg); err != nil {
				return "❌ Restart failed: " + esc(shortErr(err))
			}
			return "🔄 Restarting server-alerts: expect a start message."
		}
		_, err := runCmdTimeout(ctx, 3*time.Minute, "systemctl", "restart", a.arg)
		state, _ := runCmd(ctx, "systemctl", "is-active", a.arg)
		state = strings.TrimSpace(state)
		if err != nil {
			return fmt.Sprintf("❌ Restart of <code>%s</code> failed (%s): %s", esc(a.arg), esc(state), esc(shortErr(err)))
		}
		return fmt.Sprintf("✅ <code>%s</code> restarted: %s", esc(a.arg), esc(state))

	case actRestartContainer:
		if _, err := runCmdTimeout(ctx, 3*time.Minute, "docker", "restart", a.arg); err != nil {
			return "❌ Restart of container <code>" + esc(a.arg) + "</code> failed: " + esc(shortErr(err))
		}
		return "✅ Container <code>" + esc(a.arg) + "</code> restarted"

	case actUpdates:
		if _, err := runCmd(ctx, "systemctl", "start", "--no-block", updatesUnit); err != nil {
			return "❌ Could not start updates: " + esc(shortErr(err))
		}
		return "📦 Installing security updates in the background. A report follows when unattended-upgrades finishes (only if something was installed or failed)."

	case actBackup:
		return d.startBackup(ctx)

	case actUnban:
		out, err := runCmd(ctx, "fail2ban-client", "set", "sshd", "unbanip", a.arg)
		if err != nil {
			return "❌ Unban failed: " + esc(shortErr(err))
		}
		if strings.TrimSpace(out) == "0" {
			return "ℹ️ <code>" + esc(a.arg) + "</code> was not banned"
		}
		return "✅ <code>" + esc(a.arg) + "</code> unbanned"
	}
	return "⚠️ Unknown action"
}

// ── Backup ─────────────────────────────────────────────────

func parseProps(out string) map[string]string {
	props := map[string]string{}
	for _, line := range strings.Split(out, "\n") {
		if k, v, ok := strings.Cut(strings.TrimSpace(line), "="); ok {
			props[k] = v
		}
	}
	return props
}

// unitProps runs `systemctl show` for one unit.
func unitProps(ctx context.Context, unit string, names ...string) (map[string]string, error) {
	args := []string{"show"}
	for _, n := range names {
		args = append(args, "-p", n)
	}
	out, err := runCmd(ctx, "systemctl", append(args, unit)...)
	if err != nil {
		return nil, err
	}
	return parseProps(out), nil
}

func isRunningState(s string) bool {
	return s == "activating" || s == "active" || s == "deactivating" || s == "reloading"
}

func (d *daemon) startBackup(ctx context.Context) string {
	props, err := unitProps(ctx, backupUnit, "ActiveState", "LoadState", "InactiveExitTimestampMonotonic")
	if err != nil {
		return "❌ " + esc(shortErr(err))
	}
	if props["LoadState"] == "not-found" {
		return "❌ <code>" + backupUnit + "</code> is not installed"
	}
	running := isRunningState(props["ActiveState"])
	if !running {
		if _, err := runCmd(ctx, "systemctl", "start", "--no-block", backupUnit); err != nil {
			return "❌ Could not start the backup: " + esc(shortErr(err))
		}
	}
	t0 := props["InactiveExitTimestampMonotonic"]
	d.goTask(func() { d.watchBackup(ctx, running, t0) })
	if running {
		return "💾 A backup is already running. I'll report when it finishes."
	}
	return "💾 Backup started. I'll report when it finishes."
}

// watchBackup waits for the backup unit to finish and reports the result.
// started is true if the unit was already running; otherwise a change of
// InactiveExitTimestampMonotonic (t0) shows that our run has begun.
func (d *daemon) watchBackup(ctx context.Context, started bool, t0 string) {
	begin := time.Now()
	for time.Since(begin) < backupWatchMax {
		if sleepCtx(ctx, backupPoll) != nil {
			return
		}
		props, err := unitProps(ctx, backupUnit, "ActiveState", "Result", "InactiveExitTimestampMonotonic")
		if err != nil {
			log.Printf("backup watch: %v", err)
			continue
		}
		if !started {
			if props["InactiveExitTimestampMonotonic"] != t0 {
				started = true
			} else if time.Since(begin) > 2*time.Minute {
				d.reply(ctx, "⚠️ The backup did not start. Check <code>systemctl status "+backupUnit+"</code>.", nil)
				return
			}
		}
		state := props["ActiveState"]
		if !started || isRunningState(state) {
			continue
		}
		took := formatDuration(time.Since(begin))
		if state == "inactive" && props["Result"] == "success" {
			d.reply(ctx, "✅ Backup finished ("+took+")", nil)
			return
		}
		logs, _ := runCmd(ctx, "journalctl", "-u", backupUnit, "-n", "15", "--no-pager", "-o", "cat")
		msg := fmt.Sprintf("❌ Backup failed (%s, after %s)", esc(props["Result"]), took)
		if logs = strings.TrimSpace(logs); logs != "" {
			msg += "\n<pre>" + esc(tailToFit(logs, 2500)) + "</pre>"
		}
		d.reply(ctx, msg, nil)
		return
	}
	d.reply(ctx, "⚠️ The backup is still running after "+formatDuration(backupWatchMax)+"; I stopped watching it.", nil)
}
