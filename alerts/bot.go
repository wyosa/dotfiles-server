package main

import (
	"context"
	"errors"
	"fmt"
	"log"
	"runtime/debug"
	"strings"
	"time"
)

const (
	pollTimeout   = 50 // seconds, getUpdates long polling
	commandMaxAge = 10 * time.Minute
	maxHandlers   = 4 // updates handled concurrently
)

// allowed_updates is sticky on Telegram's side; `chats` sends the same list.
var allowedUpdates = []string{"message", "edited_message", "channel_post", "callback_query", "widget_query", "my_chat_member"}

var botCommands = []BotCommand{
	{Command: "menu", Description: "Main menu"},
	{Command: "status", Description: "Server status"},
	{Command: "stats", Description: "Graphs: /stats 1h | 24h | 7d"},
	{Command: "top", Description: "Top processes by CPU and memory"},
	{Command: "docker", Description: "Docker containers"},
	{Command: "services", Description: "Services and failed units"},
	{Command: "logs", Description: "Unit logs: /logs nginx 50"},
	{Command: "updates", Description: "Pending package updates"},
	{Command: "backup", Description: "Backup snapshots"},
	{Command: "bans", Description: "Fail2ban SSH bans"},
	{Command: "unban", Description: "Unban an IP: /unban 1.2.3.4"},
	{Command: "restart", Description: "Restart a unit: /restart nginx"},
	{Command: "reboot", Description: "Reboot the server"},
	{Command: "help", Description: "List commands"},
}

// sections reachable from menu buttons ("m:<section>[:arg]")
var menuSections = map[string]bool{
	"menu": true, "status": true, "stats": true, "top": true, "docker": true,
	"services": true, "updates": true, "backup": true, "bans": true, "help": true,
}

// request is who asked: the chat (always TG_CHAT_ID) and the sender.
type request struct {
	chat   Chat
	userID int64
}

func (d *daemon) reply(ctx context.Context, body string, kb *InlineKeyboard) {
	if _, err := d.tg.Send(ctx, d.cfg.ChatID, formatMessage(d.cfg.ServerName, body), kb); err != nil {
		log.Printf("send: %v", err)
	}
}

func (d *daemon) edit(ctx context.Context, messageID int64, body string) {
	if err := d.tg.EditMessage(ctx, d.cfg.ChatID, messageID, formatMessage(d.cfg.ServerName, body), nil); err != nil {
		log.Printf("edit: %v", err)
	}
}

func (d *daemon) answer(ctx context.Context, cq *CallbackQuery, text string, alert bool) {
	if err := d.tg.AnswerCallback(ctx, cq.ID, text, alert); err != nil {
		log.Printf("answerCallbackQuery: %v", err)
	}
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

// pollCommands answers bot commands, buttons and widget queries from the
// configured chat only.
func (d *daemon) pollCommands(ctx context.Context) {
	sem := make(chan struct{}, maxHandlers)
	var offset int64
	backoff := time.Second
	commandsSet := false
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
			if u.WidgetQuery != nil { // must be answered within 15 s: don't queue
				d.goTask(func() { d.handleUpdate(ctx, u) })
				continue
			}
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
		d.handleMessage(ctx, u.Message)
	case u.CallbackQuery != nil:
		d.handleCallback(ctx, u.CallbackQuery)
	case u.WidgetQuery != nil:
		d.handleWidgetQuery(ctx, u.WidgetQuery)
	}
}

func (d *daemon) handleMessage(ctx context.Context, m *Message) {
	if m.Chat.ID != d.cfg.ChatID {
		log.Printf("ignoring message from chat %d (%s %s)", m.Chat.ID, m.Chat.Type, m.Chat.displayName())
		return
	}
	cmd, args := parseCommand(m.Text)
	if cmd == "" {
		return
	}
	if m.Date > 0 && time.Since(time.Unix(m.Date, 0)) > commandMaxAge {
		log.Printf("ignoring stale command %s", cmd)
		return
	}
	r := request{chat: m.Chat}
	if m.From != nil {
		r.userID = m.From.ID
	}
	d.command(ctx, r, cmd, args)
}

