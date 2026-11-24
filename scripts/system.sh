#!/bin/bash
set -e

SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
. "$SCRIPT_DIR/lib/common.sh"

SWAP_FILE=/swapfile
SYSCTL_FILE=/etc/sysctl.d/99-dotfiles-server.conf
HARDENING_FILE=/etc/sysctl.d/90-dotfiles-server-hardening.conf
JOURNALD_FILE=/etc/systemd/journald.conf.d/99-dotfiles-server.conf
CLOUD_INIT_FILE=/etc/cloud/cloud.cfg.d/99-dotfiles-server.cfg
LOCALE=en_US.UTF-8
MOTD_SCRIPT=/etc/update-motd.d/20-dotfiles-server
# Distribution MOTD parts replaced by ours: banners, ads, help links,
# sysinfo and update counts (ours shows them), Ubuntu Pro/ESM notices.
MOTD_DISABLE=(00-header 10-help-text 10-uname 50-landscape-sysinfo 50-motd-news
   60-unminimize 80-livepatch 85-fwupd 88-esm-announce 90-updates-available
   91-contract-ua-esm-status 98-reboot-required)

has_locale() { locale -a 2>/dev/null | grep -qix 'en_US\.utf-\?8'; }

# ── Timezone ───────────────────────────────────────────────
setup_timezone() {
   local choice
   echo "🕐 Timezone (current: $(timedatectl show --property=Timezone --value 2>/dev/null || echo unknown))"
   if [ -z "${TIMEZONE+x}" ] && [ "$NONINTERACTIVE" != 1 ]; then
      echo "   1) Europe/Moscow  2) Europe/London    3) Europe/Berlin"
      echo "   4) America/New_York  5) America/Los_Angeles  6) Asia/Tokyo"
      echo "   7) UTC  8) Custom"
      read -rp "   Select [1-8] (Enter to skip): " choice || choice=""
      case "$choice" in
         1) TIMEZONE="Europe/Moscow" ;;
         2) TIMEZONE="Europe/London" ;;
         3) TIMEZONE="Europe/Berlin" ;;
         4) TIMEZONE="America/New_York" ;;
         5) TIMEZONE="America/Los_Angeles" ;;
         6) TIMEZONE="Asia/Tokyo" ;;
         7) TIMEZONE="UTC" ;;
         8) read -rp "   Timezone (e.g. Europe/Paris): " TIMEZONE || TIMEZONE="" ;;
         *) TIMEZONE="" ;;
      esac
   fi

   if [ -z "${TIMEZONE:-}" ]; then
      echo "   ⏭️  Skipped"
      return 0
   fi
   # Minimal images ship without zoneinfo.
   apt_install tzdata
   if [ ! -f "/usr/share/zoneinfo/$TIMEZONE" ]; then
      err "Unknown timezone: $TIMEZONE (see timedatectl list-timezones)"
      return 1
   else
      sudo timedatectl set-timezone "$TIMEZONE"
      echo "   ✅ Timezone set to $TIMEZONE"
   fi
}

