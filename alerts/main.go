// Command server-alerts is a small Telegram bot for a Linux server: it sends
// alerts (disk, failed units, reboot required, Docker, SSH logins, overdue
// backups, dotfiles-server updates), answers /status-style commands, reports
// unattended-upgrades runs and pings a dead man's switch (HC_PING_URL).
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"log"
	"os"
	"os/signal"
	"strings"
	"sync"
	"syscall"
	"time"
)

// version is set by the release build: -ldflags "-X main.version=1.2.0".
var version = "dev"

const usageText = `server-alerts — Telegram alerts and status bot for a Linux server

Usage:
  server-alerts <command> [-config PATH] [args]

Commands:
  run               run the daemon: alerts, SSH logins, bot commands
  send [TEXT...]    send TEXT (or stdin) to the chat; -html sends raw Telegram HTML
  event KIND [k=v]  send a formatted alert from a hook: ban, backup-failed
                    (see server-alerts event -h)
  whoami            check TG_BOT_TOKEN and print the bot's @username
  chats             list chats that wrote to the bot (to find TG_CHAT_ID);
                    -code CODE: only chats that sent a message containing CODE
  upgrades-report   report the last unattended-upgrades run [-log PATH]
  status            print the server status
  stats             print metrics sparklines [-range 1h|24h|7d]
  widget-preview    print the chart widget with a stub Telegram API, for a
                    browser [-range 24h] [-theme light|dark]
  version           print the version

Config: /etc/server-alerts/config.env (override with -config PATH or
$SERVER_ALERTS_CONFIG). Environment variables override values from the file.
`

func main() {
	log.SetFlags(0)
	os.Exit(realMain(os.Args[1:]))
}

func realMain(args []string) int {
	if len(args) == 0 {
		fmt.Fprint(os.Stderr, usageText)
		return 2
	}
	name, rest := args[0], args[1:]
	switch name {
	case "help", "-h", "--help":
		fmt.Print(usageText)
		return 0
	case "version", "--version":
		fmt.Println(version)
		return 0
	case "run":
		return cmdRun(rest)
	case "send":
		return cmdSend(rest)
	case "event":
		return cmdEvent(rest)
	case "whoami":
		return cmdWhoami(rest)
	case "chats":
		return cmdChats(rest)
	case "upgrades-report":
		return cmdUpgradesReport(rest)
	case "status":
		return cmdStatus(rest)
	case "stats":
		return cmdStats(rest)
	case "widget-preview":
		return cmdWidgetPreview(rest)
	}
	fmt.Fprintf(os.Stderr, "server-alerts: unknown command %q\n\n%s", name, usageText)
	return 2
}

func fail(err error) {
	fmt.Fprintln(os.Stderr, "server-alerts:", err)
}

// cli is a subcommand's flag set; every subcommand accepts -config.
type cli struct {
	fs     *flag.FlagSet
	config *string
}

func newCLI(name string) *cli {
	fs := flag.NewFlagSet("server-alerts "+name, flag.ContinueOnError)
	return &cli{fs: fs, config: fs.String("config", "", "config file (default "+defaultConfigPath+")")}
}

// parse parses flags and loads the config. A nil config means "exit with code".
func (c *cli) parse(args []string) (*Config, int) {
	if err := c.fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return nil, 0
		}
		return nil, 2
	}
	cfg, err := loadConfig(configPath(*c.config))
	if err != nil {
		fail(err)
		return nil, 1
	}
	return cfg, 0
}

