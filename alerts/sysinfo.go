package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log"
	"math"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"time"
)

// System paths, variables so tests can point them at fixtures.
var (
	procUptime         = "/proc/uptime"
	procLoadavg        = "/proc/loadavg"
	procMeminfo        = "/proc/meminfo"
	procCPUInfo        = "/proc/cpuinfo"
	procMounts         = "/proc/self/mounts"
	rebootRequiredFile = "/var/run/reboot-required"
	rebootPkgsFile     = "/var/run/reboot-required.pkgs"
	dpkgLockFile       = "/var/lib/dpkg/lock-frontend"
)

const cmdTimeout = 10 * time.Second

// runCmd runs a command with the default timeout and returns its stdout.
func runCmd(ctx context.Context, name string, args ...string) (string, error) {
	return runCmdTimeout(ctx, cmdTimeout, name, args...)
}

// maxCmdOutput bounds what a command may hand back: logs can carry huge
// lines (a container logging request bodies); only their end is shown.
const maxCmdOutput = 8 << 20

// tailBuffer keeps the last max bytes written to it.
type tailBuffer struct {
	buf []byte
	max int
}

func (t *tailBuffer) Write(p []byte) (int, error) {
	n := len(p)
	if len(p) >= t.max {
		t.buf = append(t.buf[:0], p[len(p)-t.max:]...)
		return n, nil
	}
	if over := len(t.buf) + len(p) - t.max; over > 0 {
		t.buf = t.buf[:copy(t.buf, t.buf[over:])]
	}
	t.buf = append(t.buf, p...)
	return n, nil
}

func (t *tailBuffer) String() string { return string(t.buf) }

// runCmdTimeout runs a command (never through a shell) and returns its stdout.
func runCmdTimeout(ctx context.Context, timeout time.Duration, name string, args ...string) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	stdout, stderr := &tailBuffer{max: maxCmdOutput}, &tailBuffer{max: 64 << 10}
	cmd := exec.CommandContext(ctx, name, args...)
	cmd.Stdout, cmd.Stderr = stdout, stderr
	if err := cmd.Run(); err != nil {
		msg := strings.TrimSpace(stderr.String())
		if i := strings.IndexByte(msg, '\n'); i >= 0 {
			msg = msg[:i]
		}
		if msg != "" {
			return stdout.String(), fmt.Errorf("%s: %w: %s", name, err, msg)
		}
		return stdout.String(), fmt.Errorf("%s: %w", name, err)
	}
	return stdout.String(), nil
}

// runCmdCombined is runCmd with stderr merged into the output (docker logs).
func runCmdCombined(ctx context.Context, name string, args ...string) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, cmdTimeout)
	defer cancel()
	out := &tailBuffer{max: maxCmdOutput}
	cmd := exec.CommandContext(ctx, name, args...)
	cmd.Stdout, cmd.Stderr = out, out // the same writer: one goroutine writes
	if err := cmd.Run(); err != nil {
		return out.String(), fmt.Errorf("%s: %w", name, err)
	}
	return out.String(), nil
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
	Total   uint64
	Used    uint64
	Avail   uint64
	UsedPct int
	Files   uint64 // inodes; 0 when the filesystem doesn't report them (btrfs, zfs pools)
	Ffree   uint64
}

