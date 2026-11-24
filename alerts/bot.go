package main

import (
	"context"
	"errors"
	"fmt"
	"log"
	"net"
	"runtime/debug"
	"strconv"
	"strings"
	"time"
)

const (
	pollTimeout   = 50 // seconds, getUpdates long polling
	commandMaxAge = 10 * time.Minute
	maxHandlers   = 4 // updates handled concurrently
)

// allowedUpdates: what the daemon handles. Telegram remembers the last list
// (also the one `chats` sends) until the next getUpdates changes it.
var allowedUpdates = []string{"message", "callback_query", "my_chat_member"}

// chatsUpdates: `chats` also looks at edits and channel posts to find chats.
var chatsUpdates = []string{"message", "edited_message", "channel_post", "callback_query", "my_chat_member"}

// maxForeignLogged bounds the chats whose ignored messages are logged (once each).
const maxForeignLogged = 256

var botCommands = []BotCommand{
	{Command: "start", Description: "Open the control panel"},
	{Command: "menu", Description: "Open the control panel"},
	{Command: "status", Description: "Server status"},
	{Command: "stats", Description: "Graphs: /stats 1h, 24h, 7d"},
	{Command: "top", Description: "Top processes"},
	{Command: "docker", Description: "Docker containers"},
	{Command: "services", Description: "Services"},
	{Command: "logs", Description: "Logs: /logs nginx 50"},
	{Command: "updates", Description: "Package updates"},
	{Command: "backup", Description: "Backups"},
	{Command: "bans", Description: "Fail2ban bans"},
	{Command: "unban", Description: "Unban: /unban 1.2.3.4"},
	{Command: "restart", Description: "Restart: /restart nginx"},
	{Command: "reboot", Description: "Reboot the server"},
	{Command: "help", Description: "How to use the bot"},
}

// goTask runs f in the background; cmdRun waits for these on shutdown.
func (d *daemon) goTask(f func()) {
	d.tasks.Add(1)
	go func() {
		defer d.tasks.Done()
		defer func() {
			if r := recover(); r != nil {
				log.Printf("panic: %v\n%s", r, debug.Stack())
			}
		}()
		f()
	}()
}

// pollCommands answers bot commands and buttons from the configured chat
// only.
func (d *daemon) pollCommands(ctx context.Context) {
	sem := make(chan struct{}, maxHandlers)
	var offset int64
	backoff := time.Second
	// Our username tells our commands from other bots' in groups.
	for d.botUser == "" {
		me, err := d.tg.GetMe(ctx)
		if err == nil && me.Username != "" {
			d.botUser = me.Username
			break
		}
		log.Printf("getMe: %v (retry in %s)", err, backoff)
		if sleepCtx(ctx, backoff) != nil {
			return
		}
		if backoff *= 2; backoff > time.Minute {
			backoff = time.Minute
		}
	}
	backoff = time.Second
	commandsSet := false
	firstBatch := true
	for {
		updates, err := d.tg.GetUpdates(ctx, offset, pollTimeout, allowedUpdates)
		if ctx.Err() != nil {
			return
		}
		if err != nil {
			delay := backoff
			var apiErr *APIError
			if errors.As(err, &apiErr) {
				if apiErr.RetryAfter > 0 {
					delay = time.Duration(apiErr.RetryAfter) * time.Second
				}
				if apiErr.Code == 409 {
					err = fmt.Errorf("%w (another process polls this bot: use one bot per server or set TG_COMMANDS=0)", err)
				}
			}
			log.Printf("getUpdates: %v (retry in %s)", err, delay)
			if sleepCtx(ctx, delay) != nil {
				return
			}
			if backoff *= 2; backoff > time.Minute {
				backoff = time.Minute
			}
			continue
		}
		backoff = time.Second
		backlog := firstBatch // only the backlog after a start is age-filtered
		firstBatch = false
		if !commandsSet {
			// Fills the command menu in Telegram clients; not critical.
			if err := d.tg.SetMyCommands(ctx, botCommands); err != nil {
				log.Printf("setMyCommands: %v", err)
			}
			commandsSet = true
		}
		for _, u := range updates {
			if u.UpdateID >= offset {
				offset = u.UpdateID + 1
			}
			u := u
			u.backlog = backlog
			select {
			case sem <- struct{}{}:
			case <-ctx.Done():
				return
			}
			d.goTask(func() {
				defer func() { <-sem }()
				d.handleUpdate(ctx, u)
			})
		}
	}
}

func (d *daemon) handleUpdate(ctx context.Context, u Update) {
	switch {
	case u.Message != nil:
		d.handleMessage(ctx, u.Message, u.backlog)
	case u.CallbackQuery != nil:
		d.handleCallback(ctx, u.CallbackQuery)
	case u.MyChatMember != nil:
		d.handleMembership(ctx, u.MyChatMember)
	}
}

