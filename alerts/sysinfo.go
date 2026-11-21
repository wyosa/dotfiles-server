package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"math"
	"os"
	"os/exec"
	"regexp"
	"strconv"
	"strings"
	"time"
)

// Paths are variables so tests can point them at fixtures.
var (
	procUptime         = "/proc/uptime"
	procLoadavg        = "/proc/loadavg"
	procMeminfo        = "/proc/meminfo"
	procMounts         = "/proc/self/mounts"
	rebootRequiredFile = "/var/run/reboot-required"
	rebootPkgsFile     = "/var/run/reboot-required.pkgs"
)

const cmdTimeout = 10 * time.Second

// runCmd runs a command with the default timeout and returns its stdout.
func runCmd(ctx context.Context, name string, args ...string) (string, error) {
	return runCmdTimeout(ctx, cmdTimeout, name, args...)
}

// runCmdTimeout runs a command (never through a shell) and returns its stdout.
func runCmdTimeout(ctx context.Context, timeout time.Duration, name string, args ...string) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	var stdout, stderr bytes.Buffer
	cmd := exec.CommandContext(ctx, name, args...)
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	if err := cmd.Run(); err != nil {
		msg := strings.TrimSpace(stderr.String())
		if i := strings.IndexByte(msg, '\n'); i >= 0 {
			msg = msg[:i]
		}
		if msg != "" {
			return stdout.String(), fmt.Errorf("%s: %v: %s", name, err, msg)
		}
		return stdout.String(), fmt.Errorf("%s: %v", name, err)
	}
	return stdout.String(), nil
}

func hasCommand(name string) bool {
	_, err := exec.LookPath(name)
	return err == nil
}

// ── /proc ──────────────────────────────────────────────────

func parseUptime(s string) (time.Duration, error) {
	fields := strings.Fields(s)
	if len(fields) == 0 {
		return 0, errors.New("empty uptime")
	}
	secs, err := strconv.ParseFloat(fields[0], 64)
	if err != nil {
		return 0, err
	}
	return time.Duration(secs * float64(time.Second)), nil
}

func readUptime() (time.Duration, error) {
	data, err := os.ReadFile(procUptime)
	if err != nil {
		return 0, err
	}
	return parseUptime(string(data))
}

func parseLoadavg(s string) ([3]string, error) {
	var load [3]string
	fields := strings.Fields(s)
	if len(fields) < 3 {
		return load, errors.New("unexpected loadavg format")
	}
	copy(load[:], fields[:3])
	return load, nil
}

// parseMeminfo returns total and available memory in bytes.
func parseMeminfo(s string) (total, avail uint64, err error) {
	v := parseMeminfoKB(s)
	t, ok1 := v["MemTotal"]
	a, ok2 := v["MemAvailable"]
	if !ok1 || !ok2 {
		return 0, 0, errors.New("MemTotal/MemAvailable not found")
	}
	return t * 1024, a * 1024, nil
}

// ── Mounts and disks ───────────────────────────────────────

type mountEntry struct {
	Device, Mount, FSType string
}

// Disk is the usage of one real filesystem.
type Disk struct {
	Mount   string
	Device  string
	Total   uint64
	Avail   uint64
	UsedPct int
}

var realFS = map[string]bool{
	"ext2": true, "ext3": true, "ext4": true, "xfs": true, "btrfs": true,
	"zfs": true, "f2fs": true, "bcachefs": true,
}

func parseMounts(data string) []mountEntry {
	var out []mountEntry
	for _, line := range strings.Split(data, "\n") {
		f := strings.Fields(line)
		if len(f) < 3 {
			continue
		}
		out = append(out, mountEntry{Device: unescapeMount(f[0]), Mount: unescapeMount(f[1]), FSType: f[2]})
	}
	return out
}

