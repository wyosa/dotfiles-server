package main

import (
	"context"
	"errors"
	"fmt"
	"log"
	"math"
	"time"
)

// Message lifecycle:
//   - panel:  one per chat, opened by /start; buttons edit it in place; after
//     MESSAGE_TTL without taps it resets itself to the menu.
//   - temp:   a view opened by a typed command (or the chart widget); deleted
//     MESSAGE_TTL after its last tap.
//   - result: an action result with a countdown line, deleted at zero.
//   - alert:  pushed by the daemon, kept (ALERT_TTL=0) with a Dismiss button.

const (
	countdownEvery = 10 * time.Second
	widgetsOffFor  = 6 * time.Hour
	keptFor        = 48 * time.Hour // bots can't delete older messages anyway
	maxAlertUnits  = 3800           // split alert batches below Telegram's 4096
)

func closeKeyboard(label string) *InlineKeyboard {
	return keyboard([]InlineButton{button(label, "x")})
}

func (d *daemon) deadline(ttl time.Duration) int64 {
	if ttl <= 0 {
		return 0
	}
	return time.Now().Add(ttl).Unix()
}

func (d *daemon) answer(ctx context.Context, cq *CallbackQuery, text string, alert bool) {
	if err := d.ui.AnswerCallback(ctx, cq.ID, text, alert); err != nil {
		log.Printf("answerCallbackQuery: %v", err)
	}
}

// isFinal: Telegram refused for good (400/403: gone, too old, not allowed).
// Anything else (5xx, network) is worth another try.
func isFinal(err error) bool {
	var apiErr *APIError
	return errors.As(err, &apiErr) && (apiErr.Code == 400 || apiErr.Code == 403)
}

func (d *daemon) deleteQuietly(ctx context.Context, chat, id int64) {
	if err := d.ui.DeleteMessage(ctx, chat, id); err != nil && !isFinal(err) {
		log.Printf("deleteMessage: %v", err)
	}
}

// viewer is who looks at a view: the chat and the user who tapped or typed.
type viewer struct {
	chat Chat
	user int64
}

// openPanel replaces the chat's control panel with a fresh main menu.
func (d *daemon) openPanel(ctx context.Context, v viewer) {
	if old, ok := d.store.panel(v.chat.ID); ok {
		d.deleteQuietly(ctx, v.chat.ID, old.ID) // fails for panels older than 48 h: they just stay
		d.store.clearPanel(v.chat.ID, old.ID)
	}
	text, kb, _ := d.render(ctx, rootPath, rootPath, v)
	m, err := d.ui.Send(ctx, v.chat.ID, text, kb)
	if err != nil {
		log.Printf("open panel: %v", err)
		return
	}
	d.store.setPanel(v.chat.ID, panelState{ID: m.MessageID, Path: rootPath, ChatType: v.chat.Type})
}

// openTemp opens path as a window: a temporary message rooted at path.
func (d *daemon) openTemp(ctx context.Context, v viewer, path string) {
	text, kb, ok := d.render(ctx, path, path, v)
	if !ok {
		path = "help"
		text, kb, _ = d.render(ctx, path, path, v)
	}
	d.sendTemp(ctx, v.chat, path, path, text, kb, 0)
}

// sendTemp sends a temporary message showing path inside a window rooted at
// root; path and root are "" for standalone confirmations and notices. It
// lives MESSAGE_TTL, and at least until minDeadline (an open confirmation).
func (d *daemon) sendTemp(ctx context.Context, chat Chat, path, root, text string, kb *InlineKeyboard, minDeadline int64) {
	m, err := d.ui.Send(ctx, chat.ID, text, kb)
	if err != nil {
		log.Printf("send: %v", err)
		return
	}
	d.store.track(tracked{Chat: chat.ID, ID: m.MessageID, Kind: kindTemp, Path: path, Root: root, Deadline: d.lifetime(minDeadline)})
}

// lifetime is the deadline after a tap: MESSAGE_TTL from now, but never
// before minDeadline (0 with MESSAGE_TTL=0: keep).
func (d *daemon) lifetime(minDeadline int64) int64 {
	dl := d.deadline(d.cfg.MessageTTL)
	if dl != 0 && dl < minDeadline {
		dl = minDeadline
	}
	return dl
}