func cmdRun(args []string) int {
	cfg, code := newCLI("run").parse(args)
	if cfg == nil {
		return code
	}
	if err := cfg.requireChat(); err != nil {
		fail(err)
		return 1
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	d := newDaemon(cfg)
	log.Printf("server-alerts %s: server %q, chat %d, check interval %s, actions %v", version, cfg.ServerName, cfg.ChatID, cfg.Interval, cfg.ActionsAllowed)

	var wg sync.WaitGroup
	start := func(f func(context.Context)) {
		wg.Add(1)
		go func() {
			defer wg.Done()
			f(ctx)
		}()
	}
	d.resumeBackupWatch(ctx)
	start(d.monitorLoop)
	start(d.metricsLoop)
	start(d.ttlLoop)
	if cfg.SSHLogin {
		start(d.watchSSH)
	}
	if cfg.OOM {
		start(d.watchOOM)
	}
	if cfg.Commands {
		start(d.pollCommands)
	}

	<-ctx.Done()
	log.Print("stopping")
	wg.Wait()
	d.tasks.Wait()
	d.markCleanStop(time.Now())
	return 0
}

func cmdSend(args []string) int {
	c := newCLI("send")
	raw := c.fs.Bool("html", false, "send TEXT as raw Telegram HTML instead of escaping it")
	cfg, code := c.parse(args)
	if cfg == nil {
		return code
	}
	if err := cfg.requireChat(); err != nil {
		fail(err)
		return 1
	}

	text := strings.Join(c.fs.Args(), " ")
	if text == "" {
		if st, err := os.Stdin.Stat(); err == nil && st.Mode()&os.ModeCharDevice != 0 {
			fail(errors.New("no text: pass it as arguments or on stdin"))
			return 2
		}
		data, err := io.ReadAll(os.Stdin)
		if err != nil {
			fail(err)
			return 1
		}
		text = string(data)
	}
	text = strings.TrimSpace(text)
	if text == "" {
		fail(errors.New("empty message"))
		return 2
	}
	if !*raw {
		text = esc(text)
	}

	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	if err := sendOneShotAlert(ctx, cfg, text); err != nil {
		fail(err)
		return 1
	}
	return 0
}

func cmdWhoami(args []string) int {
	cfg, code := newCLI("whoami").parse(args)
	if cfg == nil {
		return code
	}
	if err := cfg.requireToken(); err != nil {
		fail(err)
		return 1
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	me, err := newTelegram(cfg).GetMe(ctx)
	if err != nil {
		fail(err)
		return 1
	}
	fmt.Println("@" + me.Username)
	return 0
}

func cmdChats(args []string) int {
	c := newCLI("chats")
	match := c.fs.String("code", "", "only chats that sent a message containing this code")
	cfg, code := c.parse(args)
	if cfg == nil {
		return code
	}
	if err := cfg.requireToken(); err != nil {
		fail(err)
		return 1
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	// No offset: updates are not confirmed, so the daemon still receives them.
	updates, err := newTelegram(cfg).GetUpdates(ctx, 0, 0, chatsUpdates)
	if err != nil {
		var apiErr *APIError
		if errors.As(err, &apiErr) && apiErr.Code == 409 {
			err = fmt.Errorf("%w (stop the server-alerts service or delete the webhook first)", err)
		}
		fail(err)
		return 1
	}
	if *match != "" {
		updates = updatesWithText(updates, *match)
	}
	for _, chat := range uniqueChats(updates) {
		fmt.Printf("%d\t%s\t%s\n", chat.ID, chat.Type, chat.displayName())
	}
	return 0
}

func cmdStatus(args []string) int {
	cfg, code := newCLI("status").parse(args)
	if cfg == nil {
		return code
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	body := renderStatus(collectStatus(ctx), plainFmt, cfg.DiskPercent)
	fmt.Printf("⌂ %s\n\n%s\n", cfg.ServerName, body)
	return 0
}

func cmdStats(args []string) int {
	c := newCLI("stats")
	rng := c.fs.String("range", "24h", "1h, 24h or 7d")
	cfg, code := c.parse(args)
	if cfg == nil {
		return code
	}
	spec, ok := findRange(*rng)
	if !ok {
		fail(fmt.Errorf("unknown range %q (1h, 24h or 7d)", *rng))
		return 2
	}
	fmt.Println(statsText(loadSeries(cfg.MetricsDir, spec, time.Now()), plainFmt))
	return 0
}

func cmdWidgetPreview(args []string) int {
	c := newCLI("widget-preview")
	rng := c.fs.String("range", "24h", "initial range: 1h, 24h or 7d")
	theme := c.fs.String("theme", "light", "light or dark")
	cfg, code := c.parse(args)
	if cfg == nil {
		return code
	}
	spec, ok := findRange(*rng)
	if !ok {
		fail(fmt.Errorf("unknown range %q (1h, 24h or 7d)", *rng))
		return 2
	}
	now := time.Now()
	data := map[string]string{}
	for _, r := range rangeSpecs {
		data[r.Name] = encodePayload(cfg.ServerName, loadSeries(cfg.MetricsDir, r, now))
	}
	html, err := previewHTML(*theme, spec.Name, data)
	if err != nil {
		fail(err)
		return 2
	}
	fmt.Print(html)
	return 0
}

// sendOneShotAlert sends an alert from a one-shot process (send,
// upgrades-report) with a Dismiss button. With ALERT_TTL its deletion is
// handed to the daemon through the spool directory.
func sendOneShotAlert(ctx context.Context, cfg *Config, body string) error {
	m, err := newTelegram(cfg).Send(ctx, cfg.ChatID, alertText(body), closeKeyboard("✕ Dismiss"))
	if err != nil {
		return err
	}
	if cfg.AlertTTL > 0 {
		t := tracked{Chat: cfg.ChatID, ID: m.MessageID, Kind: kindAlert, Deadline: time.Now().Add(cfg.AlertTTL).Unix()}
		if err := spoolAlert(cfg.StateDir, t); err != nil {
			log.Printf("warning: cannot schedule deletion: %v", err)
		}
	}
	return nil
}
