package main

import (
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

func TestHumanBytesAndPercent(t *testing.T) {
	for n, want := range map[uint64]string{512: "512B", 1536: "1.5K", 21_582_000_000: "20.1G", 3 << 40: "3.0T"} {
		if got := humanBytes(n); got != want {
			t.Errorf("humanBytes(%d) = %s, want %s", n, got, want)
		}
	}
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
		Disks:  []Disk{{Mount: "/", Avail: 10 << 30, UsedPct: 95}},
		Units:  []string{"a<b>.service"},
		Reboot: true, RebootPkgs: []string{"linux-image"},
		HasF2B: true, F2B: fail2banInfo{Current: 1, Total: 9},
	}
	plain := renderStatus(s, plainFmt, 90)
	want := "uptime   3h 0m\nload     0.1 of 2 cores · ok\nmemory   3.0G of 4.0G · 75%\n/        95% · 10.0G free ▲\nunits    ✗ a<b>.service\nreboot   ↯ required\nbans     1 now · 9 total"
	if plain != want {
		t.Errorf("plain:\n%s", plain)
	}
	html := renderStatus(s, htmlFmt, 90)
	if !strings.HasPrefix(html, "<pre>uptime") || !strings.Contains(html, "✗ a&lt;b&gt;.service") || strings.Contains(html, "docker") {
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