# ── Hostname ───────────────────────────────────────────────
setup_hostname() {
   local current short
   current=$(hostname)
   echo "🏷️  Hostname (current: $current)"
   ask NEW_HOSTNAME "   New hostname (Enter to keep)"

   if [ -z "$NEW_HOSTNAME" ] || [ "$NEW_HOSTNAME" = "$current" ]; then
      echo "   ⏭️  Kept $current"
      return 0
   fi
   # RFC 1123 labels; also keeps sed below free of special characters.
   if [[ ! "$NEW_HOSTNAME" =~ ^[A-Za-z0-9]([A-Za-z0-9-]{0,61}[A-Za-z0-9])?(\.[A-Za-z0-9]([A-Za-z0-9-]{0,61}[A-Za-z0-9])?)*$ ]]; then
      err "Invalid hostname: $NEW_HOSTNAME (letters, digits, '-', dot-separated)"
      return 1
   fi

   sudo hostnamectl set-hostname "$NEW_HOSTNAME"
   short=${NEW_HOSTNAME%%.*}
   [ "$short" = "$NEW_HOSTNAME" ] && short=""
   if grep -qE '^127\.0\.1\.1[[:space:]]' /etc/hosts; then
      sudo sed -i -E "s/^127\.0\.1\.1[[:space:]].*/127.0.1.1\t$NEW_HOSTNAME${short:+ $short}/" /etc/hosts
   else
      printf '127.0.1.1\t%s%s\n' "$NEW_HOSTNAME" "${short:+ $short}" | sudo tee -a /etc/hosts >/dev/null
   fi
   # cloud-init would put the provider's hostname back on the next boot.
   if [ -d /etc/cloud/cloud.cfg.d ]; then
      printf '# Managed by dotfiles-server: hostname set by scripts/system.sh\npreserve_hostname: true\nmanage_etc_hosts: false\n' |
         sudo tee "$CLOUD_INIT_FILE" >/dev/null
   fi
   echo "   ✅ Hostname set to $NEW_HOSTNAME"
}

# ── Swap ───────────────────────────────────────────────────
create_swapfile() {
   local mb=$1
   if swapon --show=NAME --noheadings 2>/dev/null | grep -qx "$SWAP_FILE"; then
      sudo swapoff "$SWAP_FILE"
   fi
   # fallocate never shrinks an existing file — start from scratch.
   sudo rm -f "$SWAP_FILE"
   echo "   Creating ${mb}M swap at $SWAP_FILE..."
   if ! { sudo fallocate -l "${mb}M" "$SWAP_FILE" && sudo chmod 600 "$SWAP_FILE" &&
      sudo mkswap "$SWAP_FILE" >/dev/null && sudo swapon "$SWAP_FILE"; } 2>/dev/null; then
      # Some filesystems reject fallocate'd swap files ("has holes").
      sudo rm -f "$SWAP_FILE"
      if ! { sudo dd if=/dev/zero of="$SWAP_FILE" bs=1M count="$mb" status=progress &&
         sudo chmod 600 "$SWAP_FILE" && sudo mkswap "$SWAP_FILE" >/dev/null &&
         sudo swapon "$SWAP_FILE"; }; then
         sudo rm -f "$SWAP_FILE"
         err "Could not create swap at $SWAP_FILE"
         return 1
      fi
   fi

   # Persist: drop entries commented out by earlier recreations, add ours.
   sudo sed -i -E "\|^# ${SWAP_FILE}[[:space:]]|d" /etc/fstab
   if ! grep -qE "^${SWAP_FILE}[[:space:]]" /etc/fstab; then
      echo "$SWAP_FILE none swap sw 0 0" | sudo tee -a /etc/fstab >/dev/null
   fi

   # /etc/sysctl.conf is not read on Debian 13 — use sysctl.d.
   sudo install -d -m 755 /etc/sysctl.d
   echo 'vm.swappiness=10' | sudo tee "$SYSCTL_FILE" >/dev/null
   sudo sysctl -q -w vm.swappiness=10
}

