package main

import (
	"bufio"
	"bytes"
	"context"
	"fmt"
	"log"
	"os/exec"
	"regexp"
	"strings"
	"time"
)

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
	return fmt.Sprintf("🔐 SSH login: <b>%s</b> from <code>%s</code> (%s)", esc(l.User), esc(l.IP), esc(l.Method))
}

// watchSSH follows sshd logs and reports successful logins; journalctl is
// restarted with backoff if it exits.
func (d *daemon) watchSSH(ctx context.Context) {
	const minBackoff, maxBackoff = 5 * time.Second, 5 * time.Minute
	backoff := minBackoff
	for {
		started := time.Now()
		err := d.followJournal(ctx)
		if ctx.Err() != nil {
			return
		}
		if time.Since(started) > time.Minute {
			backoff = minBackoff
		}
		log.Printf("ssh login watcher: %v (restart in %s)", err, backoff)
		if sleepCtx(ctx, backoff) != nil {
			return
		}
		if backoff *= 2; backoff > maxBackoff {
			backoff = maxBackoff
		}
	}
}

func (d *daemon) followJournal(ctx context.Context) error {
	cmd := exec.CommandContext(ctx, "journalctl", "-f", "-n", "0", "-o", "cat", "-t", "sshd", "-t", "sshd-session")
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
	for sc.Scan() {
		login, ok := parseAccepted(sc.Text())
		if !ok {
			continue
		}
		if err := d.send(ctx, login.message()); err != nil {
			log.Printf("send ssh login alert: %v", err)
		}
	}
	err = cmd.Wait()
	if msg := strings.TrimSpace(stderr.String()); msg != "" {
		return fmt.Errorf("journalctl exited: %v: %s", err, msg)
	}
	return fmt.Errorf("journalctl exited: %v", err)
}