// window describes the message a button belongs to.
type window struct {
	path, root string
	standalone bool // a typed confirmation or notice: closing deletes it
}

func (d *daemon) windowOf(chat, id int64) window {
	if p, ok := d.store.panel(chat); ok && p.ID == id {
		return window{path: p.Path, root: rootPath}
	}
	if t, ok := d.store.get(chat, id); ok && t.Kind == kindTemp {
		root := t.Root
		if root == "" {
			root = t.Path // state written before roots existed
		}
		return window{path: t.Path, root: root, standalone: t.Path == "" && t.Root == ""}
	}
	return window{root: rootPath} // unknown, e.g. a panel older than 48 h
}

// messagePath returns the view a panel or temp message shows ("" if unknown).
func (d *daemon) messagePath(chat, id int64) string {
	return d.windowOf(chat, id).path
}

// noteInteraction records that a message now shows path and extends its
// life (at least until minDeadline, e.g. while a confirmation is open).
func (d *daemon) noteInteraction(chat Chat, id int64, path string, minDeadline int64) {
	if p, ok := d.store.panel(chat.ID); ok && p.ID == id {
		// After MESSAGE_TTL without taps the panel goes back to a fresh menu.
		p.Path, p.ChatType, p.Reset = path, chat.Type, d.lifetime(minDeadline)
		p.Version++
		d.store.setPanel(chat.ID, p)
		return
	}
	if t, ok := d.store.get(chat.ID, id); ok && t.Kind == kindTemp {
		d.store.touch(chat.ID, id, d.lifetime(minDeadline), path)
	}
}

// showIn renders path into an existing message (navigation).
func (d *daemon) showIn(ctx context.Context, v viewer, id int64, path string) error {
	text, kb, ok := d.render(ctx, path, d.windowOf(v.chat.ID, id).root, v)
	if !ok {
		return errUnknownView
	}
	err := d.ui.EditMessage(ctx, v.chat.ID, id, text, kb)
	if err == nil || errors.Is(err, errNotModified) {
		d.noteInteraction(v.chat, id, path, 0)
	}
	return err
}

var errUnknownView = errors.New("unknown view")

// navigate handles a "v:<path>" button. Slow views are answered first so
// the client doesn't show an error while they load.
func (d *daemon) navigate(ctx context.Context, cq *CallbackQuery, path string) {
	v := viewer{chat: cq.Message.Chat, user: cq.From.ID}
	rt, known := routeFor(path)
	if known && rt.adminOnly && !d.canSeeLogs(v.chat, v.user) {
		d.answer(ctx, cq, "⊘ Only admins can read logs here.", true)
		return
	}
	answered := known && rt.slow
	if answered {
		d.answer(ctx, cq, "", false)
	}
	err := d.showIn(ctx, v, cq.Message.MessageID, path)
	if answered {
		if err != nil && !errors.Is(err, errNotModified) {
			log.Printf("navigate %s: %v", path, err)
		}
		return
	}
	switch {
	case err == nil:
		d.answer(ctx, cq, "", false)
	case errors.Is(err, errNotModified):
		d.answer(ctx, cq, "Up to date", false)
	case errors.Is(err, errUnknownView):
		d.answer(ctx, cq, "This button is outdated. Send /start for a fresh panel.", true)
	default:
		log.Printf("navigate %s: %v", path, err)
		d.answer(ctx, cq, "▲ Could not update the message: "+shortErr(err), true)
	}
}

// closeMessage handles ✕ Close / Dismiss.
func (d *daemon) closeMessage(ctx context.Context, cq *CallbackQuery) {
	chat, id := cq.Message.Chat.ID, cq.Message.MessageID
	err := d.ui.DeleteMessage(ctx, chat, id)
	switch {
	case err == nil, isAPIError(err, 400, "not found"):
		d.store.untrack(chat, id)
		d.answer(ctx, cq, "", false)
	case isAPIError(err, 400, "can't be deleted"):
		d.answer(ctx, cq, "Telegram doesn't let bots delete messages older than 48 hours.", true)
	default:
		d.answer(ctx, cq, "▲ Could not close it: "+shortErr(err), true)
	}
}

// ── Results and alerts ─────────────────────────────────────

