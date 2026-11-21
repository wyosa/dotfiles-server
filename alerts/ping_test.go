package main

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestPingerPing(t *testing.T) {
	var hits int32
	var agent string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		atomic.AddInt32(&hits, 1)
		agent = r.Header.Get("User-Agent")
		if strings.HasSuffix(r.URL.Path, "/broken") {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		_, _ = w.Write([]byte("OK"))
	}))
	defer srv.Close()

	if err := newPinger(srv.URL + "/secret-uuid").ping(context.Background()); err != nil {
		t.Fatalf("ping: %v", err)
	}
	if atomic.LoadInt32(&hits) != 1 || agent != "server-alerts/"+version {
		t.Errorf("hits %d, user agent %q", hits, agent)
	}
	if err := newPinger(srv.URL + "/broken").ping(context.Background()); err == nil || err.Error() != "HTTP 404" {
		t.Errorf("404: %v", err)
	}

	// Network errors must not leak the URL (it is a secret).
	dead := srv.URL + "/secret-uuid"
	srv.Close()
	err := newPinger(dead).ping(context.Background())
	if err == nil || strings.Contains(err.Error(), "secret-uuid") {
		t.Errorf("closed server: %v", err)
	}
}

func TestPingerClaim(t *testing.T) {
	if newPinger("") != nil {
		t.Fatal("no URL must mean no pinger")
	}
	p := newPinger("https://hc-ping.com/x")
	t0 := time.Unix(1_700_000_000, 0)
	if !p.claim(t0) {
		t.Fatal("first ping must start")
	}
	if p.claim(t0.Add(2 * pingMinGap)) {
		t.Error("no second ping while one is in flight")
	}
	p.done(nil)
	if p.claim(t0.Add(10 * time.Second)) {
		t.Error("at most one ping per pingMinGap")
	}
	if !p.claim(t0.Add(time.Minute)) {
		t.Error("a 60s check interval must ping every time")
	}
	p.release()
	if !p.claim(t0.Add(2 * time.Minute)) {
		t.Error("release must allow the next ping")
	}
}

func TestPingAliveDaemon(t *testing.T) {
	var hits int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		atomic.AddInt32(&hits, 1)
	}))
	defer srv.Close()
	d := &daemon{cfg: &Config{}, pinger: newPinger(srv.URL)}
	d.pingAlive(context.Background())
	d.pingAlive(context.Background()) // too soon: skipped
	d.tasks.Wait()
	if n := atomic.LoadInt32(&hits); n != 1 {
		t.Errorf("hits = %d, want 1", n)
	}
	(&daemon{cfg: &Config{}}).pingAlive(context.Background()) // off: no panic
}
