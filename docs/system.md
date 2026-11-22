# System

```bash
bash scripts/system.sh
```

| | |
|---|---|
| timezone | menu or `TIMEZONE` |
| hostname | `NEW_HOSTNAME`; `/etc/hosts` updated, cloud-init keeps it after reboots |
| swap | `/swapfile` of `SWAP_MB` (suggested: RAM size, at most 4 GB), swappiness 10; skipped in containers |
| locale | `en_US.UTF-8` generated |
| time sync | systemd-timesyncd, unless chrony/ntp already runs |
| kernel hardening | sysctl, see below; skipped in containers |
| journald | logs capped at `JOURNAL_MAX_USE` (500M) |
| login summary | see below |

## Kernel hardening

`/etc/sysctl.d/90-dotfiles-server-hardening.conf`:

- no ICMP redirects or source routing — routes can't be hijacked from the
  local network;
- kernel pointers and `dmesg` hidden from users, `ptrace` only of own child
  processes (a compromised process can't read another's memory), no core
  dumps of setuid programs, unprivileged BPF off;
- `fs.protected_*`: no symlink, hardlink, FIFO or file tricks in
  world-writable directories.

`ip_forward`, `rp_filter` and `accept_ra` are left alone: Docker, Tailscale
and IPv6 clouds need them. `--check` compares the effective values.

## Login summary

On SSH login, instead of the distribution's banners and ads:

```
 web-1 · Ubuntu 24.04.1 LTS · up 12 d 3 h
 load 0.12 0.30 0.25 · mem 1.2G/3.8G · swap 0M/2.0G · disk / 45% (20.1G free)
 docker 5/6 running · backup 6 h ago · updates 3 (1 security)

 ↯ Reboot required (linux-image-6.8.0-50-generic)
 ✗ Failed: nginx.service — systemctl --failed
```

The problem lines appear only when there is a problem: reboot required,
failed units, disks 90 % full. Pending updates are counted at most once an
hour.

`/etc/update-motd.d/20-dotfiles-server`; the disabled distro parts keep their
files (`chmod +x` brings one back). `dfs motd` shows it again, `MOTD=0` skips
this.
