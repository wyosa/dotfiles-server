package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/url"
	"sync"
	"time"
)

// Dead man's switch: after every round of checks the monitor pings
// HC_PING_URL (healthchecks.io, or anything that expects a periodic GET).
// When the server, the network or the monitor itself dies, the pings stop
// and the external service raises the alarm — the bot cannot report its own
// death.

const (
	pingTimeout = 10 * time.Second
	// About once a minute, also with a shorter CHECK_INTERVAL; a little under
	// a minute so a 60s ticker never skips a beat.
	pingMinGap = 50 * time.Second
)

type pinger struct {
	url    string
	client *http.Client

	mu       sync.Mutex
	last     time.Time // start of the last attempt
	inFlight bool
	lastErr  string // last logged error: only changes are logged
}

func newPinger(rawURL string) *pinger {
	if rawURL == "" {
		return nil
	}
	return &pinger{url: rawURL, client: &http.Client{Timeout: pingTimeout}}
}

// claim reports whether a ping should start at now — none in flight and the
// last one at least pingMinGap ago — and marks it started.
func (p *pinger) claim(now time.Time) bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.inFlight || (!p.last.IsZero() && now.Sub(p.last) < pingMinGap) {
		return false
	}
	p.inFlight, p.last = true, now
	return true
}

// done ends an attempt and logs its error when it differs from the last one.
func (p *pinger) done(err error) {
	msg := ""
	if err != nil {
		msg = err.Error()
	}
	p.mu.Lock()
	p.inFlight = false
	changed := msg != p.lastErr
	p.lastErr = msg
	p.mu.Unlock()
	switch {
	case !changed:
	case err == nil:
		log.Print("heartbeat ping: ok again")
	default:
		log.Printf("heartbeat ping: %v", err)
	}
}

// release ends an attempt without logging (shutdown).
func (p *pinger) release() {
	p.mu.Lock()
	p.inFlight = false
	p.mu.Unlock()
}

// ping sends one GET. The URL is a secret (anyone holding it can silence
// the alarm), so it stays out of errors and logs.
func (p *pinger) ping(ctx context.Context) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, p.url, nil)
	if err != nil {
		return errors.New("invalid HC_PING_URL")
	}
	req.Header.Set("User-Agent", "server-alerts/"+version)
	resp, err := p.client.Do(req)
	if err != nil {
		var uerr *url.Error
		if errors.As(err, &uerr) {
			err = uerr.Err
		}
		return err
	}
	defer resp.Body.Close()
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		return fmt.Errorf("HTTP %d", resp.StatusCode)
	}
	return nil
}

// pingAlive pings in the background, so a slow endpoint never delays the
// checks; a hung monitor stops calling it, and the pings stop.
func (d *daemon) pingAlive(ctx context.Context) {
	p := d.pinger
	if p == nil || !p.claim(time.Now()) {
		return
	}
	d.goTask(func() {
		err := p.ping(ctx)
		if ctx.Err() != nil {
			p.release()
			return
		}
		p.done(err)
	})
}
