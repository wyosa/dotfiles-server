package main

import (
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"
)

func TestParseMountsAndRealMounts(t *testing.T) {
	data := `/dev/sda1 / ext4 rw,relatime 0 0
proc /proc proc rw 0 0
overlay /var/lib/docker/overlay2/x/merged overlay rw 0 0
/dev/sda1 /tmp ext4 rw 0 0
/dev/sdb1 /mnt/my\040disk xfs rw 0 0
/dev/nvme0n1p2 /data btrfs rw,subvol=/data 0 0
/dev/nvme0n1p2 /home btrfs rw,subvol=/home 0 0
/dev/sdc1 /boot/efi vfat rw 0 0
/dev/sdd1 /srv/www/static ext4 rw 0 0
/dev/sdd1 /srv ext4 rw 0 0
`
	got := realMounts(parseMounts(data))
	var mounts []string
	for _, m := range got {
		mounts = append(mounts, m.Mount)
	}
	want := []string{"/", "/mnt/my disk", "/data", "/srv"}
	if !reflect.DeepEqual(mounts, want) {
		t.Errorf("mounts = %q, want %q", mounts, want)
	}
}

func TestUnescapeMount(t *testing.T) {
	for in, want := range map[string]string{`/a\040b`: "/a b", `/x\134y`: `/x\y`, `/end\04`: `/end\04`, "/plain": "/plain"} {
		if got := unescapeMount(in); got != want {
			t.Errorf("unescapeMount(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestParseMeminfo(t *testing.T) {
	total, avail, err := parseMeminfo("MemTotal:        4000000 kB\nMemFree:  100 kB\nMemAvailable:    1000000 kB\n")
	if err != nil || total != 4000000*1024 || avail != 1000000*1024 {
		t.Errorf("total=%d avail=%d err=%v", total, avail, err)
	}
	if _, _, err := parseMeminfo("MemTotal: 1 kB\n"); err == nil {
		t.Error("expected error without MemAvailable")
	}
}

func TestParseUptimeAndLoad(t *testing.T) {
	d, err := parseUptime("93784.52 180000.00\n")
	if err != nil || formatDuration(d) != "1d 2h" {
		t.Errorf("uptime %v %v", formatDuration(d), err)
	}
	load, err := parseLoadavg("0.12 0.08 0.05 1/234 5678\n")
	if err != nil || load != [3]string{"0.12", "0.08", "0.05"} {
		t.Errorf("load %v %v", load, err)
	}
}

func TestParseFailedUnits(t *testing.T) {
	out := "nginx.service loaded failed failed A high performance web server\n● foo.timer loaded failed failed Foo\n\n"
	want := []string{"nginx.service", "foo.timer"}
	if got := parseFailedUnits(out); !reflect.DeepEqual(got, want) {
		t.Errorf("got %q", got)
	}
	if got := parseFailedUnits(""); len(got) != 0 {
		t.Errorf("empty output gave %q", got)
	}
}

func TestParseFail2ban(t *testing.T) {
	out := "Status for the jail: sshd\n|- Filter\n|  |- Currently failed:\t3\n|  |- Total failed:\t40\n|  `- Journal matches:\t_SYSTEMD_UNIT=sshd.service + _COMM=sshd\n`- Actions\n   |- Currently banned:\t2\n   |- Total banned:\t57\n   `- Banned IP list:\t1.2.3.4 2001:db8::1\n"
	info, err := parseFail2ban(out)
	if err != nil || info.Current != 2 || info.Total != 57 || !reflect.DeepEqual(info.IPs, []string{"1.2.3.4", "2001:db8::1"}) {
		t.Errorf("info=%+v err=%v", info, err)
	}
	empty, err := parseFail2ban(strings.Replace(out, "1.2.3.4 2001:db8::1", "", 1))
	if err != nil || len(empty.IPs) != 0 {
		t.Errorf("empty list: %+v %v", empty, err)
	}
	if _, err := parseFail2ban("ERROR  NOK: ('sshd',)"); err == nil {
		t.Error("expected error")
	}
}

func TestUsedPercent(t *testing.T) {
	if usedPercent(901, 99) != 91 || usedPercent(0, 0) != 0 || usedPercent(1, 999) != 1 {
		t.Error("usedPercent")
	}
}

func TestFormatDuration(t *testing.T) {
	for d, want := range map[time.Duration]string{
		45 * time.Second:            "45s",
		3 * time.Minute:             "3m",
		2*time.Hour + 5*time.Minute: "2h 5m",
		50 * time.Hour:              "2d 2h",
	} {
		if got := formatDuration(d); got != want {
			t.Errorf("formatDuration(%s) = %s, want %s", d, got, want)
		}
	}
}

func TestRenderStatusPlain(t *testing.T) {
	s := statusInfo{
		Uptime: 3 * time.Hour, Load: [3]string{"0.1", "0.2", "0.3"}, CPUs: 2,
		MemTotal: 4 << 30, MemAvail: 1 << 30,
		Disks:  []Disk{{Mount: "/", Total: 200 << 30, Used: 190 << 30, Avail: 10 << 30, UsedPct: 95}},
		Units:  []string{"a<b>.service"},
		Reboot: true,
		HasF2B: true, F2B: fail2banInfo{Current: 1, Total: 9},
	}
	plain := renderStatus(s, plainFmt, 90)
	want := "uptime   3h 0m\nload     0.1 of 2 cores · ok\nmemory   3.0/4GB · 75%\n/        190/200GB · 95% ▲\nunits    ✗ a<b>.service\nreboot   ↯ required\nbans     1 now · 9 total"
	if plain != want {
		t.Errorf("plain:\n%s", plain)
	}
	html := renderStatus(s, htmlFmt, 90)
	if !strings.HasPrefix(html, "<code>uptime") || !strings.Contains(html, "✗ a&lt;b&gt;.service") || strings.Contains(html, "docker") {
		t.Errorf("html:\n%s", html)
	}
}

func TestLoadVerdict(t *testing.T) {
	for _, c := range []struct {
		load string
		cpus int
		want string
	}{
		{"0.42", 4, "0.4 of 4 cores · ok"},
		{"4.00", 4, "4.0 of 4 cores · busy"},
		{"9.1", 4, "9.1 of 4 cores · overloaded"},
		{"1.5", 1, "1.5 of 1 core · busy"},
		{"n/a", 4, "n/a"},
	} {
		if got := loadVerdict(c.load, c.cpus); got != c.want {
			t.Errorf("loadVerdict(%s, %d) = %q, want %q", c.load, c.cpus, got, c.want)
		}
	}
}

func TestPrettyCPU(t *testing.T) {
	for in, want := range map[string]string{
		"AMD Ryzen 7 7800X3D 8-Core Processor":          "Ryzen 7 7800X3D",
		"AMD Ryzen 9 5950X 16-Core Processor":           "Ryzen 9 5950X",
		"AMD Ryzen 5 PRO 4650G with Radeon Graphics":    "Ryzen 5 PRO 4650G",
		"AMD Ryzen 7 7840HS w/ Radeon 780M Graphics":    "Ryzen 7 7840HS",
		"AMD EPYC 7763 64-Core Processor":               "EPYC 7763",
		"AMD EPYC-Rome Processor":                       "EPYC-Rome",
		"Intel(R) Xeon(R) CPU E5-2680 v4 @ 2.40GHz":     "Xeon E5-2680 v4",
		"Intel(R) Xeon(R) Platinum 8375C CPU @ 2.90GHz": "Xeon Platinum 8375C",
		"Intel Xeon Processor (Skylake, IBRS, no TSX)":  "Xeon Skylake",
		"Intel(R) Core(TM) i7-8700 CPU @ 3.20GHz":       "Core i7-8700",
		"13th Gen Intel(R) Core(TM) i9-13900K":          "Core i9-13900K",
		"Intel(R) Core(TM) Ultra 7 155H":                "Core Ultra 7 155H",
		"Intel(R) Celeron(R) N5105 @ 2.00GHz":           "Celeron N5105",
		"QEMU Virtual CPU version 2.5+":                 "QEMU vCPU",
		"Common KVM processor":                          "KVM vCPU",
		"Neoverse-N1":                                   "Neoverse-N1",
	} {
		if got := prettyCPU(in); got != want {
			t.Errorf("prettyCPU(%q) = %q, want %q", in, got, want)
		}
	}
	if got := parseCPUInfoModel("processor\t: 0\nvendor_id\t: AuthenticAMD\nmodel name\t: AMD Ryzen 7 7800X3D 8-Core Processor\n"); got != "AMD Ryzen 7 7800X3D 8-Core Processor" {
		t.Errorf("cpuinfo model = %q", got)
	}
	if got := parseCPUInfoModel("processor\t: 0\nBogoMIPS\t: 48.00\nCPU implementer\t: 0x61\n"); got != "" {
		t.Errorf("arm cpuinfo model = %q", got)
	}
	for out, want := range map[string]string{
		"Architecture:  aarch64\nVendor ID:     ARM\nModel name:    Neoverse-N1\n":                  "Neoverse-N1",
		"Architecture:                aarch64\nVendor ID:                   Apple\nModel name: -\n": "Apple Silicon",
		"Architecture:  aarch64\nVendor ID:     Cavium\nModel name:    -\n":                         "Cavium aarch64",
	} {
		if got := parseLscpuModel(out); got != want {
			t.Errorf("lscpu model = %q, want %q", got, want)
		}
	}
}

func TestRAMSize(t *testing.T) {
	gib := uint64(1 << 30)
	for total, want := range map[uint64]string{
		3900 << 20: "4GB", 12303924 << 10: "12GB", 7800 << 20: "8GB", 63 * gib: "64GB", 1900 << 20: "2GB",
		10 * gib: "10GB", 970 << 20: "1GB", 300 << 20: "300MB",
	} {
		if got := compactSize(installedRAM(float64(total))); got != want {
			t.Errorf("installedRAM(%d MB) = %q, want %q", total>>20, got, want)
		}
	}
	if got := compactSize(1.8 * (1 << 40)); got != "1.8TB" {
		t.Errorf("compactSize = %q", got)
	}
}

// The disk under "/" (or, in a container, under its first real mount) is an
// SSD when it doesn't rotate or takes TRIM; a virtual disk without TRIM is
// unknown, a physical rotating one an HDD.
func TestDiskKind(t *testing.T) {
	sys := t.TempDir()
	disk := func(name, rotational, discard string, parts ...string) {
		dev := filepath.Join(sys, "devices", name)
		if err := os.MkdirAll(filepath.Join(dev, "queue"), 0o755); err != nil {
			t.Fatal(err)
		}
		_ = os.WriteFile(filepath.Join(dev, "queue", "rotational"), []byte(rotational+"\n"), 0o644)
		_ = os.WriteFile(filepath.Join(dev, "queue", "discard_max_bytes"), []byte(discard+"\n"), 0o644)
		_ = os.Symlink(dev, filepath.Join(sys, name))
		for _, p := range parts {
			_ = os.MkdirAll(filepath.Join(dev, p), 0o755)
			_ = os.WriteFile(filepath.Join(dev, p, "partition"), []byte("1\n"), 0o644)
			_ = os.Symlink(filepath.Join(dev, p), filepath.Join(sys, p))
		}
	}
	disk("vdb", "1", "2199023255040", "vdb1")
	disk("vda", "1", "0", "vda1")
	disk("sda", "1", "0", "sda2")
	disk("nvme0n1", "0", "2199023255040", "nvme0n1p2")
	old := sysBlock
	sysBlock = sys
	defer func() { sysBlock = old }()
	for dev, want := range map[string]string{
		"/dev/vdb1": "SSD", "/dev/vda1": "", "/dev/sda2": "HDD", "/dev/nvme0n1p2": "SSD", "/dev/nvme0n1": "SSD", "/dev/sdz9": "", "": "",
	} {
		if got := diskKind(dev); got != want {
			t.Errorf("diskKind(%q) = %q, want %q", dev, got, want)
		}
	}
	container := parseMounts("overlay / overlay rw 0 0\nproc /proc proc rw 0 0\n/dev/vdb1 /etc/hosts btrfs rw 0 0\n")
	if got := rootDevice(container); got != "/dev/vdb1" {
		t.Errorf("container root = %q", got)
	}
	if got := rootDevice(parseMounts("/dev/sda2 / ext4 rw 0 0\n/dev/sdb1 /data ext4 rw 0 0\n")); got != "/dev/sda2" {
		t.Errorf("root = %q", got)
	}
	if got := rootDevice(parseMounts("rpool/ROOT/ubuntu / zfs rw 0 0\n")); got != "" {
		t.Errorf("zfs root = %q", got)
	}
}

// Systemd escapes ("\x2d") are part of real unit names; a leading "-" or a
// shell character is not.
func TestValidUnit(t *testing.T) {
	for u, want := range map[string]bool{
		`systemd-fsck@dev-disk-by\x2duuid-1234.service`: true, `mnt-data\x20disk.mount`: true, "nginx.service": true,
		"-nginx.service": false, "nginx;reboot": false, "a b.service": false, "": false,
	} {
		if got := validUnit(u); got != want {
			t.Errorf("validUnit(%q) = %v", u, got)
		}
	}
}

// Command output keeps only its end beyond the limit.
func TestTailBuffer(t *testing.T) {
	b := &tailBuffer{max: 5}
	for _, p := range []string{"ab", "cd", "efg", "h"} {
		_, _ = b.Write([]byte(p))
	}
	if got := b.String(); got != "defgh" {
		t.Errorf("tail = %q", got)
	}
	_, _ = b.Write([]byte("0123456789"))
	if got := b.String(); got != "56789" {
		t.Errorf("big write = %q", got)
	}
}

func TestIsPublic(t *testing.T) {
	for ip, want := range map[string]bool{
		"203.0.113.5": true, "8.8.8.8": true, "2001:4860:4860::8888": true,
		"192.168.215.2": false, "10.1.2.3": false, "172.16.0.1": false, "100.101.102.103": false,
		"127.0.0.1": false, "169.254.1.1": false, "fd7a:115c:a1e0::1": false, "fe80::1": false,
	} {
		if got := isPublic(net.ParseIP(ip)); got != want {
			t.Errorf("isPublic(%s) = %v", ip, got)
		}
	}
}

// Behind NAT the menu shows the address the Internet sees, asked once and
// kept; a server with a public address of its own asks nobody.
func TestServerIP(t *testing.T) {
	asked := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		asked++
		fmt.Fprint(w, "fl=123\nh=1.1.1.1\nip=203.0.113.77\nts=1\n")
	}))
	defer srv.Close()
	if got, err := lookupPublicIP(srv.URL); err != nil || got != "203.0.113.77" {
		t.Fatalf("lookup = %q, %v", got, err)
	}
	if _, err := lookupPublicIP(srv.URL + "/missing\x00"); err == nil {
		t.Error("a bad URL must fail")
	}

	old := publicIPURL
	publicIPURL = srv.URL
	defer func() {
		publicIPURL = old
		publicIP.ip, publicIP.next = "", time.Time{}
	}()
	asked = 0
	local := localIP()
	if ip := net.ParseIP(local); ip != nil && isPublic(ip) {
		if serverIP() != local || asked != 0 {
			t.Errorf("a public local address is shown as it is, without asking")
		}
		return
	}
	if got := serverIP(); got != "203.0.113.77" {
		t.Errorf("behind NAT: %q", got)
	}
	serverIP()
	if asked != 1 {
		t.Errorf("asked %d times, want once (cached)", asked)
	}
}
