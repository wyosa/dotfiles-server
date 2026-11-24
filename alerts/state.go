package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"strconv"
	"sync"
	"time"
)

// The bot's UI state lives in STATE_DIR/bot-state.json so panels, deletion
// deadlines and countdowns survive restarts and reboots.

const (
	stateFile = "bot-state.json"
	spoolDir  = "spool" // alerts sent by one-shot processes, picked up by the daemon

	kindTemp   = "temp"   // a view opened by a typed command
	kindResult = "result" // an action result with a countdown
	kindAlert  = "alert"  // a pushed alert (deleted only with ALERT_TTL)
)

// tracked is a bot message with a deletion deadline.
type tracked struct {
	Chat     int64  `json:"chat"`
	ID       int64  `json:"id"`
	Kind     string `json:"kind"`
	Path     string `json:"path,omitempty"`     // current view of a temp message
	Root     string `json:"root,omitempty"`     // its window root ("" = a standalone confirm/notice)
	Deadline int64  `json:"deadline,omitempty"` // unix seconds; 0 = keep
	Total    int64  `json:"total,omitempty"`    // countdown length, seconds
	Body     string `json:"body,omitempty"`     // result text without the countdown line
	Sent     int64  `json:"sent,omitempty"`     // unix seconds, to forget kept messages after 48 h

	lastTick int64 // last countdown edit (memory only)
}

// panelState is the persistent control panel of a chat.
type panelState struct {
	ID       int64  `json:"id"`
	Path     string `json:"path"`
	ChatType string `json:"chat_type"`
	Reset    int64  `json:"reset,omitempty"`   // unix seconds: go back to the menu
	Version  int64  `json:"version,omitempty"` // bumped by every tap (races with the reset)
	User     int64  `json:"user,omitempty"`    // who tapped last: a redraw shows them their view
}

// savedProblem is an active alert kept across restarts.
type savedProblem struct {
	Problem
	Misses int `json:"misses,omitempty"`
}

// alive tracks the daemon's heartbeat to explain downtime after a boot.
type alive struct {
	Boot string `json:"boot,omitempty"` // boot id of the last heartbeat
	Last int64  `json:"last,omitempty"` // last heartbeat (unix)
	Stop int64  `json:"stop,omitempty"` // clean stop (SIGTERM), 0 while running
}

// backupWatch is a running backup the daemon reports on (resumed on start).
type backupWatch struct {
	Since   int64  `json:"since"`
	Started bool   `json:"started"`
	T0      string `json:"t0"`
}

type botState struct {
	Panels   map[string]*panelState `json:"panels"`
	Messages []*tracked             `json:"messages"`

	Alerts        map[string]savedProblem `json:"alerts,omitempty"`         // active problems
	BootID        string                  `json:"boot_id,omitempty"`        // boot the alerts belong to
	PendingAlerts []string                `json:"pending_alerts,omitempty"` // alerts not sent yet (SSH logins, OOM kills)
	JournalCursor string                  `json:"journal_cursor,omitempty"`
	KernelCursor  string                  `json:"kernel_cursor,omitempty"`
	Alive         alive                   `json:"alive,omitempty"`
	BackupWatch   *backupWatch            `json:"backup_watch,omitempty"`
}

// store guards botState and writes it to disk after every change.
type store struct {
	mu      sync.Mutex
	path    string // empty: memory only
	st      botState
	saveErr string
}

func loadStore(dir string) *store {
	s := &store{st: botState{Panels: map[string]*panelState{}}}
	if dir == "" {
		return s
	}
	s.path = filepath.Join(dir, stateFile)
	data, err := os.ReadFile(s.path)
	if err != nil {
		if !errors.Is(err, os.ErrNotExist) {
			log.Printf("state: %v", err)
		}
		return s
	}
	if err := json.Unmarshal(data, &s.st); err != nil {
		log.Printf("state: %s is corrupt, starting fresh: %v", s.path, err)
		s.st = botState{}
	}
	if s.st.Panels == nil {
		s.st.Panels = map[string]*panelState{}
	}
	return s
}

func (s *store) saveLocked() {
	if s.path == "" {
		return
	}
	err := func() error {
		data, err := json.Marshal(s.st)
		if err != nil {
			return err
		}
		if err := os.MkdirAll(filepath.Dir(s.path), 0o755); err != nil {
			return err
		}
		tmp := s.path + ".tmp"
		if err := os.WriteFile(tmp, data, 0o600); err != nil {
			return err
		}
		return os.Rename(tmp, s.path)
	}()
	msg := ""
	if err != nil {
		msg = err.Error()
	}
	if msg != s.saveErr && msg != "" {
		log.Printf("state: save: %s", msg)
	}
	s.saveErr = msg
}

func chatKey(chat int64) string { return strconv.FormatInt(chat, 10) }

func (s *store) panel(chat int64) (panelState, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	p, ok := s.st.Panels[chatKey(chat)]
	if !ok {
		return panelState{}, false
	}
	return *p, true
}

func (s *store) setPanel(chat int64, p panelState) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.st.Panels[chatKey(chat)] = &p
	s.saveLocked()
}

// clearPanel forgets the panel if it is still message id.
func (s *store) clearPanel(chat, id int64) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if p, ok := s.st.Panels[chatKey(chat)]; ok && p.ID == id {
		delete(s.st.Panels, chatKey(chat))
		s.saveLocked()
	}
}

