package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"net"
	"os"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"
)

// Events are alerts sent by shell hooks in the bot's own format, e.g.
//
//	server-alerts event ban ip=203.0.113.50 jail=sshd failures=3
//	server-alerts event backup-failed detail="exit code 1"
//	server-alerts event auto-reboot pkgs="linux-image-6.8.0-50-generic"

const eventUsage = `Usage: server-alerts event [-config PATH] <kind> [key=value ...]

Kinds:
  ban            ip=<ip> [jail=<jail>] [failures=<n>]
                 ⊘ IP blocked after failed logins
  backup-failed  [detail=<text>]
                 ✗ Backup failed
  auto-reboot    [pkgs=<packages>]
                 ↯ Rebooting to finish updates
`

var jailRe = regexp.MustCompile(`^[A-Za-z0-9._@-]{1,64}$`)

type eventKind struct {
	keys   []string
	render func(v map[string]string) (string, error)
}

var eventKinds = map[string]eventKind{
	"ban":           {keys: []string{"ip", "jail", "failures"}, render: renderBanEvent},
	"backup-failed": {keys: []string{"detail"}, render: renderBackupFailedEvent},
	"auto-reboot":   {keys: []string{"pkgs"}, render: renderAutoRebootEvent},
}

func renderBanEvent(v map[string]string) (string, error) {
	if net.ParseIP(v["ip"]) == nil {
		return "", fmt.Errorf("ban: ip=%q is not an IP address", v["ip"])
	}
	parts := []string{v["ip"]}
	if j := v["jail"]; j != "" {
		if !jailRe.MatchString(j) {
			return "", fmt.Errorf("ban: jail=%q is not a jail name", j)
		}
		parts = append(parts, j)
	}
	if f := v["failures"]; f != "" {
		n, err := strconv.Atoi(f)
		if err != nil || n < 0 {
			return "", fmt.Errorf("ban: failures=%q is not a number", f)
		}
		if n > 0 {
			parts = append(parts, plural(n, "attempt"))
		}
	}
	return alert("⊘", "IP blocked after failed logins", strings.Join(parts, " · ")), nil
}

// renderAutoRebootEvent: sent by server-auto-reboot a minute before it
// reboots; the startup message then reports the server back online.
func renderAutoRebootEvent(v map[string]string) (string, error) {
	return alert("↯", "Rebooting to finish updates", "back in a few minutes", clip(strings.TrimSpace(v["pkgs"]), 120)), nil
}

func renderBackupFailedEvent(v map[string]string) (string, error) {
	return alert("✗", "Backup failed", "journalctl -u server-backup", clip(strings.TrimSpace(v["detail"]), 120)), nil
}

// eventText validates "<kind> key=value ..." and renders the alert.
func eventText(args []string) (string, error) {
	if len(args) == 0 {
		return "", errors.New("missing event kind")
	}
	kind, ok := eventKinds[args[0]]
	if !ok {
		var names []string
		for k := range eventKinds {
			names = append(names, k)
		}
		sort.Strings(names)
		return "", fmt.Errorf("unknown event %q (one of: %s)", args[0], strings.Join(names, ", "))
	}
	values := map[string]string{}
	for _, kv := range args[1:] {
		k, v, ok := strings.Cut(kv, "=")
		if !ok || !contains(kind.keys, k) {
			return "", fmt.Errorf("%s: unexpected argument %q (keys: %s)", args[0], kv, strings.Join(kind.keys, ", "))
		}
		values[k] = v
	}
	return kind.render(values)
}

func contains(list []string, s string) bool {
	for _, x := range list {
		if x == s {
			return true
		}
	}
	return false
}

func cmdEvent(args []string) int {
	c := newCLI("event")
	c.fs.Usage = func() { fmt.Fprint(os.Stderr, eventUsage) }
	if err := c.fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return 0
		}
		return 2
	}
	text, err := eventText(c.fs.Args())
	if err != nil {
		fail(err)
		fmt.Fprint(os.Stderr, "\n"+eventUsage)
		return 2
	}
	cfg, err := loadConfig(configPath(*c.config))
	if err != nil {
		fail(err)
		return 1
	}
	if err := cfg.requireChat(); err != nil {
		fail(err)
		return 1
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	if err := sendOneShotAlert(ctx, cfg, text); err != nil {
		fail(err)
		return 1
	}
	return 0
}