// logForeign logs an ignored update from another chat once per chat, so
// strangers can't flood the journal.
func (d *daemon) logForeign(chatID int64, format string, args ...interface{}) {
	d.foreignMu.Lock()
	if d.foreign == nil {
		d.foreign = map[int64]bool{}
	}
	seen, full := d.foreign[chatID], len(d.foreign) >= maxForeignLogged
	if !seen && !full {
		d.foreign[chatID] = true
	}
	d.foreignMu.Unlock()
	if !seen && !full {
		log.Printf(format, args...)
	}
}

// handleMembership leaves every group or channel the bot is added to other
// than the configured chat.
func (d *daemon) handleMembership(ctx context.Context, m *ChatMemberUpdated) {
	if m.Chat.ID == d.cfg.ChatID || m.Chat.Type == "private" {
		return
	}
	if s := m.NewChatMember.Status; s != "member" && s != "administrator" {
		return
	}
	log.Printf("leaving %s %d (%s): not the configured chat", m.Chat.Type, m.Chat.ID, m.Chat.displayName())
	if err := d.ui.LeaveChat(ctx, m.Chat.ID); err != nil {
		log.Printf("leaveChat %d: %v", m.Chat.ID, err)
	}
}

// mayUse: in a group with TG_ADMINS only those admins get any answer.
// Without TG_ADMINS the group may look (actions need an admin anyway); the
// private chat belongs to its owner.
func (d *daemon) mayUse(chat Chat, userID int64) bool {
	return chat.Type == "private" || len(d.cfg.Admins) == 0 || d.cfg.isAdmin(userID, chat.Type)
}

// knownCommands are the commands the bot answers; anything else is ignored.
var knownCommands = map[string]bool{
	"/start": true, "/menu": true, "/status": true, "/stats": true, "/top": true, "/docker": true,
	"/services": true, "/logs": true, "/updates": true, "/backup": true, "/bans": true,
	"/unban": true, "/restart": true, "/reboot": true, "/help": true,
}

// handleMessage handles typed commands: the command message is deleted and
// the view opens as a temporary message (/start and /menu open the panel).
// Unknown commands and commands for other bots are left alone.
func (d *daemon) handleMessage(ctx context.Context, m *Message, backlog bool) {
	if m.Chat.ID != d.cfg.ChatID {
		d.logForeign(m.Chat.ID, "ignoring messages from chat %d (%s %s)", m.Chat.ID, m.Chat.Type, m.Chat.displayName())
		return
	}
	var userID int64
	if m.From != nil {
		userID = m.From.ID
	}
	// Only the backlog fetched right after a start is filtered by age, so a
	// clock that is ahead doesn't drop every command.
	stale := backlog && m.Date > 0 && time.Since(time.Unix(m.Date, 0)) > commandMaxAge
	if !strings.HasPrefix(strings.TrimSpace(m.Text), "/") {
		if !stale && d.mayUse(m.Chat, userID) {
			d.handleText(ctx, m.Chat, userID, m.MessageID, m.Text)
		}
		return
	}
	cmd, target, args := parseCommand(m.Text)
	if !knownCommands[cmd] || (target != "" && !strings.EqualFold(target, d.botUser)) {
		return
	}
	if !d.mayUse(m.Chat, userID) {
		return
	}
	if stale {
		log.Printf("ignoring stale command %s", cmd)
		return
	}
	// Keep the chat clean. Works in private chats; in groups only for admins.
	_ = d.ui.DeleteMessage(ctx, m.Chat.ID, m.MessageID)

	arg := func(i int) string {
		if i < len(args) {
			return args[i]
		}
		return ""
	}
	usage := func(text string) { d.sendNotice(ctx, m.Chat, text) }
	switch cmd {
	case "/start", "/menu":
		d.openPanel(ctx, viewer{chat: m.Chat, user: userID})
	case "/restart":
		if arg(0) == "" {
			usage("Usage: <code>/restart nginx</code>")
			return
		}
		d.typedAction(ctx, m.Chat, userID, action{kind: actRestartUnit, arg: serviceName(arg(0))})
	case "/unban":
		if arg(0) == "" {
			usage("Usage: <code>/unban 1.2.3.4</code>")
			return
		}
		d.typedAction(ctx, m.Chat, userID, action{kind: actUnban, arg: arg(0)})
	case "/reboot":
		d.typedAction(ctx, m.Chat, userID, action{kind: actReboot})
	case "/logs":
		unit := serviceName(arg(0))
		switch {
		case unit == "":
			usage("Usage: <code>/logs nginx [lines]</code>")
			return
		case !validUnit(unit):
			usage("▲ Invalid unit name")
			return
		case !d.canSeeLogs(m.Chat, userID):
			usage("⊘ Only admins can read logs here.")
			return
		}
		path := "svc/u:" + unit + "/logs"
		if n, err := strconv.Atoi(arg(1)); err == nil && n > 0 {
			path += ":" + strconv.Itoa(n)
		}
		d.openTemp(ctx, viewer{chat: m.Chat, user: userID}, path)
	default:
		d.openTemp(ctx, viewer{chat: m.Chat, user: userID}, commandPath(cmd, arg(0)))
	}
}

