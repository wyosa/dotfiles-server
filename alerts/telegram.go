package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/url"
	"strings"
	"time"
)

const maxSendRetries = 3

// Telegram is a minimal Bot API client.
type Telegram struct {
	apiURL     string
	token      string
	client     *http.Client
	retryDelay time.Duration                                    // first backoff step
	maxWait    time.Duration                                    // 0: honor any retry_after; else give up beyond it
	wait       func(ctx context.Context, d time.Duration) error // replaced in tests
}

// handlerMaxWait caps 429 waits inside update handlers.
const handlerMaxWait = 5 * time.Second

func newTelegram(cfg *Config) *Telegram {
	return &Telegram{
		apiURL:     cfg.APIURL,
		token:      cfg.Token,
		client:     &http.Client{Timeout: 75 * time.Second}, // > getUpdates long-poll timeout
		retryDelay: time.Second,
		wait:       sleepCtx,
	}
}

func sleepCtx(ctx context.Context, d time.Duration) error {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-t.C:
		return nil
	}
}

// APIError is an error response from the Bot API.
type APIError struct {
	Code        int
	Description string
	RetryAfter  int // seconds, set for 429
}

func (e *APIError) Error() string {
	if e.Description == "" {
		return fmt.Sprintf("telegram API error %d", e.Code)
	}
	return fmt.Sprintf("telegram API error %d: %s", e.Code, e.Description)
}

func isAPIError(err error, code int, contains string) bool {
	var apiErr *APIError
	return errors.As(err, &apiErr) && apiErr.Code == code && strings.Contains(apiErr.Description, contains)
}

type apiResponse struct {
	OK          bool            `json:"ok"`
	Result      json.RawMessage `json:"result"`
	ErrorCode   int             `json:"error_code"`
	Description string          `json:"description"`
	Parameters  struct {
		RetryAfter int `json:"retry_after"`
	} `json:"parameters"`
}

type User struct {
	ID        int64  `json:"id"`
	FirstName string `json:"first_name"`
	Username  string `json:"username"`
}

type Chat struct {
	ID        int64  `json:"id"`
	Type      string `json:"type"`
	Title     string `json:"title"`
	Username  string `json:"username"`
	FirstName string `json:"first_name"`
	LastName  string `json:"last_name"`
}

func (c Chat) displayName() string {
	switch {
	case c.Title != "":
		return c.Title
	case c.Username != "":
		return "@" + c.Username
	default:
		return strings.TrimSpace(c.FirstName + " " + c.LastName)
	}
}

type Message struct {
	MessageID int64  `json:"message_id"`
	Date      int64  `json:"date"`
	Chat      Chat   `json:"chat"`
	From      *User  `json:"from"`
	Text      string `json:"text"`
}

type ChatMemberUpdated struct {
	Chat          Chat       `json:"chat"`
	NewChatMember ChatMember `json:"new_chat_member"`
}

type ChatMember struct {
	Status string `json:"status"` // member, administrator, left, kicked…
}

type CallbackQuery struct {
	ID      string   `json:"id"`
	From    User     `json:"from"`
	Message *Message `json:"message"`
	Data    string   `json:"data"`
}

// WidgetQuery is sent when a widget calls TelegramWidget.request(data).
type WidgetQuery struct {
	ID        string `json:"id"`
	From      User   `json:"from"`
	Chat      *Chat  `json:"chat"`
	MessageID int64  `json:"message_id"`
	ChatType  string `json:"chat_type"`
	Data      string `json:"data"`
}

type Update struct {
	backlog bool // fetched in the first batch after a start

	UpdateID      int64              `json:"update_id"`
	Message       *Message           `json:"message"`
	EditedMessage *Message           `json:"edited_message"`
	ChannelPost   *Message           `json:"channel_post"`
	MyChatMember  *ChatMemberUpdated `json:"my_chat_member"`
	CallbackQuery *CallbackQuery     `json:"callback_query"`
	WidgetQuery   *WidgetQuery       `json:"widget_query"`
}

type BotCommand struct {
	Command     string `json:"command"`
	Description string `json:"description"`
}

type InlineButton struct {
	Text         string `json:"text"`
	CallbackData string `json:"callback_data"`
}

type InlineKeyboard struct {
	InlineKeyboard [][]InlineButton `json:"inline_keyboard"`
}

func button(text, data string) InlineButton { return InlineButton{Text: text, CallbackData: data} }

// keyboard builds a keyboard from rows; it returns nil when there are no buttons.
func keyboard(rows ...[]InlineButton) *InlineKeyboard {
	var kb InlineKeyboard
	for _, r := range rows {
		if len(r) > 0 {
			kb.InlineKeyboard = append(kb.InlineKeyboard, r)
		}
	}
	if len(kb.InlineKeyboard) == 0 {
		return nil
	}
	return &kb
}

