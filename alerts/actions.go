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

	unitRe      = regexp.MustCompile(`^[A-Za-z0-9@._:\\-]+$`) // \ for systemd escapes (\x2d)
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
		if !strings.HasSuffix(a.arg, ".service") {
			return errors.New("only services can be restarted")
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

// callbackData returns "a:<prefix>[:arg]", or "" if it is too long.
func (a action) callbackData() string {
	for prefix, kind := range actionPrefixes {
		if kind != a.kind {
			continue
		}
		data := "a:" + prefix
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

// actionFromCallback parses what follows "a:".
func actionFromCallback(data string) (action, bool) {
	prefix, arg, _ := strings.Cut(data, ":")
	kind, ok := actionPrefixes[prefix]
	return action{kind: kind, arg: arg}, ok
}

// returnPath is where an action returns when its message is not tracked.
func (a action) returnPath() string {
	switch a.kind {
	case actRestartUnit:
		if p := "svc/u:" + a.arg; navData(p) != "" {
			return p
		}
		return "svc"
	case actRestartContainer:
		return "docker"
	case actUpdates:
		return "updates"
	case actBackup:
		return "backup"
	case actUnban:
		return "bans"
	}
	return rootPath
}

// question is the confirmation's headline and detail line.
func (a action) question(host string) (string, string) {
	// Only the reboot names the host: a deliberate safety check.
	switch a.kind {
	case actReboot:
		return "↯ <b>Reboot " + esc(host) + "?</b>", "Offline for a minute or two."
	case actRestartUnit:
		return "↺ <b>Restart " + esc(a.arg) + "?</b>", ""
	case actRestartContainer:
		return "↺ <b>Restart " + esc(a.arg) + "?</b>", "docker container"
	case actUpdates:
		return "↓ <b>Install security updates?</b>", "a report follows"
	case actBackup:
		return "⊡ <b>Run a backup now?</b>", "runs in the background"
	case actUnban:
		return "⊘ <b>Unban " + esc(a.arg) + "?</b>", "sshd jail"
	}
	return "<b>Run " + esc(a.kind) + "?</b>", ""
}

// progress is shown in place of the view while the action runs.
func (a action) progress() string {
	switch a.kind {
	case actReboot:
		return "◌ Rebooting…"
	case actRestartUnit, actRestartContainer:
		return "◌ Restarting <b>" + esc(a.arg) + "</b>…"
	case actUpdates:
		return "◌ Starting updates…"
	case actBackup:
		return "◌ Starting the backup…"
	case actUnban:
		return "◌ Unbanning <b>" + esc(a.arg) + "</b>…"
	}
	return "◌ Working…"
}

// ── Pending confirmations ──────────────────────────────────

type pendingAction struct {
	action  action
	userID  int64
	ret     string // view to return to
	expires time.Time
	used    bool // confirmed already: a second tap must not run it again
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
	takeUsed
)

func randomNonce() string {
	b := make([]byte, 8)
	if _, err := rand.Read(b); err != nil {
		panic(err) // crypto/rand does not fail on Linux
	}
	return hex.EncodeToString(b)
}

// add registers a confirmation and returns its nonce and expiry.
func (s *pendingStore) add(a action, userID int64, ret string, now time.Time) (string, time.Time) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for k, p := range s.items {
		if now.After(p.expires) {
			delete(s.items, k)
		}
	}
	nonce := randomNonce()
	expires := now.Add(confirmTTL)
	s.items[nonce] = pendingAction{action: a, userID: userID, ret: ret, expires: expires}
	return nonce, expires
}

// take returns the pending action if userID requested it. A wrong user does
// not consume it; a confirmed one stays as a tombstone until it expires.
func (s *pendingStore) take(nonce string, userID int64, now time.Time) (pendingAction, takeStatus) {
	return s.resolve(nonce, userID, now, true)
}

// cancel drops a confirmation (only for its requester).
func (s *pendingStore) cancel(nonce string, userID int64, now time.Time) (pendingAction, takeStatus) {
	return s.resolve(nonce, userID, now, false)
}

func (s *pendingStore) resolve(nonce string, userID int64, now time.Time, confirm bool) (pendingAction, takeStatus) {
	s.mu.Lock()
	defer s.mu.Unlock()
	p, ok := s.items[nonce]
	switch {
	case !ok || now.After(p.expires):
		delete(s.items, nonce)
		return pendingAction{}, takeMissing
	case p.used:
		return p, takeUsed
	case p.userID != userID:
		return pendingAction{}, takeWrongUser
	}
	if confirm {
		p.used = true
		s.items[nonce] = p
	} else {
		delete(s.items, nonce)
	}
	return p, takeOK
}

// checkAction returns a refusal for the user, or "" if a may be requested.
func (d *daemon) checkAction(a action, userID int64, chatType string) string {
	if err := a.validate(); err != nil {
		return "▲ " + strings.ToUpper(err.Error()[:1]) + err.Error()[1:]
	}
	if !d.cfg.ActionsAllowed {
		return "⊘ Actions are disabled on this server (ALLOW_ACTIONS=0)."
	}
	if !d.cfg.isAdmin(userID, chatType) {
		return "⊘ Not allowed: only admins of this server can do that."
	}
	return ""
}

// unitPropsFn is replaced in tests.
var unitPropsFn = unitProps

// precheck looks at the target before asking: a unit must be loaded, allow
// manual starts and be an ordinary service. It returns an extra detail line,
// or a refusal.
func (d *daemon) precheck(ctx context.Context, a action) (detail, refusal string) {
	if a.kind == actUnban {
		if info, present, err := fail2banStatus(ctx); present && err == nil && !contains(info.IPs, a.arg) {
			return "", "○ " + a.arg + " is not banned"
		}
		return "", ""
	}
	if a.kind == actReboot {
		return d.rebootWarnings(ctx), ""
	}
	if a.kind != actRestartUnit {
		return "", ""
	}
	p, err := unitPropsFn(ctx, a.arg, "LoadState", "ActiveState", "RefuseManualStart",
		"DefaultDependencies", "SuccessAction", "FailureAction")
	switch {
	case err != nil:
		return "", "▲ " + shortErr(err)
	case p["LoadState"] != "loaded":
		return "", "▲ No such service: " + a.arg
	case p["RefuseManualStart"] == "yes":
		return "", "⊘ " + a.arg + " can't be started by hand."
	case systemLevelUnit(p):
		return "", "⊘ " + a.arg + " is part of the system itself and can't be restarted from Telegram."
	case !isRunningState(p["ActiveState"]):
		return "will start it (not running now)", ""
	}
	return "", ""
}

// systemLevelUnit: early-boot and shutdown machinery (DefaultDependencies=no:
// systemd-poweroff, emergency, modprobe@…) and units that power off or
// reboot when they finish or fail. Starting one from Telegram could halt
// the server or load a kernel module.
func systemLevelUnit(p map[string]string) bool {
	set := func(v string) bool { return v != "" && v != "none" }
	return p["DefaultDependencies"] == "no" || set(p["SuccessAction"]) || set(p["FailureAction"])
}

// rebootWarnings: a backup or package installation in progress. The reboot
// is still allowed.
func (d *daemon) rebootWarnings(ctx context.Context) string {
	running := func(unit string) bool {
		p, err := unitPropsFn(ctx, unit, "ActiveState")
		return err == nil && isRunningState(p["ActiveState"])
	}
	var warn []string
	if running(backupUnit) {
		warn = append(warn, "▲ A backup is running right now")
	}
	if dpkgLocked() || running(updatesUnit) || running("apt-daily.service") {
		warn = append(warn, "▲ Updates are being installed", "<i>rebooting now may break them</i>")
	}
	return strings.Join(warn, "\n")
}

// confirmView is the confirmation shown in place of the current view; extra
// lines (warnings, "will start it") go under the question.
func (d *daemon) confirmView(a action, nonce, extra string) (string, *InlineKeyboard) {
	head, detail := a.question(d.cfg.ServerName)
	if extra != "" {
		if detail != "" {
			detail += "\n"
		}
		detail += extra
	}
	text := head
	if detail != "" {
		text += "\n" + detail
	}
	text += fmt.Sprintf("\n\n<i>expires in %d min</i>", int(confirmTTL/time.Minute))
	return text, keyboard([]InlineButton{button("✓ Confirm", "ok:"+nonce), button("✕ Cancel", "no:"+nonce)})
}

// askable is what asking to confirm a needs: the permission check, then the
// look at the target. A refusal is shown instead of the confirmation.
func (d *daemon) askable(ctx context.Context, a action, userID int64, chatType string) (extra, refusal string) {
	if notice := d.checkAction(a, userID, chatType); notice != "" {
		return "", notice
	}
	return d.precheck(ctx, a)
}

// requestAction handles an action button: the message turns into its
// confirmation; refusals are toasts.
func (d *daemon) requestAction(ctx context.Context, cq *CallbackQuery, a action) {
	chat := cq.Message.Chat
	extra, refusal := d.askable(ctx, a, cq.From.ID, chat.Type)
	if refusal != "" {
		d.answer(ctx, cq, refusal, true)
		return
	}
	ret := d.messagePath(chat.ID, cq.Message.MessageID)
	if ret == "" {
		ret = a.returnPath()
	}
	nonce, expires := d.pending.add(a, cq.From.ID, ret, time.Now())
	text, kb := d.confirmView(a, nonce, extra)
	if err := d.ui.EditMessage(ctx, chat.ID, cq.Message.MessageID, text, kb); err != nil && !errors.Is(err, errNotModified) {
		d.answer(ctx, cq, "▲ "+shortErr(err), true)
		return
	}
	// Keep the message (and the panel's view) while the confirmation is open.
	d.noteInteraction(viewer{chat: chat, user: cq.From.ID}, cq.Message.MessageID, ret, expires.Unix())
	d.answer(ctx, cq, "", false)
}

// typedAction handles /restart, /unban and /reboot: a standalone window with
// the confirmation (or the refusal). Cancel deletes it; Confirm replaces it
// with the result message.
func (d *daemon) typedAction(ctx context.Context, chat Chat, userID int64, a action) {
	extra, refusal := d.askable(ctx, a, userID, chat.Type)
	if refusal != "" {
		d.sendNotice(ctx, chat, esc(refusal))
		return
	}
	nonce, expires := d.pending.add(a, userID, "", time.Now())
	text, kb := d.confirmView(a, nonce, extra)
	d.sendTemp(ctx, chat, "", text, kb, expires.Unix())
}

// sendNotice sends a standalone note with ✕ Close.
func (d *daemon) sendNotice(ctx context.Context, chat Chat, text string) {
	d.sendTemp(ctx, chat, "", text, closeKeyboard("✕ Close"), 0)
}

// resolveAction handles ✓ Confirm / ✕ Cancel. A confirmed action runs in its
// own goroutine so slow actions don't hold a handler slot.
func (d *daemon) resolveAction(ctx context.Context, cq *CallbackQuery, confirm bool, nonce string) {
	v := viewer{chat: cq.Message.Chat, user: cq.From.ID}
	msgID := cq.Message.MessageID
	take := d.pending.take
	if !confirm {
		take = d.pending.cancel
	}
	p, st := take(nonce, cq.From.ID, time.Now())
	switch st {
	case takeUsed:
		d.answer(ctx, cq, "Already running…", false)
		return
	case takeWrongUser:
		d.answer(ctx, cq, "Only the person who asked can confirm or cancel.", true)
		return
	case takeMissing:
		d.answer(ctx, cq, "This confirmation has expired.", false)
		d.backTo(ctx, v, msgID, d.messagePath(v.chat.ID, msgID))
		return
	}
	// p.ret is "" for a standalone confirmation opened by a typed command.
	if !confirm {
		d.answer(ctx, cq, "Cancelled", false)
		d.backTo(ctx, v, msgID, p.ret)
		return
	}
	if notice := d.checkAction(p.action, cq.From.ID, v.chat.Type); notice != "" {
		d.answer(ctx, cq, notice, true)
		d.backTo(ctx, v, msgID, p.ret)
		return
	}
	d.answer(ctx, cq, "Running…", false)
	if err := d.ui.EditMessage(ctx, v.chat.ID, msgID, p.action.progress(), nil); err != nil {
		log.Printf("edit: %v", err)
	}
	log.Printf("action %s %q confirmed by user %d", p.action.kind, p.action.arg, cq.From.ID)
	d.goTask(func() {
		if r := d.execute(ctx, p.action); r.head != "" {
			d.postResult(ctx, r)
		}
		d.backTo(ctx, v, msgID, p.ret)
	})
}

// backTo shows path in a message after a confirmation; with no path (a
// standalone window) the message is deleted.
func (d *daemon) backTo(ctx context.Context, v viewer, id int64, path string) {
	if path == "" {
		if w := d.windowOf(v.chat.ID, id); w.standalone || w.root != rootPath {
			d.deleteQuietly(ctx, v.chat.ID, id)
			d.store.untrack(v.chat.ID, id)
			return
		}
		path = rootPath
	}
	if err := d.showIn(ctx, v, id, path); err != nil && !errors.Is(err, errNotModified) {
		log.Printf("show %s: %v", path, err)
	}
}

// execute runs a confirmed action and returns its result (empty head: none).
func (d *daemon) execute(ctx context.Context, a action) result {
	failed := func(head string, err error) result {
		return result{head: "✗ <b>" + head + "</b>", detail: esc(shortErr(err))}
	}
	switch a.kind {
	case actReboot:
		// Post first: the message is deleted on schedule after the reboot.
		d.postResult(ctx, result{head: "↯ <b>Rebooting</b>", detail: "back in a minute or two"})
		// systemctl, not /sbin/reboot: molly-guard wraps the latter.
		if _, err := runCmdTimeout(ctx, 30*time.Second, "systemctl", "reboot"); err != nil {
			return failed("Reboot failed", err)
		}
		return result{}

	case actRestartUnit:
		if a.arg == "server-alerts.service" {
			if _, err := runCmd(ctx, "systemctl", "restart", "--no-block", a.arg); err != nil {
				return failed("Restart failed", err)
			}
			return result{head: "↻ <b>server-alerts</b> restarting", detail: "back in a few seconds"}
		}
		if _, err := runCmdTimeout(ctx, 3*time.Minute, "systemctl", "restart", a.arg); err != nil {
			return result{head: "✗ <b>" + esc(a.arg) + "</b> failed to restart", detail: esc(shortErr(err))}
		}
		state, _ := runCmd(ctx, "systemctl", "is-active", a.arg)
		return result{head: "✓ <b>" + esc(a.arg) + "</b> restarted", detail: "now " + esc(strings.TrimSpace(state))}

	case actRestartContainer:
		if _, err := runCmdTimeout(ctx, 3*time.Minute, "docker", "restart", a.arg); err != nil {
			return result{head: "✗ <b>" + esc(a.arg) + "</b> failed to restart", detail: esc(shortErr(err))}
		}
		return result{head: "✓ <b>" + esc(a.arg) + "</b> restarted", detail: "docker container"}

	case actUpdates:
		if _, err := runCmd(ctx, "systemctl", "start", "--no-block", updatesUnit); err != nil {
			return failed("Updates did not start", err)
		}
		return result{head: "↓ <b>Installing security updates</b>", detail: "report follows"}

	case actBackup:
		return d.startBackup(ctx)

	case actUnban:
		out, err := runCmd(ctx, "fail2ban-client", "set", "sshd", "unbanip", a.arg)
		if err != nil {
			return failed("Unban failed", err)
		}
		if strings.TrimSpace(out) == "0" {
			return result{head: "○ <b>" + esc(a.arg) + "</b> was not banned", detail: "sshd jail"}
		}
		return result{head: "✓ <b>" + esc(a.arg) + "</b> unbanned", detail: "sshd jail"}
	}
	return result{head: "▲ <b>Unknown action</b>"}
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

// parseSystemdTime reads a `systemctl show` timestamp such as
// "Tue 2026-11-24 03:00:00 UTC", printed in the server's time zone.
func parseSystemdTime(s string) (time.Time, bool) {
	t, err := time.ParseInLocation("Mon 2006-01-02 15:04:05 MST", s, time.Local)
	return t, err == nil
}

func isRunningState(s string) bool {
	return s == "activating" || s == "active" || s == "deactivating" || s == "reloading"
}

func (d *daemon) startBackup(ctx context.Context) result {
	props, err := unitProps(ctx, backupUnit, "ActiveState", "LoadState", "InactiveExitTimestampMonotonic")
	if err != nil {
		return result{head: "✗ <b>Backup failed to start</b>", detail: esc(shortErr(err))}
	}
	if props["LoadState"] == "not-found" {
		return result{head: "✗ <b>Backup failed to start</b>", detail: backupUnit + " is not installed"}
	}
	running := isRunningState(props["ActiveState"])
	if !running {
		if _, err := runCmd(ctx, "systemctl", "start", "--no-block", backupUnit); err != nil {
			return result{head: "✗ <b>Backup failed to start</b>", detail: esc(shortErr(err))}
		}
	}
	w := backupWatch{Since: time.Now().Unix(), Started: running, T0: props["InactiveExitTimestampMonotonic"]}
	if d.beginBackupWatch(w) {
		d.goTask(func() { d.watchBackup(ctx, w) })
	} // else the watcher that is already running reports
	if running {
		return result{head: "● <b>Backup already running</b>", detail: "result follows"}
	}
	return result{head: "⊡ <b>Backup started</b>", detail: "result follows"}
}

// beginBackupWatch claims the single backup watcher and persists it, so a
// restart resumes it.
func (d *daemon) beginBackupWatch(w backupWatch) bool {
	d.watchMu.Lock()
	defer d.watchMu.Unlock()
	if d.backupWatching {
		return false
	}
	d.backupWatching = true
	d.store.update(func(st *botState) { st.BackupWatch = &w })
	return true
}

func (d *daemon) endBackupWatch() {
	d.watchMu.Lock()
	defer d.watchMu.Unlock()
	d.backupWatching = false
	d.store.update(func(st *botState) { st.BackupWatch = nil })
}

// resumeBackupWatch continues a watch that was running before a restart.
func (d *daemon) resumeBackupWatch(ctx context.Context) {
	var w *backupWatch
	d.store.read(func(st *botState) {
		if st.BackupWatch != nil {
			c := *st.BackupWatch
			w = &c
		}
	})
	if w == nil {
		return
	}
	d.watchMu.Lock()
	d.backupWatching = true
	d.watchMu.Unlock()
	d.goTask(func() { d.watchBackup(ctx, *w) })
}

// watchBackup waits for the backup unit to finish and reports the result.
// w.Started is true once our run has begun (or the unit was already
// running); until then a change of InactiveExitTimestampMonotonic (w.T0)
// shows the start.
func (d *daemon) watchBackup(ctx context.Context, w backupWatch) {
	begin := time.Unix(w.Since, 0)
	finish := func(r result) {
		d.postResult(ctx, r)
		d.endBackupWatch()
	}
	for time.Since(begin) < backupWatchMax {
		if sleepCtx(ctx, backupPoll) != nil {
			return // shutting down: the persisted watch resumes after the restart
		}
		props, err := unitProps(ctx, backupUnit, "ActiveState", "Result", "InactiveExitTimestampMonotonic")
		if err != nil {
			log.Printf("backup watch: %v", err)
			continue
		}
		if !w.Started {
			if props["InactiveExitTimestampMonotonic"] != w.T0 {
				w.Started = true
				ws := w
				d.store.update(func(st *botState) { st.BackupWatch = &ws })
			} else if time.Since(begin) > 2*time.Minute {
				finish(result{head: "▲ <b>Backup did not start</b>", detail: "see <code>systemctl status " + backupUnit + "</code>"})
				return
			}
		}
		state := props["ActiveState"]
		if !w.Started || isRunningState(state) {
			continue
		}
		took := formatDuration(time.Since(begin))
		if state == "inactive" && props["Result"] == "success" {
			finish(result{head: "✓ <b>Backup finished</b>", detail: "took " + took})
			return
		}
		r := result{head: "✗ <b>Backup failed</b>", detail: esc(props["Result"]) + " after " + took}
		// The result goes to the whole chat: logs only in a private one (in a
		// group only admins may read them: /logs server-backup).
		if d.cfg.ChatID > 0 {
			if logs, _ := runCmd(ctx, "journalctl", "-u", backupUnit, "-n", "15", "--no-pager", "-o", "cat"); strings.TrimSpace(logs) != "" {
				r.extra = "<pre>" + esc(tailToFit(strings.TrimSpace(logs), 2500)) + "</pre>"
			}
		} else {
			r.extra = "<code>/logs server-backup</code>"
		}
		finish(r)
		return
	}
	finish(result{head: "▲ <b>Backup still running</b>", detail: "stopped watching after " + formatDuration(backupWatchMax)})
}