// countdownLine renders "closes in 1:50  ▰▰▰▰▰▰▰▰▰▱".
func countdownLine(remaining, total time.Duration) string {
	if remaining < 0 {
		remaining = 0
	}
	if total <= 0 {
		total = time.Second
	}
	secs := int(math.Round(remaining.Seconds()/10)) * 10
	return fmt.Sprintf("closes in %d:%02d  %s", secs/60, secs%60, bar(remaining.Seconds()/total.Seconds()*100, 10, "▰", "▱"))
}

func withCountdown(body string, remaining, total time.Duration) string {
	return body + "\n\n<i>" + countdownLine(remaining, total) + "</i>"
}

// result is an action outcome: "✓ <b>nginx.service</b> restarted" and a
// detail line; extra (e.g. a <pre> with logs) goes below.
type result struct {
	head, detail, extra string
}

func (d *daemon) resultText(r result) string {
	text := r.head
	if r.detail != "" {
		text += "\n" + r.detail
	}
	if r.extra != "" {
		text += "\n" + r.extra
	}
	return text
}

// postResult sends an action result as a separate message that counts down
// and deletes itself after MESSAGE_TTL.
func (d *daemon) postResult(ctx context.Context, r result) {
	body := d.resultText(r)
	ttl := d.cfg.MessageTTL
	text := body
	if ttl > 0 {
		text = withCountdown(body, ttl, ttl)
	}
	m, err := d.tg.Send(ctx, d.cfg.ChatID, text, closeKeyboard("✕ Close"))
	if err != nil {
		log.Printf("send result: %v", err)
		return
	}
	if ttl > 0 {
		d.store.track(tracked{Chat: d.cfg.ChatID, ID: m.MessageID, Kind: kindResult, Body: body,
			Deadline: time.Now().Add(ttl).Unix(), Total: int64(ttl / time.Second)})
	}
}

// postAlert pushes alert items ("headline\ndetails") with a Dismiss button;
// they are deleted only when ALERT_TTL is set. Large batches are split so
// nothing is cut off.
func (d *daemon) postAlert(ctx context.Context, items ...string) error {
	for _, chunk := range chunkAlerts(items, maxAlertUnits) {
		m, err := d.tg.Send(ctx, d.cfg.ChatID, alertText(chunk...), closeKeyboard("✕ Dismiss"))
		if err != nil {
			return err
		}
		if d.cfg.AlertTTL > 0 {
			d.store.track(tracked{Chat: d.cfg.ChatID, ID: m.MessageID, Kind: kindAlert, Deadline: d.deadline(d.cfg.AlertTTL)})
		}
	}
	return nil
}

// chunkAlerts groups items into messages of at most limit UTF-16 units.
func chunkAlerts(items []string, limit int) [][]string {
	var chunks [][]string
	var cur []string
	size := 0
	for _, it := range items {
		n := utf16Len(it) + 2
		if len(cur) > 0 && size+n > limit {
			chunks = append(chunks, cur)
			cur, size = nil, 0
		}
		cur = append(cur, it)
		size += n
	}
	if len(cur) > 0 {
		chunks = append(chunks, cur)
	}
	return chunks
}

// ── Scheduler ──────────────────────────────────────────────