setup_swap() {
   local ram_mb suggested mb free_mb current_mb=0 recreate=0
   ram_mb=$(free -m | awk '/^Mem:/{print $2}')
   suggested=$((ram_mb < 4096 ? ram_mb : 4096))
   echo "💾 Swap (RAM: ${ram_mb}M)"

   # Containers (LXC, OpenVZ) can't swapon; the host decides.
   if in_container; then
      echo "   ⏭️  Container ($(systemd-detect-virt --container)) — swap is managed by the host"
      return 0
   fi

   if [ -n "$(swapon --show --noheadings 2>/dev/null)" ]; then
      swapon --show | sed 's/^/   /'
      ask_yn SWAP_RECREATE "   Recreate swap?" n
      if [ "$SWAP_RECREATE" != 1 ]; then
         echo "   ⏭️  Skipped"
         return 0
      fi
      recreate=1
   fi

   ask SWAP_MB "   Swap size in MB (Enter to skip, recommended: $suggested)"
   mb=${SWAP_MB:-}
   if [[ "$mb" =~ ^([0-9]+)[Gg]$ ]]; then
      mb=$((BASH_REMATCH[1] * 1024))
   fi
   mb=${mb%[Mm]}
   if [ -z "$mb" ] || [ "$mb" = 0 ]; then
      echo "   ⏭️  Skipped"
      return 0
   fi
   if [[ ! "$mb" =~ ^[0-9]+$ ]]; then
      err "Invalid swap size: $SWAP_MB (use MB, e.g. 2048, or 2G)"
      return 1
   fi
   if [ -f "$SWAP_FILE" ]; then
      current_mb=$(($(stat -c %s "$SWAP_FILE") / 1024 / 1024))
   fi
   if [ "$current_mb" = "$mb" ] && swapon --show=NAME --noheadings | grep -qx "$SWAP_FILE" &&
      [ "$(swapon --show --noheadings | wc -l)" = 1 ]; then
      echo "   ✅ $SWAP_FILE is already ${mb}M"
      return 0
   fi
   # The old swap file is removed first, so its space counts as free.
   free_mb=$(($(df -Pm / | awk 'NR == 2 {print $4}') + current_mb))
   if [ "$free_mb" -lt $((mb + 512)) ]; then
      err "Not enough disk space for ${mb}M swap (${free_mb}M available on /)"
      return 1
   fi

   if [ "$recreate" = 1 ]; then
      sudo swapoff -a
      # disable old swap entries in fstab so stale ones don't break boot
      sudo sed -i -E '/^[[:space:]]*[^#[:space:]]+[[:space:]]+none[[:space:]]+swap[[:space:]]/s/^/# /' /etc/fstab
   fi
   create_swapfile "$mb"
   echo "   ✅ Swap:"
   swapon --show | sed 's/^/   /'
}

# ── Locale ─────────────────────────────────────────────────
setup_locale() {
   echo "🌐 Locale $LOCALE"
   if has_locale; then
      echo "   ✅ Already available"
      return 0
   fi
   apt_install locales
   if [ -f /etc/locale.gen ]; then
      sudo sed -i -E 's/^#[[:space:]]*(en_US\.UTF-8 UTF-8)/\1/' /etc/locale.gen
   fi
   if ! grep -q '^en_US.UTF-8 UTF-8' /etc/locale.gen 2>/dev/null; then
      echo 'en_US.UTF-8 UTF-8' | sudo tee -a /etc/locale.gen >/dev/null
   fi
   sudo locale-gen >/dev/null
   echo "   ✅ Generated"
}

# ── Time sync ──────────────────────────────────────────────
ntp_daemon() {
   local svc
   for svc in chrony chronyd ntpsec ntp openntpd; do
      if systemctl is-active --quiet "$svc" 2>/dev/null; then
         echo "$svc"
         return 0
      fi
   done
   return 1
}

# Containers (LXC VPS, Docker) take their clock from the host;
# systemd-timesyncd does not even start there.
in_container() { systemd-detect-virt --container --quiet 2>/dev/null; }

setup_timesync() {
   local daemon
   echo "🕰️  Time sync"
   if in_container; then
      echo "   ⏭️  Container ($(systemd-detect-virt --container)) — the host keeps the clock"
      return 0
   fi
   if daemon=$(ntp_daemon); then
      echo "   ✅ $daemon is running"
      return 0
   fi
   if ! systemctl cat systemd-timesyncd.service >/dev/null 2>&1; then
      apt_install systemd-timesyncd
   fi
   sudo timedatectl set-ntp true
   echo "   ✅ NTP enabled (systemd-timesyncd)"
}