// chunkButtons splits buttons into rows of n.
func chunkButtons(buttons []InlineButton, n int) [][]InlineButton {
	var rows [][]InlineButton
	for len(buttons) > n {
		rows = append(rows, buttons[:n])
		buttons = buttons[n:]
	}
	if len(buttons) > 0 {
		rows = append(rows, buttons)
	}
	return rows
}

// call performs a Bot API request. Errors never contain the token.
func (t *Telegram) call(ctx context.Context, method string, params, result interface{}) error {
	body, err := json.Marshal(params)
	if err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, t.apiURL+"/bot"+t.token+"/"+method, bytes.NewReader(body))
	if err != nil {
		return fmt.Errorf("%s: invalid TG_API_URL", method)
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := t.client.Do(req)
	if err != nil {
		var ue *url.Error
		if errors.As(err, &ue) {
			err = ue.Err // url.Error includes the URL, and the URL includes the token
		}
		return fmt.Errorf("%s: %w", method, err)
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(io.LimitReader(resp.Body, 8<<20))
	if err != nil {
		return fmt.Errorf("%s: %w", method, err)
	}
	var r apiResponse
	if err := json.Unmarshal(data, &r); err != nil {
		return &APIError{Code: resp.StatusCode, Description: "unexpected response: " + resp.Status}
	}
	if !r.OK {
		code := r.ErrorCode
		if code == 0 {
			code = resp.StatusCode
		}
		return &APIError{Code: code, Description: r.Description, RetryAfter: r.Parameters.RetryAfter}
	}
	if result != nil {
		if err := json.Unmarshal(r.Result, result); err != nil {
			return fmt.Errorf("%s: decode result: %w", method, err)
		}
	}
	return nil
}

// callRetry retries network errors, 5xx and 429 (honoring retry_after).
func (t *Telegram) callRetry(ctx context.Context, method string, params map[string]interface{}, result interface{}) error {
	for attempt := 0; ; attempt++ {
		err := t.call(ctx, method, params, result)
		if err == nil || attempt >= maxSendRetries || ctx.Err() != nil {
			return err
		}
		delay, ok := t.retryDelayFor(err, attempt)
		if !ok {
			return err
		}
		if t.wait(ctx, delay) != nil {
			return err
		}
	}
}

func (t *Telegram) retryDelayFor(err error, attempt int) (time.Duration, bool) {
	var apiErr *APIError
	if errors.As(err, &apiErr) {
		switch {
		case apiErr.Code == 429:
			s := apiErr.RetryAfter
			if s < 1 {
				s = 1
			}
			wait := time.Duration(s) * time.Second
			if t.maxWait > 0 && wait > t.maxWait {
				return 0, false
			}
			return wait, true
		case apiErr.Code < 500:
			return 0, false
		}
	}
	return t.retryDelay << uint(attempt), true
}

// callText sends HTML text (sendMessage, editMessageText). If Telegram rejects
// the markup, the text is resent without formatting.
func (t *Telegram) callText(ctx context.Context, method string, params map[string]interface{}, text string, result interface{}, retry bool) error {
	do := t.callRetry
	if !retry {
		do = func(ctx context.Context, method string, params map[string]interface{}, result interface{}) error {
			return t.call(ctx, method, params, result)
		}
	}
	params["text"] = truncateMessage(text, telegramMaxLen)
	params["parse_mode"] = "HTML"
	params["disable_web_page_preview"] = true
	err := do(ctx, method, params, result)
	if isAPIError(err, 400, "can't parse entities") {
		delete(params, "parse_mode")
		params["text"] = truncateMessage(htmlToPlain(text), telegramMaxLen)
		err = do(ctx, method, params, result)
	}
	return err
}

// Send sends an HTML message with an optional inline keyboard.
func (t *Telegram) Send(ctx context.Context, chatID int64, text string, kb *InlineKeyboard) (Message, error) {
	params := map[string]interface{}{"chat_id": chatID}
	if kb != nil {
		params["reply_markup"] = kb
	}
	var m Message
	err := t.callText(ctx, "sendMessage", params, text, &m, true)
	return m, err
}

// errNotModified: the edit would not change the message.
var errNotModified = errors.New("message is not modified")

// EditMessage replaces a message's text and keyboard (nil kb removes it).
func (t *Telegram) EditMessage(ctx context.Context, chatID, messageID int64, text string, kb *InlineKeyboard) error {
	return t.editMessage(ctx, chatID, messageID, text, kb, true)
}

// EditMessageOnce is EditMessage without retries, for low-priority updates
// such as countdowns: a failed tick is simply skipped.
func (t *Telegram) EditMessageOnce(ctx context.Context, chatID, messageID int64, text string, kb *InlineKeyboard) error {
	return t.editMessage(ctx, chatID, messageID, text, kb, false)
}

func (t *Telegram) editMessage(ctx context.Context, chatID, messageID int64, text string, kb *InlineKeyboard, retry bool) error {
	params := map[string]interface{}{"chat_id": chatID, "message_id": messageID}
	if kb != nil {
		params["reply_markup"] = kb
	}
	err := t.callText(ctx, "editMessageText", params, text, nil, retry)
	if isAPIError(err, 400, "message is not modified") {
		return errNotModified
	}
	return err
}

// DeleteMessage makes one attempt; callers decide what to do on errors.
func (t *Telegram) DeleteMessage(ctx context.Context, chatID, messageID int64) error {
	return t.call(ctx, "deleteMessage", map[string]interface{}{"chat_id": chatID, "message_id": messageID}, nil)
}

func (t *Telegram) AnswerCallback(ctx context.Context, id, text string, alert bool) error {
	params := map[string]interface{}{"callback_query_id": id}
	if text != "" {
		params["text"] = text
		params["show_alert"] = alert
	}
	return t.callRetry(ctx, "answerCallbackQuery", params, nil)
}

func (t *Telegram) SendWidget(ctx context.Context, params map[string]interface{}) (Message, error) {
	var m Message
	err := t.callRetry(ctx, "sendWidget", params, &m)
	return m, err
}

func (t *Telegram) AnswerWidgetQuery(ctx context.Context, id, data string) error {
	return t.callRetry(ctx, "answerWidgetQuery", map[string]interface{}{"widget_query_id": id, "data": data}, nil)
}

func (t *Telegram) GetMe(ctx context.Context) (User, error) {
	var u User
	err := t.call(ctx, "getMe", map[string]interface{}{}, &u)
	return u, err
}

// GetUpdates long-polls for updates; offset 0 does not confirm anything.
// allowed_updates is sticky on Telegram's side, so callers pass it explicitly.
func (t *Telegram) GetUpdates(ctx context.Context, offset int64, timeout int, allowed []string) ([]Update, error) {
	params := map[string]interface{}{"timeout": timeout}
	if offset != 0 {
		params["offset"] = offset
	}
	if allowed != nil {
		params["allowed_updates"] = allowed
	}
	ctx, cancel := context.WithTimeout(ctx, time.Duration(timeout)*time.Second+20*time.Second)
	defer cancel()
	var raws []json.RawMessage
	if err := t.call(ctx, "getUpdates", params, &raws); err != nil {
		return nil, err
	}
	// Decode one by one: an update we can't parse is logged and skipped (its
	// id still advances the offset) instead of wedging the loop.
	updates := make([]Update, 0, len(raws))
	for _, raw := range raws {
		var u Update
		if err := json.Unmarshal(raw, &u); err != nil {
			var id struct {
				UpdateID int64 `json:"update_id"`
			}
			_ = json.Unmarshal(raw, &id)
			log.Printf("skipping update %d: %v", id.UpdateID, err)
			u = Update{UpdateID: id.UpdateID}
		}
		updates = append(updates, u)
	}
	return updates, nil
}

func (t *Telegram) LeaveChat(ctx context.Context, chatID int64) error {
	return t.call(ctx, "leaveChat", map[string]interface{}{"chat_id": chatID}, nil)
}

func (t *Telegram) SetMyCommands(ctx context.Context, cmds []BotCommand) error {
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	return t.call(ctx, "setMyCommands", map[string]interface{}{"commands": cmds}, nil)
}

// updatesWithText keeps the messages (also edited ones and channel posts)
// whose text contains code: the chat that sent a one-time setup code.
func updatesWithText(updates []Update, code string) []Update {
	var out []Update
	for _, u := range updates {
		for _, m := range []*Message{u.Message, u.EditedMessage, u.ChannelPost} {
			if m != nil && strings.Contains(m.Text, code) {
				out = append(out, Update{Message: m})
				break
			}
		}
	}
	return out
}

// uniqueChats lists the chats seen in updates, in order of appearance.
func uniqueChats(updates []Update) []Chat {
	seen := map[int64]bool{}
	var chats []Chat
	add := func(c Chat) {
		if c.ID == 0 || seen[c.ID] {
			return
		}
		seen[c.ID] = true
		chats = append(chats, c)
	}
	for _, u := range updates {
		for _, m := range []*Message{u.Message, u.EditedMessage, u.ChannelPost} {
			if m != nil {
				add(m.Chat)
			}
		}
		if u.MyChatMember != nil {
			add(u.MyChatMember.Chat)
		}
		if u.CallbackQuery != nil && u.CallbackQuery.Message != nil {
			add(u.CallbackQuery.Message.Chat)
		}
	}
	return chats
}