// unescapeMount decodes \040-style octal escapes used in /proc/self/mounts.
func unescapeMount(s string) string {
	if !strings.Contains(s, `\`) {
		return s
	}
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		if s[i] == '\\' && i+3 < len(s) {
			if n, err := strconv.ParseUint(s[i+1:i+4], 8, 8); err == nil {
				b.WriteByte(byte(n))
				i += 3
				continue
			}
		}
		b.WriteByte(s[i])
	}
	return b.String()
}

// realMounts keeps real filesystems, one mount per device: bind mounts and
// btrfs subvolumes repeat the device, and the shortest mountpoint ("/" rather
// than "/home") names it best.
func realMounts(entries []mountEntry) []mountEntry {
	index := map[string]int{}
	var out []mountEntry
	for _, e := range entries {
		if !realFS[e.FSType] {
			continue
		}
		if i, ok := index[e.Device]; ok {
			if len(e.Mount) < len(out[i].Mount) {
				out[i] = e
			}
			continue
		}
		index[e.Device] = len(out)
		out = append(out, e)
	}
	return out
}

// usedPercent rounds up like df does.
func usedPercent(used, avail uint64) int {
	if used+avail == 0 {
		return 0
	}
	return int(math.Ceil(float64(used) * 100 / float64(used+avail)))
}

// ── systemd ────────────────────────────────────────────────

func parseFailedUnits(out string) []string {
	var units []string
	for _, line := range strings.Split(out, "\n") {
		f := strings.Fields(line)
		if len(f) > 0 && (f[0] == "●" || f[0] == "*") {
			f = f[1:]
		}
		if len(f) > 0 {
			units = append(units, f[0])
		}
	}
	return units
}

func failedUnits(ctx context.Context) ([]string, error) {
	out, err := runCmd(ctx, "systemctl", "--failed", "--no-legend", "--plain")
	if err != nil {
		return nil, err
	}
	return parseFailedUnits(out), nil
}

// ── Reboot required ────────────────────────────────────────

func rebootRequired() (bool, []string, error) {
	if _, err := os.Stat(rebootRequiredFile); err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return false, nil, nil
		}
		return false, nil, err
	}
	data, _ := os.ReadFile(rebootPkgsFile)
	return true, uniqueFields(string(data)), nil
}

func uniqueFields(s string) []string {
	seen := map[string]bool{}
	var out []string
	for _, f := range strings.Fields(s) {
		if !seen[f] {
			seen[f] = true
			out = append(out, f)
		}
	}
	return out
}

// ── Docker ─────────────────────────────────────────────────

func dockerNames(ctx context.Context, filter string) ([]string, error) {
	out, err := runCmd(ctx, "docker", "ps", "-a", "--filter", filter, "--format", "{{.Names}}")
	if err != nil {
		return nil, err
	}
	return strings.Fields(out), nil
}

func dockerCounts(ctx context.Context) (running, total int, err error) {
	out, err := runCmd(ctx, "docker", "ps", "-a", "--format", "{{.State}}")
	if err != nil {
		return 0, 0, err
	}
	for _, state := range strings.Fields(out) {
		total++
		if state == "running" {
			running++
		}
	}
	return running, total, nil
}

// ── Fail2ban ───────────────────────────────────────────────

type fail2banInfo struct {
	Current, Total int
	IPs            []string
}

var (
	f2bCurrentRe = regexp.MustCompile(`Currently banned:\s*(\d+)`)
	f2bTotalRe   = regexp.MustCompile(`Total banned:\s*(\d+)`)
	f2bListRe    = regexp.MustCompile(`Banned IP list:[ \t]*(.*)`)
)

func parseFail2ban(out string) (fail2banInfo, error) {
	var info fail2banInfo
	cur := f2bCurrentRe.FindStringSubmatch(out)
	tot := f2bTotalRe.FindStringSubmatch(out)
	if cur == nil || tot == nil {
		return info, errors.New("unexpected fail2ban-client output")
	}
	info.Current, _ = strconv.Atoi(cur[1])
	info.Total, _ = strconv.Atoi(tot[1])
	if m := f2bListRe.FindStringSubmatch(out); m != nil {
		info.IPs = strings.Fields(m[1])
	}
	return info, nil
}

// fail2banStatus returns the sshd jail status; present is false without fail2ban.
func fail2banStatus(ctx context.Context) (info fail2banInfo, present bool, err error) {
	if !hasCommand("fail2ban-client") {
		return info, false, nil
	}
	out, err := runCmd(ctx, "fail2ban-client", "status", "sshd")
	if err != nil {
		return info, true, err
	}
	info, err = parseFail2ban(out)
	return info, true, err
}
