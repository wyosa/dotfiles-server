#!/bin/bash
set -e

SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
. "$SCRIPT_DIR/../lib/common.sh"

DOCKER_USER="${SUDO_USER:-$(id -un)}"
DAEMON_JSON=/etc/docker/daemon.json
PRUNE_SERVICE=/etc/systemd/system/docker-prune.service
PRUNE_TIMER=/etc/systemd/system/docker-prune.timer
# daemon.json publishes ports on 127.0.0.1 (configure_daemon)
LOCAL_PORTS_JQ='.ip == "127.0.0.1"'
# https://docs.docker.com/engine/install/ubuntu/ — "Docker Release (CE deb)"
DOCKER_KEY_FPR=9DC858229FC7DD38854AE2D88D81803C0EBFCD88

setup_repository() {
   local repo="https://download.docker.com/linux/$OS_ID"
   apt_repo_key "$repo/gpg" /etc/apt/keyrings/docker.asc "$DOCKER_KEY_FPR"
   sudo tee /etc/apt/sources.list.d/docker.sources >/dev/null <<EOF
Types: deb
URIs: $repo
Suites: $OS_CODENAME
Components: stable
Signed-By: /etc/apt/keyrings/docker.asc
EOF
   apt_update --force
}

# Running containers with ports published on any non-loopback address
# (0.0.0.0, [::] or a public IP), as "name port,port". Docker writes its own
# iptables rules, so these ports are open even when UFW denies them.
public_ports() {
   sudo docker ps --format '{{.Names}}\t{{.Ports}}' 2>/dev/null | awk -F'\t' '
      {
         n = split($2, p, ", "); out = ""
         for (i = 1; i <= n; i++) {
            if (p[i] !~ /->/ || p[i] ~ /^(127\.|\[::1\]:|::1:)/) continue
            port = p[i]; sub(/->.*/, "", port); sub(/.*:/, "", port)
            if (!seen[$1 ":" port]++) out = out (out ? "," : "") port
         }
         if (out) print $1 " " out
      }'
}