// ttlLoop deletes expired messages, redraws countdowns and resets idle
// panels. Errors never stop it; after a 429 it pauses for retry_after.
func (d *daemon) ttlLoop(ctx context.Context) {
	ticker := time.NewTicker(time.Second)
	defer ticker.Stop()
	var pauseUntil time.Time
	for {
		now := time.Now()
		if now.After(pauseUntil) {
			pauseUntil = d.ttlTick(ctx, now)
		}
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}

// rateLimit returns the end of a 429 pause, or zero time.
func rateLimit(err error, now time.Time) time.Time {
	var apiErr *APIError
	if errors.As(err, &apiErr) && apiErr.Code == 429 {
		wait := apiErr.RetryAfter
		if wait < 1 {
			wait = 1
		}
		return now.Add(time.Duration(wait) * time.Second)
	}
	return time.Time{}
}

func (d *daemon) ttlTick(ctx context.Context, now time.Time) time.Time {
	d.store.importSpool(d.cfg.StateDir)
	d.store.prune(now, keptFor)

	for _, t := range d.store.due(now) {
		err := d.tg.DeleteMessage(ctx, t.Chat, t.ID)
		if until := rateLimit(err, now); !until.IsZero() {
			return until
		}
		if err != nil && !isFinal(err) {
			continue // network or server trouble: try again next tick
		}
		d.store.untrack(t.Chat, t.ID) // deleted, or Telegram refuses for good (too old / gone)
	}

	for chat, p := range d.store.panelsToReset(now) {
		// Re-check right before the edit: a tap may have just moved it.
		if cur, ok := d.store.panel(chat); !ok || cur.ID != p.ID || cur.Version != p.Version {
			continue
		}
		v := viewer{chat: Chat{ID: chat, Type: p.ChatType}}
		text, kb, _ := d.render(ctx, rootPath, rootPath, v)
		err := d.tg.EditMessageOnce(ctx, chat, p.ID, text, kb)
		if until := rateLimit(err, now); !until.IsZero() {
			return until
		}
		switch {
		case err == nil, errors.Is(err, errNotModified):
		case isAPIError(err, 400, "not found"):
			d.store.clearPanel(chat, p.ID)
			continue
		case !isFinal(err):
			continue // 5xx or network: retry next tick
		}
		cur, ok := d.store.panel(chat)
		if !ok || cur.ID != p.ID {
			continue
		}
		if cur.Version != p.Version {
			// A tap landed during the reset edit: show its view again.
			_ = d.showIn(ctx, viewer{chat: v.chat}, cur.ID, cur.Path)
			continue
		}
		cur.Path, cur.Reset = rootPath, 0
		d.store.setPanel(chat, cur)
	}

	for _, t := range d.store.countdowns(now, countdownEvery) {
		remaining := time.Until(time.Unix(t.Deadline, 0))
		err := d.tg.EditMessageOnce(ctx, t.Chat, t.ID, withCountdown(t.Body, remaining, time.Duration(t.Total)*time.Second), closeKeyboard("✕ Close"))
		if until := rateLimit(err, now); !until.IsZero() {
			return until // countdowns are low priority: skip the rest
		}
	}
	return time.Time{}
}

// ── Widgets ────────────────────────────────────────────────

func (d *daemon) widgetsAvailable() bool {
	return !d.store.widgetsOff(time.Now())
}

// sendChart sends the interactive chart as a temporary message. If Telegram
// refuses widgets, that is remembered for widgetsOffFor and the view falls
// back to text charts.
func (d *daemon) sendChart(ctx context.Context, cq *CallbackQuery, rng string) {
	chat := cq.Message.Chat
	v := viewer{chat: chat, user: cq.From.ID}
	if chat.Type != "private" {
		d.answer(ctx, cq, "Interactive charts work only in a private chat with the bot.", true)
		return
	}
	spec, _ := findRange(rng)
	if !d.widgetsAvailable() {
		d.answer(ctx, cq, "Interactive charts are not available right now; showing text charts.", true)
		_ = d.showIn(ctx, v, cq.Message.MessageID, "stats:"+spec.Name)
		return
	}
	s := loadSeries(d.cfg.MetricsDir, spec, time.Now())
	m, err := d.ui.SendWidget(ctx, map[string]interface{}{
		"chat_id":       chat.ID,
		"html":          widgetHTML,
		"width":         widgetWidth,
		"height":        widgetHeight,
		"chat_data":     encodePayload(d.cfg.ServerName, s),
		"caption":       statsCaption(s),
		"parse_mode":    "HTML",
		"allow_queries": true,
		"reply_markup":  closeKeyboard("✕ Close"),
	})
	if err != nil {
		var apiErr *APIError
		if errors.As(err, &apiErr) && apiErr.Code >= 400 && apiErr.Code < 500 && apiErr.Code != 429 {
			d.store.setWidgetsOff(time.Now().Add(widgetsOffFor))
			log.Printf("sendWidget: %v (widgets off for %s)", err, widgetsOffFor)
			d.answer(ctx, cq, "Telegram doesn't allow chart widgets for this bot yet. Text charts it is.", true)
			_ = d.showIn(ctx, v, cq.Message.MessageID, "stats:"+spec.Name)
			return
		}
		d.answer(ctx, cq, "▲ "+shortErr(err), true)
		return
	}
	d.store.track(tracked{Chat: chat.ID, ID: m.MessageID, Kind: kindTemp, Deadline: d.deadline(d.cfg.MessageTTL)})
	d.answer(ctx, cq, "", false)
	d.noteInteraction(chat, cq.Message.MessageID, "stats:"+spec.Name, 0)
}
