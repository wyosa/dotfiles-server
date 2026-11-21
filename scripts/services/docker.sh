#!/bin/bash
set -e

SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
. "$SCRIPT_DIR/../lib/common.sh"

DOCKER_USER="${SUDO_USER:-$(id -un)}"

setup_repository() {
   local repo="https://download.docker.com/linux/$OS_ID"
   apt_install ca-certificates curl
   sudo install -m 0755 -d /etc/apt/keyrings
   sudo curl -fsSL "$repo/gpg" -o /etc/apt/keyrings/docker.asc
   sudo chmod a+r /etc/apt/keyrings/docker.asc
   sudo tee /etc/apt/sources.list.d/docker.sources >/dev/null <<EOF
Types: deb
URIs: $repo
Suites: $OS_CODENAME
Components: stable
Signed-By: /etc/apt/keyrings/docker.asc
EOF
   apt_update --force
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
   if [ "$DOCKER_USER" != root ]; then
      sudo usermod -aG docker "$DOCKER_USER"
   fi
}

verify() {
   local compose_ver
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

   # --check stays offline: no image pulls.
   if [ "$DFS_MODE" = check ]; then
      if sudo docker info >/dev/null 2>&1; then
         pass "docker daemon responds"
      else
         fail "docker daemon does not respond"
      fi
   elif sudo docker run --rm hello-world &>/dev/null; then
      pass "hello-world container ran successfully"
      sudo docker rmi hello-world &>/dev/null || true
   else
      fail "hello-world container failed to run"
   fi

   if [ "$DOCKER_USER" != root ] && ! id -nG "$DOCKER_USER" | grep -qw docker; then
      fail "$DOCKER_USER is not in the docker group"
   fi

   if [ "$DFS_MODE" = apply ] && [ "$DOCKER_USER" != root ]; then
      info "Log out and back in (or run: newgrp docker) for the docker group to take effect"
   fi
   check_summary
}

require_supported_os
run_main "$@"