# daemon.json: log rotation (json-file logs grow without limit by default),
# live-restore (containers keep running while dockerd restarts or upgrades),
# no-new-privileges (setuid binaries in a container can't raise privileges;
# one container opts out with security_opt: [no-new-privileges=false]) and,
# optionally, 127.0.0.1 as the default address for published ports.
# Settings already in the file win; other keys are kept.
configure_daemon() {
   local current new swarm version default=y public running backup local_jq
   apt_install jq
   current=$(sudo cat "$DAEMON_JSON" 2>/dev/null || true)
   [ -n "$current" ] || current='{}'
   if ! jq -e 'type == "object"' >/dev/null 2>&1 <<<"$current"; then
      err "$DAEMON_JSON is not a JSON object — fix it and re-run"
      return 1
   fi

   echo ""
   echo "🔒 Published ports"
   echo "   Docker opens published ports in iptables itself — UFW does not filter them."
   # Configured before: the default is what was chosen then (an answer typed
   # at the prompt is not in server.env; --yes must not flip it).
   if [ "$CONFIGURED" = 1 ] && ! jq -e "$LOCAL_PORTS_JQ" >/dev/null <<<"$current"; then
      default=n
   fi
   public=$(public_ports)
   if [ -n "$public" ] && ! jq -e "$LOCAL_PORTS_JQ" >/dev/null <<<"$current"; then
      default=n
      warn "These containers are reachable from the internet now:"
      printf '      %s\n' "$public"
      echo "   With 127.0.0.1 they stay public until their network is recreated"
      echo "   (docker compose down && docker compose up -d), then become local-only"
      echo "   unless their compose files publish 0.0.0.0:PORT:PORT."
   fi
   ask_yn DOCKER_LOCAL_PORTS "   Publish ports on 127.0.0.1 by default (-p 8080:80 → local only; public: -p 0.0.0.0:443:443)?" "$default"
   # "ip" covers the default bridge; default-network-opts (Docker 24+) covers
   # every new network — including those docker compose creates.
   version=$(sudo docker version --format '{{.Server.Version}}' 2>/dev/null || echo 0)
   if [ "$DOCKER_LOCAL_PORTS" = 1 ] && ! dpkg --compare-versions "$version" ge 24; then
      warn "Docker $version applies 127.0.0.1 only to the default bridge, not to compose networks — upgrade Docker"
   fi

   swarm=$(sudo docker info --format '{{.Swarm.LocalNodeState}}' 2>/dev/null || true)
   local_jq='.ip = "127.0.0.1"'
   if dpkg --compare-versions "$version" ge 24; then
      local_jq+=' | .["default-network-opts"].bridge["com.docker.network.bridge.host_binding_ipv4"] = "127.0.0.1"'
   fi
   new=$(jq --arg local "$DOCKER_LOCAL_PORTS" --arg swarm "$swarm" "
      (if (.[\"log-driver\"] // \"json-file\") == \"json-file\" then
         .[\"log-opts\"] = ({\"max-size\": \"10m\", \"max-file\": \"3\"} + (.[\"log-opts\"] // {}))
       else . end)
      | (if \$swarm != \"active\" and (has(\"live-restore\") | not) then .[\"live-restore\"] = true else . end)
      | (if has(\"no-new-privileges\") then . else .[\"no-new-privileges\"] = true end)
      | (if \$local == \"1\" then $local_jq else
           (if .ip == \"127.0.0.1\" then del(.ip) else . end)
           | (if .[\"default-network-opts\"].bridge[\"com.docker.network.bridge.host_binding_ipv4\"]? == \"127.0.0.1\" then
                del(.[\"default-network-opts\"].bridge[\"com.docker.network.bridge.host_binding_ipv4\"])
                | (if .[\"default-network-opts\"].bridge == {} then del(.[\"default-network-opts\"].bridge) else . end)
                | (if .[\"default-network-opts\"] == {} then del(.[\"default-network-opts\"]) else . end)
              else . end)
         end)
   " <<<"$current")

   if [ "$(jq -S . <<<"$current")" = "$(jq -S . <<<"$new")" ]; then
      echo "   ✅ $DAEMON_JSON is up to date"
      return 0
   fi
   sudo install -d -m 755 /etc/docker
   backup=""
   if sudo test -f "$DAEMON_JSON"; then
      sudo cp -p "$DAEMON_JSON" "$DAEMON_JSON.bak"
      backup=" (old one: $DAEMON_JSON.bak)"
   fi
   printf '%s\n' "$new" | sudo tee "$DAEMON_JSON.new" >/dev/null
   # dockerd --validate exists since Docker 23
   if sudo dockerd --help 2>&1 | grep -q -- '--validate' &&
      ! sudo dockerd --validate --config-file "$DAEMON_JSON.new" >/dev/null 2>&1; then
      err "dockerd rejects the new config: $(sudo dockerd --validate --config-file "$DAEMON_JSON.new" 2>&1 | tail -n 1)"
      sudo rm -f "$DAEMON_JSON.new"
      return 1
   fi
   sudo mv "$DAEMON_JSON.new" "$DAEMON_JSON"
   echo "   📄 $DAEMON_JSON updated$backup"

   # Log options and the port address need a restart. With live-restore
   # (applied by a reload first) running containers survive it.
   running=$(sudo docker ps -q 2>/dev/null | wc -l)
   if [ "$running" -gt 0 ]; then
      if jq -e '.["live-restore"] == true' >/dev/null <<<"$new"; then
         sudo systemctl reload docker
         sleep 2
      fi
      if [ "$(sudo docker info --format '{{.LiveRestoreEnabled}}' 2>/dev/null)" != true ]; then
         warn "$running containers are running and live-restore is off — apply later: sudo systemctl restart docker"
         return 0
      fi
   fi
   if ! sudo systemctl restart docker; then
      # Never leave the server without Docker: put the old config back.
      err "Docker did not start with the new $DAEMON_JSON — restoring the old one"
      if [ -n "$backup" ]; then
         sudo cp -p "$DAEMON_JSON.bak" "$DAEMON_JSON"
      else
         sudo rm -f "$DAEMON_JSON"
      fi
      sudo systemctl restart docker
      return 1
   fi
   if [ "$running" -gt 0 ]; then
      echo "   🔄 Docker restarted, $running containers kept running"
      info "New settings apply to containers and networks created from now on (docker compose down && docker compose up -d)"
   fi
}

# Weekly cleanup of images and build cache unused for 7 days. Volumes and
# stopped containers are never touched.
setup_prune() {
   local default=y
   echo ""
   # Configured before without the timer: it was turned off.
   [ "$CONFIGURED" = 1 ] && [ ! -f "$PRUNE_TIMER" ] && default=n
   ask_yn DOCKER_PRUNE "   Weekly cleanup of unused images and build cache (older than 7 days)?" "$default"
   if [ "$DOCKER_PRUNE" != 1 ]; then
      if [ -f "$PRUNE_TIMER" ]; then
         sudo systemctl disable --now docker-prune.timer >/dev/null 2>&1 || true
         sudo rm -f "$PRUNE_TIMER" "$PRUNE_SERVICE"
         sudo systemctl daemon-reload
         echo "   🗑️  Weekly cleanup removed"
      fi
      return 0
   fi
   sudo tee "$PRUNE_SERVICE" >/dev/null <<'UNIT'
# Managed by dotfiles-server (scripts/services/docker.sh)
[Unit]
Description=Remove Docker images and build cache unused for 7 days
After=docker.service
Requires=docker.service

[Service]
Type=oneshot
ExecStart=/usr/bin/docker image prune --all --force --filter until=168h
ExecStart=/usr/bin/docker builder prune --all --force --filter until=168h
Nice=10
IOSchedulingClass=idle
UNIT
   sudo tee "$PRUNE_TIMER" >/dev/null <<'UNIT'
# Managed by dotfiles-server (scripts/services/docker.sh)
[Unit]
Description=Weekly Docker cleanup

[Timer]
OnCalendar=Sun *-*-* 04:00:00
RandomizedDelaySec=1h
Persistent=true

[Install]
WantedBy=timers.target
UNIT
   sudo systemctl daemon-reload
   sudo systemctl enable --now docker-prune.timer >/dev/null 2>&1
   echo "   🧹 docker-prune.timer: Sundays ~04:00"
}

apply() {
   echo "🚀 Docker & Docker Compose (${OS_ID} ${OS_VERSION}, ${OS_CODENAME})"
   echo ""

   # Install only missing components; keep an existing Docker engine.
   if command -v docker >/dev/null; then
      info "$(docker --version) is already installed"
      if ! docker compose version >/dev/null 2>&1; then
         info "Installing the missing Docker Compose plugin..."
         setup_repository
         apt_install docker-compose-plugin
      fi
   else
      sudo apt-get remove -y -qq docker.io docker-compose docker-compose-v2 docker-doc podman-docker containerd runc 2>/dev/null || true
      setup_repository
      apt_install docker-ce docker-ce-cli containerd.io docker-buildx-plugin docker-compose-plugin
   fi

   sudo systemctl enable --now docker
   # Whether this step ran here before (its daemon.json key), read before
   # configure_daemon writes it: then defaults follow the current setup.
   CONFIGURED=0
   sudo grep -qs '"no-new-privileges"' "$DAEMON_JSON" && CONFIGURED=1
   setup_group
   configure_daemon
   setup_prune
}

in_docker_group() { id -nG "$DOCKER_USER" 2>/dev/null | grep -qw docker; }

# The docker group is root without a password: anything running as this
# user (a compromised app, an npm postinstall script) can mount / into a
# container. Off by default — the shell aliases fall back to sudo docker.
setup_group() {
   [ "$DOCKER_USER" != root ] || return 0
   echo ""
   ask_yn DOCKER_GROUP "   Add $DOCKER_USER to the docker group (docker without sudo = root without a password)?" n
   if [ "$DOCKER_GROUP" = 1 ]; then
      sudo usermod -aG docker "$DOCKER_USER"
      warn "$DOCKER_USER can run docker without sudo — that is root access without a password"
   elif in_docker_group; then
      sudo gpasswd -d "$DOCKER_USER" docker >/dev/null
      echo "   🔒 $DOCKER_USER removed from the docker group — use sudo docker (aliases do it for you)"
   fi
}

verify() {
   local compose_ver driver public
   section "🔍 Docker"
   if [ "$DFS_MODE" = check ] && ! command -v docker >/dev/null; then
      info "Docker is not installed — skipped"
      return 0
   fi

   if command -v docker &>/dev/null; then
      pass "$(docker --version)"
   else
      fail "docker binary not found"
   fi

   if systemctl is-active --quiet docker && systemctl is-enabled --quiet docker; then
      pass "docker.service is active and enabled on boot"
   else
      fail "docker.service is NOT active/enabled"
   fi

   compose_ver=$(docker compose version --short 2>/dev/null || true)
   if [ -n "$compose_ver" ]; then
      pass "Docker Compose v$compose_ver"
   else
      fail "Docker Compose plugin not found"
   fi

   if sudo docker info >/dev/null 2>&1; then
      pass "docker daemon responds"
   else
      fail "docker daemon does not respond"
   fi

   # Effective settings, wherever they come from.
   driver=$(sudo docker info --format '{{.LoggingDriver}}' 2>/dev/null || true)
   case "$driver" in
      json-file)
         if sudo jq -e '.["log-opts"]["max-size"]' "$DAEMON_JSON" >/dev/null 2>&1; then
            pass "container logs are rotated (max-size $(sudo jq -r '.["log-opts"]["max-size"]' "$DAEMON_JSON"))"
         else
            fail "container logs grow without limit (no log-opts max-size in $DAEMON_JSON)"
         fi
         ;;
      local | journald) pass "container logs: $driver driver (rotated)" ;;
      "") ;;
      *) info "container logs: $driver driver" ;;
   esac
   if [ "$(sudo docker info --format '{{.LiveRestoreEnabled}}' 2>/dev/null)" = true ]; then
      pass "live-restore: containers survive Docker restarts"
   else
      info "live-restore is off (it is turned on unless Swarm is used)"
   fi
   if sudo jq -e '.ip == "127.0.0.1" and .["default-network-opts"].bridge["com.docker.network.bridge.host_binding_ipv4"] == "127.0.0.1"' "$DAEMON_JSON" >/dev/null 2>&1; then
      pass "published ports default to 127.0.0.1 (default bridge and new networks)"
   elif sudo jq -e '.ip == "127.0.0.1"' "$DAEMON_JSON" >/dev/null 2>&1; then
      fail "only the default bridge publishes on 127.0.0.1 — compose networks do not (Docker 24+ needed)"
   else
      info "published ports default to all addresses and bypass UFW (DOCKER_LOCAL_PORTS=1 changes it)"
   fi
   public=$(public_ports)
   if [ -n "$public" ]; then
      info "public container ports, not filtered by UFW: $(printf '%s' "$public" | paste -sd';' - | sed 's/;/; /g')"
   fi
   if sudo jq -e '.["no-new-privileges"] == true' "$DAEMON_JSON" >/dev/null 2>&1; then
      pass "no-new-privileges: setuid binaries in containers can't raise privileges"
   else
      info "no-new-privileges is off in $DAEMON_JSON"
   fi
   if systemctl is-active --quiet docker-prune.timer; then
      pass "weekly cleanup: docker-prune.timer"
   else
      info "no weekly image cleanup (DOCKER_PRUNE=1)"
   fi

   if [ "$DOCKER_USER" != root ] && in_docker_group; then
      warn "$DOCKER_USER is in the docker group: root without a password (DOCKER_GROUP=0 removes it)"
      if [ "$DFS_MODE" = apply ]; then
         info "Log out and back in (or run: newgrp docker) for the docker group to take effect"
      fi
   fi
   check_summary
}

require_supported_os
run_main "$@"