// InodePct is the share of inodes in use (0 without inode counts).
func (d Disk) InodePct() int {
	if d.Files == 0 || d.Ffree > d.Files {
		return 0
	}
	return usedPercent(d.Files-d.Ffree, d.Ffree)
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
		if e.FSType == "zfs" {
			if strings.Contains(e.Device, "@") {
				continue // snapshot automount
			}
			// Datasets share their pool's space: one entry per pool.
			if i := strings.IndexByte(e.Device, '/'); i > 0 {
				e.Device = e.Device[:i]
			}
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

// containerState is what the monitor needs to know about a container.
type containerState struct {
	Name                string
	Running, Restarting bool
	Health              string // "", healthy, unhealthy, starting
	Restarts            int
}

const inspectFormat = "{{.Name}}\t{{.State.Status}}\t{{if .State.Health}}{{.State.Health.Status}}{{end}}\t{{.RestartCount}}"

func parseContainerStates(out string) []containerState {
	var cs []containerState
	for _, line := range strings.Split(strings.TrimSpace(out), "\n") {
		f := strings.Split(line, "\t")
		if len(f) != 4 {
			continue
		}
		n, _ := strconv.Atoi(strings.TrimSpace(f[3]))
		cs = append(cs, containerState{
			Name: strings.TrimPrefix(f[0], "/"), Running: f[1] == "running", Restarting: f[1] == "restarting",
			Health: f[2], Restarts: n,
		})
	}
	return cs
}

// dockerStates inspects all containers in one call. A container removed in
// between makes inspect fail for that id only, so partial output is used.
func dockerStates(ctx context.Context) ([]containerState, error) {
	ids, err := runCmd(ctx, "docker", "ps", "-aq")
	if err != nil {
		return nil, err
	}
	if len(strings.Fields(ids)) == 0 {
		return nil, nil
	}
	out, err := runCmd(ctx, "docker", append([]string{"inspect", "--format", inspectFormat}, strings.Fields(ids)...)...)
	if err != nil && strings.TrimSpace(out) == "" {
		return nil, err
	}
	return parseContainerStates(out), nil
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

// parseZpoolList parses `zpool list -Hp -o name,size,alloc` into size and
// allocated bytes per pool.
func parseZpoolList(out string) map[string][2]uint64 {
	pools := map[string][2]uint64{}
	for _, line := range strings.Split(out, "\n") {
		f := strings.Fields(line)
		if len(f) != 3 {
			continue
		}
		size, err1 := strconv.ParseUint(f[1], 10, 64)
		alloc, err2 := strconv.ParseUint(f[2], 10, 64)
		if err1 == nil && err2 == nil && size > 0 && alloc <= size {
			pools[f[0]] = [2]uint64{size, alloc}
		}
	}
	return pools
}

// zpoolUsage returns pool usage when zpool is installed (else nothing).
func zpoolUsage() map[string][2]uint64 {
	if !hasCommand("zpool") {
		return nil
	}
	out, err := runCmdTimeout(context.Background(), 5*time.Second, "zpool", "list", "-Hp", "-o", "name,size,alloc")
	if err != nil {
		return nil
	}
	return parseZpoolList(out)
}

// ── Server specs ───────────────────────────────────────────

var (
	cpuNoiseRe = regexp.MustCompile(`\((?:R|r|TM|tm)\)|\x{00AE}|\x{2122}|\s*@\s*[\d.]+\s*[GM]Hz|\s+\d+-Core(?: Processor)?|\s+(?:with|w/)\s+.*Graphics$`)
	cpuGenRe   = regexp.MustCompile(`^\d+(?:st|nd|rd|th) Gen\s+`)
	cpuParenRe = regexp.MustCompile(`\s*\(([^,)]*)[^)]*\)`)
	cpuWordRe  = regexp.MustCompile(`\s+(?:CPU|Processor)\b`)

	cpuNameMu sync.Mutex
	cpuName   string
)

// prettyCPU turns a /proc/cpuinfo or lscpu name into what people call the
// CPU: "AMD Ryzen 7 7800X3D 8-Core Processor" → "Ryzen 7 7800X3D",
// "Intel(R) Xeon(R) CPU E5-2680 v4 @ 2.40GHz" → "Xeon E5-2680 v4",
// "Intel Xeon Processor (Skylake, IBRS)" → "Xeon Skylake".
func prettyCPU(s string) string {
	switch {
	case strings.Contains(s, "QEMU Virtual CPU"):
		return "QEMU vCPU"
	case strings.Contains(s, "Common KVM processor"):
		return "KVM vCPU"
	}
	s = cpuNoiseRe.ReplaceAllString(s, "")
	s = cpuGenRe.ReplaceAllString(strings.TrimSpace(s), "")
	s = cpuParenRe.ReplaceAllString(s, " $1")
	s = cpuWordRe.ReplaceAllString(s, "")
	f := strings.Fields(s)
	if len(f) > 1 && (f[0] == "Intel" || f[0] == "AMD") {
		f = f[1:]
	}
	return strings.Join(f, " ")
}

// parseCPUInfoModel returns the "model name" of /proc/cpuinfo (x86; ARM
// kernels leave it out).
func parseCPUInfoModel(data string) string {
	for _, line := range strings.Split(data, "\n") {
		if k, v, ok := strings.Cut(line, ":"); ok && strings.TrimSpace(k) == "model name" {
			return strings.TrimSpace(v)
		}
	}
	return ""
}

// parseLscpuModel names an ARM CPU from lscpu: "Neoverse-N1", "Apple Silicon"
// (a VM on a Mac: no model), or vendor and architecture.
func parseLscpuModel(out string) string {
	f := map[string]string{}
	for _, line := range strings.Split(out, "\n") {
		if k, v, ok := strings.Cut(line, ":"); ok {
			f[strings.TrimSpace(k)] = strings.TrimSpace(v)
		}
	}
	switch m, vendor := f["Model name"], f["Vendor ID"]; {
	case m != "" && m != "-":
		return m
	case vendor == "Apple":
		return "Apple Silicon"
	default:
		return strings.TrimSpace(vendor + " " + f["Architecture"])
	}
}

// cpuModel is the CPU's pretty name, read once: it doesn't change while we
// run.
func cpuModel() string {
	cpuNameMu.Lock()
	defer cpuNameMu.Unlock()
	if cpuName != "" {
		return cpuName
	}
	data, _ := os.ReadFile(procCPUInfo)
	m := parseCPUInfoModel(string(data))
	if m == "" && hasCommand("lscpu") {
		out, err := runCmd(context.Background(), "lscpu")
		if err != nil {
			return runtime.GOARCH // try again next time
		}
		m = parseLscpuModel(out)
	}
	if m = prettyCPU(m); m == "" {
		m = runtime.GOARCH
	}
	cpuName = m
	return m
}

// installedRAM is the RAM as sold: MemTotal leaves out what the kernel
// keeps, so 3.8 GB rounds up to the usual size of 4 GB when that is within
// 8%.
func installedRAM(memTotal float64) float64 {
	gib := memTotal / (1 << 30)
	for _, s := range []float64{0.5, 1, 2, 3, 4, 6, 8, 12, 16, 24, 32, 48, 64, 96, 128, 192, 256, 384, 512, 768, 1024, 1536, 2048} {
		if s >= gib && (s-gib)/s <= 0.08 {
			return s * (1 << 30)
		}
	}
	return memTotal
}

// publicIPURL answers "ip=<the caller's address>" among other lines:
// Cloudflare's trace, reached by address (no DNS). "" turns the lookup off.
var publicIPURL = "https://1.1.1.1/cdn-cgi/trace"

var publicIP struct {
	sync.Mutex
	ip   string
	next time.Time // when to ask again
}

// serverIP is the address the Internet reaches the server at. A VPS has it
// on its interface; behind NAT (at home, in a VM) the bot asks publicIPURL —
// once an hour, after a failure again in 5 minutes — and shows the local
// address until it knows.
func serverIP() string {
	local := localIP()
	if ip := net.ParseIP(local); (ip != nil && isPublic(ip)) || publicIPURL == "" {
		return local
	}
	publicIP.Lock()
	defer publicIP.Unlock()
	if time.Now().After(publicIP.next) {
		if ip, err := lookupPublicIP(publicIPURL); err == nil {
			publicIP.ip, publicIP.next = ip, time.Now().Add(time.Hour)
		} else {
			log.Printf("public address: %v", err)
			publicIP.next = time.Now().Add(5 * time.Minute)
		}
	}
	if publicIP.ip != "" {
		return publicIP.ip
	}
	return local
}

// lookupPublicIP reads the "ip=" line of a trace answer.
func lookupPublicIP(url string) (string, error) {
	client := &http.Client{Timeout: 3 * time.Second}
	resp, err := client.Get(url)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("%s: %s", url, resp.Status)
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, 4096))
	if err != nil {
		return "", err
	}
	for _, line := range strings.Split(string(body), "\n") {
		if strings.HasPrefix(line, "ip=") {
			if ip := net.ParseIP(strings.TrimSpace(line[3:])); ip != nil {
				return ip.String(), nil
			}
		}
	}
	return "", fmt.Errorf("%s: no ip= line", url)
}

var cgnat = &net.IPNet{IP: net.IPv4(100, 64, 0, 0), Mask: net.CIDRMask(10, 32)}

// isPublic: an address the Internet can reach — not private, carrier NAT
// (100.64/10, also Tailscale), link-local or loopback.
func isPublic(ip net.IP) bool {
	return ip.IsGlobalUnicast() && !ip.IsPrivate() && !cgnat.Contains(ip)
}

// localIP is the address the server reaches the Internet from: the source
// of its default route (dialing UDP sends nothing). Without a route, the
// first non-loopback IPv4; "" when there is none.
func localIP() string {
	if c, err := net.Dial("udp", "1.1.1.1:53"); err == nil {
		defer c.Close()
		if a, ok := c.LocalAddr().(*net.UDPAddr); ok && !a.IP.IsLoopback() {
			return a.IP.String()
		}
	}
	addrs, _ := net.InterfaceAddrs()
	for _, a := range addrs {
		if n, ok := a.(*net.IPNet); ok && n.IP.To4() != nil && !n.IP.IsLoopback() {
			return n.IP.String()
		}
	}
	return ""
}

var sysBlock = "/sys/class/block" // a variable for tests

// rootDevice is the block device "/" lives on: the device of "/", or, when
// "/" is overlay (a container), of the first real filesystem mounted in.
func rootDevice(mounts []mountEntry) string {
	for _, m := range mounts {
		if m.Mount == "/" && strings.HasPrefix(m.Device, "/dev/") {
			return m.Device
		}
	}
	for _, m := range mounts {
		if realFS[m.FSType] && strings.HasPrefix(m.Device, "/dev/") {
			return m.Device
		}
	}
	return ""
}

// diskKind tells "SSD" from "HDD" for a block device: an SSD doesn't rotate
// or accepts TRIM; virtual disks (vda, xvda) claim to rotate even on flash,
// so without TRIM they stay unknown (""), like anything unreadable.
func diskKind(device string) string {
	if device == "" {
		return ""
	}
	if p, err := filepath.EvalSymlinks(device); err == nil {
		device = p // /dev/mapper/vg-root → /dev/dm-0
	}
	name := filepath.Base(device)
	dir := filepath.Join(sysBlock, name)
	if fileExists(filepath.Join(dir, "partition")) {
		if p, err := filepath.EvalSymlinks(dir); err == nil {
			dir = filepath.Dir(p) // vdb1 → vdb: only whole disks have queue/
		}
	}
	read := func(f string) string {
		data, _ := os.ReadFile(filepath.Join(dir, "queue", f))
		return strings.TrimSpace(string(data))
	}
	rotational, discard := read("rotational"), read("discard_max_bytes")
	switch {
	case rotational == "0", discard != "" && discard != "0":
		return "SSD"
	case rotational == "1" && !strings.HasPrefix(name, "vd") && !strings.HasPrefix(name, "xvd"):
		return "HDD"
	}
	return ""
}

// serverSpecs is what the server is, for the menu title: "Ryzen 7 7800X3D",
// "12 cores", "4GB RAM", "512GB SSD" (the root filesystem). Parts that
// can't be read are left out.
func serverSpecs() []string {
	parts := []string{cpuModel(), plural(runtime.NumCPU(), "core")}
	if data, err := os.ReadFile(procMeminfo); err == nil {
		if total, _, err := parseMeminfo(string(data)); err == nil {
			parts = append(parts, compactSize(installedRAM(float64(total)))+" RAM")
		}
	}
	if d, err := diskUsage("/"); err == nil {
		disk := compactSize(float64(d.Total))
		if data, err := os.ReadFile(procMounts); err == nil {
			if kind := diskKind(rootDevice(parseMounts(string(data)))); kind != "" {
				disk += " " + kind
			}
		}
		parts = append(parts, disk)
	}
	return parts
}