# ── Kernel hardening ───────────────────────────────────────
# Network: no ICMP redirects or source routing (route hijacking on shared
# networks). Kernel: pointers, dmesg and other processes' memory (ptrace) out
# of reach of ordinary users, no core dumps of setuid programs, no tricks
# with files in world-writable directories. ip_forward, rp_filter and
# accept_ra stay as they are: Docker, Tailscale and IPv6 clouds need them.
write_hardening() {
   cat <<'EOF'
# Managed by dotfiles-server (scripts/system.sh)
net.ipv4.conf.all.accept_redirects = 0
net.ipv4.conf.default.accept_redirects = 0
net.ipv4.conf.all.secure_redirects = 0
net.ipv4.conf.default.secure_redirects = 0
net.ipv6.conf.all.accept_redirects = 0
net.ipv6.conf.default.accept_redirects = 0
net.ipv4.conf.all.send_redirects = 0
net.ipv4.conf.default.send_redirects = 0
net.ipv4.conf.all.accept_source_route = 0
net.ipv4.conf.default.accept_source_route = 0
net.ipv6.conf.all.accept_source_route = 0
net.ipv6.conf.default.accept_source_route = 0
net.ipv4.tcp_syncookies = 1
net.ipv4.icmp_echo_ignore_broadcasts = 1
net.ipv4.icmp_ignore_bogus_error_responses = 1
kernel.kptr_restrict = 2
kernel.dmesg_restrict = 1
kernel.yama.ptrace_scope = 1
kernel.unprivileged_bpf_disabled = 1
fs.suid_dumpable = 0
fs.protected_symlinks = 1
fs.protected_hardlinks = 1
fs.protected_fifos = 2
fs.protected_regular = 2
EOF
}

setup_hardening() {
   echo "🛡️  Kernel and network hardening (sysctl)"
   if in_container; then
      echo "   ⏭️  Container ($(systemd-detect-virt --container)) — the host's kernel settings apply"
      return 0
   fi
   sudo install -d -m 755 /etc/sysctl.d
   write_hardening | sudo tee "$HARDENING_FILE" >/dev/null
   # A key this kernel lacks (no Yama, no IPv6) is not a reason to stop.
   if ! sudo sysctl -q -p "$HARDENING_FILE" >/dev/null 2>&1; then
      warn "Some settings are not supported by this kernel (sudo sysctl -p $HARDENING_FILE)"
   fi
   echo "   ✅ $HARDENING_FILE"
}

# ── Journald ───────────────────────────────────────────────
setup_journald() {
   local max=${JOURNAL_MAX_USE:-500M} conf
   echo "📜 Journald size limit"
   if [[ ! "$max" =~ ^[0-9]+[KMG]$ ]]; then
      err "Invalid JOURNAL_MAX_USE: $max (e.g. 500M, 1G)"
      return 1
   fi
   conf=$(printf '# Managed by dotfiles-server\n[Journal]\nSystemMaxUse=%s' "$max")
   if [ "$(cat "$JOURNALD_FILE" 2>/dev/null)" != "$conf" ]; then
      sudo install -d -m 755 /etc/systemd/journald.conf.d
      printf '%s\n' "$conf" | sudo tee "$JOURNALD_FILE" >/dev/null
      sudo systemctl restart systemd-journald
   fi
   echo "   ✅ SystemMaxUse=$max"
}

# ── MOTD ───────────────────────────────────────────────────
# One short summary on SSH login instead of the distribution's banners:
# host, uptime, load, memory, disk, containers, last backup, updates and
# problems (reboot required, failed units, full disks).
setup_motd() {
   local part
   echo "👋 Login message (MOTD)"
   ask_yn MOTD "   Replace the login message with a short server summary?" y
   if [ "$MOTD" != 1 ]; then
      echo "   ⏭️  Skipped"
      return 0
   fi
   sudo install -d -m 755 /etc/update-motd.d
   sudo install -m 755 "$DFS_ROOT/scripts/motd/20-dotfiles-server" "$MOTD_SCRIPT"
   for part in "${MOTD_DISABLE[@]}"; do
      if [ -x "/etc/update-motd.d/$part" ]; then
         sudo chmod -x "/etc/update-motd.d/$part"
      fi
   done
   # Debian's static license text; the original stays in /etc/motd.orig.
   if [ -s /etc/motd ] && grep -q 'free software' /etc/motd; then
      [ -e /etc/motd.orig ] || sudo cp /etc/motd /etc/motd.orig
      sudo truncate -s 0 /etc/motd
   fi
   # Ubuntu fetches MOTD news (ads) in the background.
   if [ -f /etc/default/motd-news ]; then
      sudo sed -i 's/^ENABLED=.*/ENABLED=0/' /etc/default/motd-news
      sudo systemctl disable --now motd-news.timer >/dev/null 2>&1 || true
   fi
   echo "   ✅ $MOTD_SCRIPT (preview: dfs motd)"
}