func (d *daemon) handleCallback(ctx context.Context, cq *CallbackQuery) {
	if cq.Message == nil || cq.Message.Chat.ID != d.cfg.ChatID {
		log.Printf("ignoring button from user %d outside the configured chat", cq.From.ID)
		d.answer(ctx, cq, "Not allowed", true)
		return
	}
	r := request{chat: cq.Message.Chat, userID: cq.From.ID}
	kind, arg, _ := strings.Cut(cq.Data, ":")
	switch kind {
	case "m":
		section, sectionArg, _ := strings.Cut(arg, ":")
		if !menuSections[section] {
			d.answer(ctx, cq, "Unknown button", false)
			return
		}
		d.answer(ctx, cq, "", false)
		var args []string
		if sectionArg != "" {
			args = []string{sectionArg}
		}
		d.command(ctx, r, "/"+section, args)
	case "ok", "no":
		d.resolveAction(ctx, cq, kind == "ok", arg)
	default:
		a, ok := actionFromCallback(cq.Data)
		if !ok {
			d.answer(ctx, cq, "Unknown button", false)
			return
		}
		if notice := d.askAction(ctx, r, a); notice != "" {
			d.answer(ctx, cq, notice, true)
			return
		}
		d.answer(ctx, cq, "", false)
	}
}

// parseCommand splits "/logs@my_bot nginx 50" into "/logs" and its arguments.
func parseCommand(text string) (string, []string) {
	fields := strings.Fields(text)
	if len(fields) == 0 || !strings.HasPrefix(fields[0], "/") {
		return "", nil
	}
	cmd := fields[0]
	if i := strings.IndexByte(cmd, '@'); i >= 0 {
		cmd = cmd[:i]
	}
	return strings.ToLower(cmd), fields[1:]
}

func (d *daemon) command(ctx context.Context, r request, cmd string, args []string) {
	arg := ""
	if len(args) > 0 {
		arg = args[0]
	}
	view := func(body string, kb *InlineKeyboard) { d.reply(ctx, body, kb) }
	ask := func(a action) {
		if notice := d.askAction(ctx, r, a); notice != "" {
			d.reply(ctx, esc(notice), nil)
		}
	}
	switch cmd {
	case "/start", "/menu":
		d.reply(ctx, d.menuText(), d.menuKeyboard())
	case "/help":
		d.reply(ctx, helpText(), nil)
	case "/status":
		d.reply(ctx, renderStatus(collectStatus(ctx), htmlFmt, d.cfg.DiskPercent), keyboard([]InlineButton{button("📈 Graphs", "m:stats")}))
	case "/stats":
		d.sendStats(ctx, r.chat, arg)
	case "/top":
		d.reply(ctx, topView(ctx), nil)
	case "/docker":
		view(d.dockerView(ctx))
	case "/services":
		view(d.servicesView(ctx))
	case "/logs":
		d.reply(ctx, logsView(ctx, args), nil)
	case "/updates":
		view(d.updatesView(ctx))
	case "/backup":
		view(d.backupView(ctx))
	case "/bans":
		view(d.bansView(ctx))
	case "/unban":
		if arg == "" {
			d.reply(ctx, "Usage: <code>/unban 1.2.3.4</code>", nil)
			return
		}
		ask(action{kind: actUnban, arg: arg})
	case "/restart":
		if arg == "" {
			d.reply(ctx, "Usage: <code>/restart nginx</code>", nil)
			return
		}
		ask(action{kind: actRestartUnit, arg: arg})
	case "/reboot":
		ask(action{kind: actReboot})
	default:
		d.reply(ctx, "Unknown command <code>"+esc(cmd)+"</code>\n\n"+helpText(), nil)
	}
}

func helpText() string {
	lines := []string{"<b>Commands</b>"}
	for _, c := range botCommands {
		lines = append(lines, "/"+c.Command+" — "+esc(c.Description))
	}
	return strings.Join(lines, "\n")
}
