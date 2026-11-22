# Docker

```bash
bash scripts/services/docker.sh
```

Docker Engine and the Compose plugin from Docker's repository (its signing
key is checked against the fingerprint from Docker's docs). An existing
Docker is kept.

## docker group

The `docker` group is root without a password: whoever runs as its member
can mount `/` into a container. So the step doesn't add you by default and
removes you if you were added earlier — the shell aliases (`docker`, `dc`,
`dps`…) go through `sudo` instead. `DOCKER_GROUP=1` adds you (log in again).

## Settings

`/etc/docker/daemon.json` — values already there win, other keys are kept;
the old file stays as `daemon.json.bak`. If Docker doesn't start with the
new file, the old one is put back.

| | |
|---|---|
| log rotation | `json-file` logs: 10 MB × 3 per container instead of growing without limit |
| live-restore | containers keep running while Docker restarts or upgrades (not with Swarm) |
| no-new-privileges | setuid binaries inside a container can't raise privileges; one container opts out with `security_opt: ["no-new-privileges=false"]` |
| ports on 127.0.0.1 | `DOCKER_LOCAL_PORTS=1`, see below |

New settings apply to containers and networks created afterwards:
`docker compose down && docker compose up -d`.

## Ports and UFW

Docker writes its own iptables rules: a published port is open to the
internet even when UFW denies it. With `DOCKER_LOCAL_PORTS=1`, ports listen
on 127.0.0.1 unless you say otherwise:

```yaml
ports:
  - "8080:80"           # 127.0.0.1 only — reach it via SSH tunnel or a reverse proxy
  - "0.0.0.0:443:443"   # public, on purpose
```

It covers the default network and every network created later, compose
ones included (Docker 24+). When containers already publish public ports,
the step lists them and defaults to leaving things as they are.
`bash scripts/install.sh --check --only docker` lists the public ports.

## Cleanup

`docker-prune.timer`, Sundays ~04:00: images and build cache unused for
7 days. Volumes and stopped containers are never touched.
`DOCKER_PRUNE=0` turns it off.

Databases in containers are dumped before each backup —
[backups.md](backups.md#databases-in-docker).