# Effective values, not just the file: a later sysctl.d file may override ours.
verify_hardening() {
   local key value now off=()
   if in_container; then
      return 0
   fi
   if [ ! -f "$HARDENING_FILE" ]; then
      fail "kernel hardening is not configured ($HARDENING_FILE)"
      return 0
   fi
   while IFS=' =' read -r key value; do
      case "$key" in '' | \#*) continue ;; esac
      now=$(sysctl -n "$key" 2>/dev/null) || continue
      [ "$now" = "$value" ] || off+=("$key=$now")
   done < <(write_hardening)
   if [ ${#off[@]} -eq 0 ]; then
      pass "kernel hardening is in effect ($HARDENING_FILE)"
   else
      fail "kernel hardening overridden: ${off[*]} (sudo sysctl --system)"
   fi
}

apply() {
   echo "⚙️  System configuration..."
   echo ""
   setup_timezone
   echo ""
   setup_hostname
   echo ""
   setup_swap
   echo ""
   setup_locale
   echo ""
   setup_timesync
   echo ""
   setup_hardening
   echo ""
   setup_journald
   echo ""
   setup_motd
}

verify() {
   local daemon synced
   section "🔍 System"
   echo "   🕐 Timezone:  $(timedatectl show --property=Timezone --value 2>/dev/null || echo unknown)"
   echo "   🏷️  Hostname:  $(hostname)"
   echo ""

   if getent hosts "$(hostname)" >/dev/null; then
      pass "hostname $(hostname) resolves"
   else
      fail "hostname $(hostname) does not resolve (check /etc/hosts)"
   fi

   if [ -n "$(swapon --show --noheadings 2>/dev/null)" ]; then
      pass "swap: $(swapon --show=NAME,SIZE --noheadings | awk '{print $1 " " $2}' | paste -sd, -), swappiness $(sysctl -n vm.swappiness)"
   else
      info "no swap configured"
   fi

   if has_locale; then
      pass "locale $LOCALE is available"
   else
      fail "locale $LOCALE is missing"
   fi

   if in_container; then
      pass "time sync: managed by the host ($(systemd-detect-virt --container) container)"
   elif daemon=$(ntp_daemon); then
      pass "time sync: $daemon"
   elif [ "$(timedatectl show --property=NTP --value 2>/dev/null)" = yes ]; then
      synced=$(timedatectl show --property=NTPSynchronized --value 2>/dev/null || true)
      pass "time sync: systemd-timesyncd (synchronized: ${synced:-unknown})"
   else
      fail "no NTP time sync is active"
   fi

   verify_hardening

   if [ -f "$JOURNALD_FILE" ]; then
      pass "journald limit: $(awk -F= '/^SystemMaxUse=/{print $2}' "$JOURNALD_FILE") ($(journalctl --disk-usage 2>/dev/null | grep -oE '[0-9.]+[KMGT]?B?' | head -1) used)"
   else
      fail "journald size limit is not configured"
   fi

   if [ -x "$MOTD_SCRIPT" ]; then
      if cmp -s "$MOTD_SCRIPT" "$DFS_ROOT/scripts/motd/20-dotfiles-server"; then
         pass "login summary: $MOTD_SCRIPT"
      else
         fail "$MOTD_SCRIPT differs from the repo (re-run: bash scripts/system.sh)"
      fi
   else
      info "login summary (MOTD) is not installed"
   fi

   check_summary
}

run_main "$@"