func (s *store) findLocked(chat, id int64) int {
	for i, t := range s.st.Messages {
		if t.Chat == chat && t.ID == id {
			return i
		}
	}
	return -1
}

func (s *store) track(t tracked) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if t.Sent == 0 {
		t.Sent = time.Now().Unix()
	}
	if i := s.findLocked(t.Chat, t.ID); i >= 0 {
		s.st.Messages[i] = &t
	} else {
		s.st.Messages = append(s.st.Messages, &t)
	}
	s.saveLocked()
}

func (s *store) get(chat, id int64) (tracked, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if i := s.findLocked(chat, id); i >= 0 {
		return *s.st.Messages[i], true
	}
	return tracked{}, false
}

// showing returns the newest message of the chat (panel or window) that
// shows path.
func (s *store) showing(chat int64, path string) (int64, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	var id int64
	if p, ok := s.st.Panels[chatKey(chat)]; ok && p.Path == path {
		id = p.ID
	}
	for _, t := range s.st.Messages {
		if t.Chat == chat && t.Kind == kindTemp && t.Path == path && t.ID > id {
			id = t.ID
		}
	}
	return id, id != 0
}

// touch moves a message's deadline (and records its current view).
func (s *store) touch(chat, id, deadline int64, path string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if i := s.findLocked(chat, id); i >= 0 {
		t := s.st.Messages[i]
		t.Deadline = deadline
		if path != "" {
			t.Path = path
		}
		s.saveLocked()
	}
}

func (s *store) untrack(chat, id int64) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if i := s.findLocked(chat, id); i >= 0 {
		s.st.Messages = append(s.st.Messages[:i], s.st.Messages[i+1:]...)
		s.saveLocked()
	}
}

// due returns messages whose deadline has passed.
func (s *store) due(now time.Time) []tracked {
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []tracked
	for _, t := range s.st.Messages {
		if t.Deadline > 0 && t.Deadline <= now.Unix() {
			out = append(out, *t)
		}
	}
	return out
}

// countdowns returns result messages whose countdown should be redrawn and
// marks them as drawn (a failed edit just skips this tick).
func (s *store) countdowns(now time.Time, every time.Duration) []tracked {
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []tracked
	for _, t := range s.st.Messages {
		if t.Kind != kindResult || t.Deadline <= now.Unix() || t.Total == 0 {
			continue
		}
		if t.lastTick == 0 {
			t.lastTick = now.Unix() // drawn when sent or before a restart
			continue
		}
		if now.Unix()-t.lastTick >= int64(every/time.Second) {
			t.lastTick = now.Unix()
			out = append(out, *t)
		}
	}
	return out
}

// panelsToReset returns panels idle past their reset time.
func (s *store) panelsToReset(now time.Time) map[int64]panelState {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := map[int64]panelState{}
	for k, p := range s.st.Panels {
		if p.Reset > 0 && p.Reset <= now.Unix() {
			chat, _ := strconv.ParseInt(k, 10, 64)
			out[chat] = *p
		}
	}
	return out
}

// ── Spool ──────────────────────────────────────────────────

// spoolAlert lets a one-shot process (send, upgrades-report) hand an alert's
// deletion deadline to the daemon.
func spoolAlert(stateDir string, t tracked) error {
	dir := filepath.Join(stateDir, spoolDir)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	data, _ := json.Marshal(t)
	name := filepath.Join(dir, fmt.Sprintf("%d-%d.json", t.Chat, t.ID))
	if err := os.WriteFile(name+".tmp", data, 0o600); err != nil {
		return err
	}
	return os.Rename(name+".tmp", name)
}

// importSpool moves spooled alerts of chat into the schedule. A spooled file
// only ever holds an alert's id and deadline: nothing else is taken from it.
func (s *store) importSpool(stateDir string, chat int64) {
	dir := filepath.Join(stateDir, spoolDir)
	entries, err := os.ReadDir(dir)
	if err != nil {
		return
	}
	for _, e := range entries {
		if filepath.Ext(e.Name()) != ".json" {
			continue
		}
		name := filepath.Join(dir, e.Name())
		data, err := os.ReadFile(name)
		_ = os.Remove(name)
		var t tracked
		if err == nil && json.Unmarshal(data, &t) == nil && t.ID != 0 && t.Chat == chat {
			s.track(tracked{Chat: chat, ID: t.ID, Kind: kindAlert, Deadline: t.Deadline})
		}
	}
}

// prune forgets kept messages (no deadline) older than maxAge: Telegram no
// longer lets bots delete them, and the list must not grow forever.
func (s *store) prune(now time.Time, maxAge time.Duration) {
	s.mu.Lock()
	defer s.mu.Unlock()
	kept := s.st.Messages[:0]
	for _, t := range s.st.Messages {
		if t.Deadline == 0 && t.Sent > 0 && now.Sub(time.Unix(t.Sent, 0)) > maxAge {
			continue
		}
		kept = append(kept, t)
	}
	if len(kept) != len(s.st.Messages) {
		s.st.Messages = kept
		s.saveLocked()
	}
}

// update runs f on the state under the lock and saves it.
func (s *store) update(f func(st *botState)) {
	s.mu.Lock()
	defer s.mu.Unlock()
	f(&s.st)
	s.saveLocked()
}

// read runs f on the state under the lock.
func (s *store) read(f func(st *botState)) {
	s.mu.Lock()
	defer s.mu.Unlock()
	f(&s.st)
}