// handleText: an address sent while Bans is open asks to unban it, and the
// Bans message turns into the confirmation (back to Bans afterwards). Any
// other text is left alone.
func (d *daemon) handleText(ctx context.Context, chat Chat, userID, msgID int64, text string) {
	ip := strings.TrimSpace(text)
	if net.ParseIP(ip) == nil {
		return
	}
	id, ok := d.store.showing(chat.ID, "bans")
	if !ok {
		return
	}
	_ = d.ui.DeleteMessage(ctx, chat.ID, msgID) // keep the chat clean, like commands
	a := action{kind: actUnban, arg: ip}
	extra, refusal := d.askable(ctx, a, userID, chat.Type)
	if refusal != "" {
		d.sendNotice(ctx, chat, esc(refusal))
		return
	}
	nonce, expires := d.pending.add(a, userID, "bans", time.Now())
	text, kb := d.confirmView(a, nonce, extra)
	if err := d.ui.EditMessage(ctx, chat.ID, id, text, kb); err != nil && !errors.Is(err, errNotModified) {
		log.Printf("unban confirmation: %v", err)
		return
	}
	d.noteInteraction(chat, id, "bans", expires.Unix())
}

// commandPath maps a typed command to its view.
func commandPath(cmd, arg string) string {
	switch cmd {
	case "/status", "/top", "/docker", "/updates", "/backup", "/bans", "/help":
		return strings.TrimPrefix(cmd, "/")
	case "/services":
		return "svc"
	case "/stats":
		spec, _ := findRange(arg)
		return "stats:" + spec.Name
	}
	return "help"
}

func (d *daemon) handleCallback(ctx context.Context, cq *CallbackQuery) {
	if cq.Message == nil || cq.Message.Chat.ID != d.cfg.ChatID {
		chatID := cq.From.ID // inline-mode buttons have no message
		if cq.Message != nil {
			chatID = cq.Message.Chat.ID
		}
		d.logForeign(chatID, "ignoring buttons from user %d outside the configured chat", cq.From.ID)
		d.answer(ctx, cq, "Not allowed", true)
		return
	}
	if !d.mayUse(cq.Message.Chat, cq.From.ID) {
		d.answer(ctx, cq, "⊘ Only admins of this server can use the bot here.", true)
		return
	}
	kind, arg, _ := strings.Cut(cq.Data, ":")
	switch kind {
	case "v":
		d.navigate(ctx, cq, arg)
	case "a":
		a, ok := actionFromCallback(arg)
		if !ok {
			d.answer(ctx, cq, "Unknown action", true)
			return
		}
		d.requestAction(ctx, cq, a)
	case "ok", "no":
		d.resolveAction(ctx, cq, kind == "ok", arg)
	case "x":
		if !d.canSeeLogs(cq.Message.Chat, cq.From.ID) { // dismissing alerts in a group is for admins
			d.answer(ctx, cq, "⊘ Only admins can close messages here.", true)
			return
		}
		d.closeMessage(ctx, cq)
	default:
		d.answer(ctx, cq, "This button is outdated. Send /start for a fresh panel.", true)
	}
}

// parseCommand splits "/logs@my_bot nginx 50" into "/logs", "my_bot" and
// the arguments.
func parseCommand(text string) (cmd, target string, args []string) {
	fields := strings.Fields(text)
	if len(fields) == 0 || !strings.HasPrefix(fields[0], "/") {
		return "", "", nil
	}
	cmd = fields[0]
	if i := strings.IndexByte(cmd, '@'); i >= 0 {
		cmd, target = cmd[:i], cmd[i+1:]
	}
	return strings.ToLower(cmd), target, fields[1:]
}

// serviceName turns "nginx" into "nginx.service"; other unit types stay as
// given (and are refused by the restart action), "" stays "".
func serviceName(s string) string {
	if s != "" && !strings.Contains(s, ".") {
		return s + ".service"
	}
	return s
}

// canSeeLogs: logs, "last lines" and closing messages are for admins in
// groups; the private chat belongs to its owner.
func (d *daemon) canSeeLogs(chat Chat, userID int64) bool {
	return chat.Type == "private" || d.cfg.isAdmin(userID, chat.Type)
}
