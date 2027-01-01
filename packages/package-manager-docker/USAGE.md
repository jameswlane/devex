# Docker Package Manager Plugin - Usage Guide

The Docker plugin (`package-manager-docker`) manages containers, images, Docker Compose projects, and Docker Engine installation on Fedora, RHEL, Arch Linux, and openSUSE over DevEx plugin protocol v2. On Debian and Ubuntu, Docker Engine is installed through `package-manager-apt` via the catalog (`devex install docker`).

## Table of Contents

- [Operand Syntax](#operand-syntax)
- [Installation and Verification](#installation-and-verification)
- [Docker Engine](#docker-engine)
- [Container Management](#container-management)
- [Image Management](#image-management)
- [Docker Compose](#docker-compose)
- [Configuration](#configuration)
- [Troubleshooting](#troubleshooting)
- [Examples](#examples)

## Operand Syntax

Invoke plugin commands through `devex plugin run package-manager-docker <command> [items...] [--flag=value...] [-- command...]`:

- **Inline flag values**: Flag values must be passed inline as `--name=value` (for example `--name=postgres-dev`, `--port=5432:5432`).
- **Bare flags**: A bare `--flag` means `true` (for example `--detach`, `--all`, `--force`, `--with-volumes`).
- **Repeated flags**: Repeat a value flag to pass a list (for example multiple `--env=KEY=VAL`, `--port=...`, `--volume=...`, or `--build-arg=KEY=VAL` flags).
- **Key names**: Dashes in flag names become underscores in the JSON request (`--with-volumes` becomes `with_volumes`, `--no-cache` becomes `no_cache`). Unknown flags are rejected.
- **Arguments after `--`**: Before any operand, `--` only ends flag parsing and the words after it become operands. After an operand, words after `--` become that item's command; Docker uses them on `install`, `exec`, and `ensure-installed` with image operands, and other Docker commands refuse them. Plugins whose items run no command treat them as extra operands.
- **Standard inspection commands**: `devex plugin run package-manager-docker schema` prints the plugin's JSON Schema, and `devex plugin run package-manager-docker describe ensure-installed --add-user` prints the planned actions as JSON without changing the system.

## Installation and Verification

### Prerequisites

- Docker Engine installed on the system (or installed via `devex install docker` / `ensure-installed`)
- User added to the `docker` group for non-root usage
- Docker daemon running

### Verification

```bash
# Check Docker installation
docker --version
docker info

# Check if the Docker plugin is installed
devex plugin list | grep package-manager-docker

# Inspect supported commands and schema
devex plugin info package-manager-docker
devex plugin run package-manager-docker schema

# Check Docker daemon status
devex plugin run package-manager-docker status
```

## Docker Engine

Install Docker Engine through the catalog:

```bash
devex install docker
```

- **Debian and Ubuntu (and derivatives):** `devex install docker` installs `docker-ce`, `docker-ce-cli`, `containerd.io`, `docker-buildx-plugin`, and `docker-compose-plugin` through `package-manager-apt` using Docker's deb822 repository and fingerprint-pinned signing key, and adds the invoking non-root user to the `docker` group in a `scope: system` `post_install` hook. `docker-ce`'s package maintainer script creates the `docker` group and enables/starts `docker.service`. Before adding Docker's repository, DevEx checks `system_requirements.conflicting_packages` (`docker.io`, `docker-cli`, `docker-compose`, `docker-compose-v2`, `docker-buildx`, `podman-docker`, `containerd`, `runc`); if any are installed, it names them with the `apt-get remove` command and stops without changing anything.
- **Fedora, RHEL, and Arch Linux:** `devex install docker` runs `package-manager-docker ensure-installed --add-user`, which installs Docker Engine from Docker's dnf repository (or the distribution's packages on Arch Linux), enables and starts `docker.service`, and adds the invoking non-root user to the `docker` group. On Fedora and RHEL, it checks for conflicting packages (such as `moby-engine`, `podman-docker`, `containerd`, `runc`; `podman` itself is not a conflict) before adding Docker's repository, names any installed ones with the `dnf remove` command, and stops without changing anything.
- **openSUSE:** `Docker` has no catalog option on openSUSE; run `package-manager-docker ensure-installed --add-user` directly (shipped lifecycle templates skip the catalog step and fall through to this plugin step, which installs via `zypper`, enables and starts `docker.service`, and adds the invoking non-root user to the `docker` group).
- **macOS and Windows:** `ensure-installed` never installs Docker Engine; it only checks whether a Docker engine is ready and fails in one line if not (`docker daemon is not running; start Docker Desktop, or the tool that runs your Docker daemon`, ``install Docker Desktop with `devex install docker` ``, or Docker's socket permission error). Install Docker Desktop with `devex install docker` and open it to accept its terms.

On Linux, `devex setup` and `devex install` ask `package-manager-docker describe ensure-installed --add-user` and skip Docker only when it answers `already_satisfied` (macOS and Windows still check for the `docker` command). If `dockerd` is already present on Linux but not ready, DevEx sets it up in place with `ensure-installed --add-user`: it starts and enables `docker.service`, adds the user to the `docker` group, and when the `docker` command is missing, installs only the matching CLI package (`docker-cli` or `docker-ce-cli`) without replacing or removing the daemon. If `dockerd` was installed by hand, if the package manager has no matching CLI package, or on Arch and openSUSE, it stops and tells you what to install. The existing daemon's packages stay as they are and DevEx does not record that Docker as its own. Under `--dry-run`, `devex install` prints `Would skip Docker (already installed)` or `Would set up the existing Docker daemon for Docker with …`, or `Would fail to …` with the reason when the plugin would refuse.

If an earlier `dpkg` install left `docker-ce` or `docker.io` in an interrupted state (such as `half-configured` or `unpacked`) and Docker does not answer, `ensure-installed` stops and points to `sudo dpkg --configure -a`.

Log out and back in afterwards to use `docker` without sudo.

You can also run the engine commands directly:

```bash
# Check Docker daemon status (or inspect specific containers).
# Distinguishes not installed, only partly installed, daemon not running
# (with the start command), no access to the socket even through sudo, and
# running.
devex plugin run package-manager-docker status
devex plugin run package-manager-docker status postgres-dev

# Check whether Docker (or named containers) are installed.
# Without items, returns installed for running, stopped, or no-access Docker,
# and not_installed when Docker is absent or only partly installed.
devex plugin run package-manager-docker is-installed
devex plugin run package-manager-docker is-installed postgres-dev

# On Fedora, RHEL, Arch, and openSUSE: install Docker Engine, enable/start
# docker.service, and (with --add-user) add you to the docker group.
# On Debian and Ubuntu: starts an already-installed daemon, adds a missing
# matching CLI package, and adds you to the docker group; if the engine is not
# installed, fails and directs you to `devex install docker`.
devex plugin run package-manager-docker ensure-installed --add-user

# Preview what ensure-installed would change, as JSON, without changing anything
devex plugin run package-manager-docker describe ensure-installed --add-user

# Remove the Docker Engine packages, keeping images, containers and volumes.
# Also removes a package left in an interrupted dpkg state (such as
# half-configured or unpacked) instead of reporting nothing is installed.
# Repository sources on Debian/Ubuntu are owned by package-manager-apt, not this
# plugin. If the engine package is missing but another Docker daemon is
# installed (such as docker.io or moby-engine), it fails. It also fails,
# without removing anything, when it cannot read the system's package database.
devex plugin run package-manager-docker remove-engine
```

## Container Management

### Creating and Removing Containers

`install` runs a container from an image (detached by default; pass `--detach=false` to run in the foreground). Supported flags are `--name=`, `--port=`, `--env=`, `--volume=`, `--restart=`, `--detach` / `--detach=false`, and `--engine` (when given with no image, delegates to `ensure-installed`). Pass container commands after `--`. On macOS and Windows, `install` requires a running Docker engine and fails in one line if it is not ready (`docker daemon is not running; start Docker Desktop, or the tool that runs your Docker daemon`, ``install Docker Desktop with `devex install docker` ``, or Docker's socket permission error).

If a container with the requested `--name` already exists, `install` never removes or recreates it: a running container is reported as already running, a stopped or created container is started, and a paused container is unpaused. If the existing container uses a different image, DevEx prints a warning and keeps it.

```bash
# Create and start a container
devex plugin run package-manager-docker install postgres:16 \
  --name=postgres-dev \
  --env=POSTGRES_DB=devdb \
  --env=POSTGRES_USER=devuser \
  --env=POSTGRES_PASSWORD=devpass \
  --port=127.0.0.1:5432:5432 \
  --volume=postgres-data:/var/lib/postgresql/data \
  --restart=unless-stopped

# Start a container with a custom command after --
devex plugin run package-manager-docker install node:20-alpine \
  --name=dev-server \
  --port=3000:3000 \
  --volume=./app:/app \
  -- node /app/server.js

# Stop and remove a container
devex plugin run package-manager-docker uninstall postgres-dev

# Force-remove a container and its anonymous volumes (named volumes such as postgres-data are kept)
devex plugin run package-manager-docker uninstall postgres-dev --force --with-volumes
```

### Starting, Stopping, and Restarting Containers

```bash
# Start a stopped container
devex plugin run package-manager-docker start postgres-dev

# Stop a running container
devex plugin run package-manager-docker stop postgres-dev

# Restart a container
devex plugin run package-manager-docker restart postgres-dev
```

### Listing Containers

```bash
# List running containers
devex plugin run package-manager-docker list

# List all containers (running and stopped)
devex plugin run package-manager-docker list --all
```

### Container Logs and Execution

`logs` accepts one container name with optional `--follow` and `--tail=N`. `exec` takes one container name followed by `--` and the command to run inside it.

```bash
# View container logs
devex plugin run package-manager-docker logs postgres-dev

# Follow logs or limit line count
devex plugin run package-manager-docker logs postgres-dev --follow --tail=100

# Run a command inside a running container
devex plugin run package-manager-docker exec postgres-dev -- /bin/bash
devex plugin run package-manager-docker exec postgres-dev -- psql -U devuser -d devdb
```

## Image Management

### Pulling, Upgrading, and Pushing Images

```bash
# Pull images from a registry
devex plugin run package-manager-docker pull postgres:16
devex plugin run package-manager-docker pull redis:alpine
devex plugin run package-manager-docker pull ghcr.io/owner/image:tag

# Pull updated versions of images
devex plugin run package-manager-docker upgrade postgres:16 redis:alpine

# Push an image to a registry
devex plugin run package-manager-docker push registry.example.com/my-app:latest
```

### Listing and Removing Images

`images` supports `--all`, `--filter=`, `--format=`, `--digests`, `--no-trunc`, and `--quiet`. `rmi` supports `--force`.

```bash
# List local images
devex plugin run package-manager-docker images

# List images with a filter
devex plugin run package-manager-docker images --filter=reference=postgres:*

# Remove images
devex plugin run package-manager-docker rmi old-image:tag
devex plugin run package-manager-docker rmi old-image:tag --force
```

### Building Images

`build` accepts at most one build context (default `.`) and inline flags `--tag=`, `--file=`, `--context=`, `--build-arg=`, `--target=`, `--no-cache`, and `--pull`.

```bash
# Build from the current directory
devex plugin run package-manager-docker build . --tag=my-app:latest

# Build with a specific Dockerfile and build arguments
devex plugin run package-manager-docker build . \
  --tag=my-app:latest \
  --file=Dockerfile.prod \
  --build-arg=NODE_ENV=production \
  --build-arg=VERSION=1.0.0 \
  --no-cache
```

## Docker Compose

`compose` runs `docker compose` (falling back to `docker-compose`) with the subcommand words as positional items and optional `--file=`, `--project=` (or `--project-name=`), `--detach`, and `--with-volumes` flags.

```bash
# Start services in the background
devex plugin run package-manager-docker compose up --detach

# Start specific services using a custom compose file and project name
devex plugin run package-manager-docker compose up web database \
  --file=docker-compose.dev.yml \
  --project=my-stack \
  --detach

# View service status or logs
devex plugin run package-manager-docker compose ps
devex plugin run package-manager-docker compose logs web

# Stop and remove services (add --with-volumes to remove volumes)
devex plugin run package-manager-docker compose down
devex plugin run package-manager-docker compose down --with-volumes
```

## Configuration

Inspect the plugin's full configuration schema with:

```bash
devex plugin schema package-manager-docker
```

Default settings go under `plugins.package-manager-docker` in `$DEVEX_CONFIG_DIR/config/plugins.yaml` (normally `~/.config/devex/config/plugins.yaml`; see [Files and directories](https://docs.devex.sh/files-and-directories) for XDG and Windows paths). Flags typed on `devex plugin run` override configured values:

```yaml
plugins:
  package-manager-docker:
    add_user: true
    restart: unless-stopped
    env:
      - REGISTRY_TOKEN=…
```

`image` is annotated `x-devex-source: image` for organization `sources` policy checks. `env`, `build_arg`, and `build_args` are annotated `x-devex-secret`; DevEx redacts them in plans, logs, and `devex config show` (including in setup plans before the plugin is installed).

### Docker Daemon Configuration

Configure the Docker daemon in `/etc/docker/daemon.json`:

```json
{
  "storage-driver": "overlay2",
  "log-driver": "json-file",
  "log-opts": {
    "max-size": "10m",
    "max-file": "3"
  },
  "default-address-pools": [
    {
      "base": "172.20.0.0/16",
      "size": 24
    }
  ]
}
```

## Troubleshooting

`devex plugin run package-manager-docker status` distinguishes five states: not installed, only partly installed, daemon not running (with the start command), no access to the socket, and running. On Linux and macOS, when only sudo can reach the socket, it warns you to log out and back in and reports Docker as running. On Windows, DevEx never runs `sudo` and returns Docker's own error.

### Docker Daemon Not Running

```bash
sudo systemctl enable --now docker.service
devex plugin run package-manager-docker status
```

### Permission Denied

On Linux:

```bash
sudo usermod -aG docker "$USER"
newgrp docker
groups | grep docker
```

On Windows, DevEx never runs `sudo`; check that Docker Desktop is running and your account is in the `docker-users` group.

### Conflicting Packages

Before adding Docker's repository, DevEx stops if conflicting packages (such as `containerd`, `runc`, `docker.io`, `podman-docker`, or `moby-engine`) are installed and prints the `apt-get remove` or `dnf remove` command to run first. Removing those packages keeps `/var/lib/docker`. On Fedora and RHEL, `podman` itself is not a conflict.

### Interrupted dpkg Install

If `docker-ce` or `docker.io` was left `half-configured` or `unpacked` and Docker does not answer, `ensure-installed` stops without changing anything. Finish configuring the package, then retry:

```bash
sudo dpkg --configure -a
```

To remove an interrupted `docker-ce` package instead, run `devex plugin run package-manager-docker remove-engine`.

### dockerd Without the docker Command

When `dockerd` is already present without the `docker` command, `ensure-installed` installs only the command package that matches the one `dockerd` came from on Debian/Ubuntu and Fedora/RHEL: `docker-ce-cli` for `docker-ce`, `docker-cli` for `docker.io` and `moby-engine`. It never replaces the daemon. If `dockerd` was installed by hand or comes from another package, if no matching package is available, or on Arch and openSUSE, `ensure-installed` stops; install the Docker CLI matching `dockerd --version` and run the command again.

### Container Won't Start

```bash
devex plugin run package-manager-docker logs container-name
docker inspect container-name
```

### Port Conflicts

```bash
# Use a different host port
devex plugin run package-manager-docker install postgres:16 \
  --name=postgres-dev \
  --port=127.0.0.1:5433:5432 \
  --env=POSTGRES_PASSWORD=devpass
```

## Examples

### Development Database Stack

```bash
#!/bin/bash
set -euo pipefail

# PostgreSQL
devex plugin run package-manager-docker install postgres:16 \
  --name=postgres-dev \
  --env=POSTGRES_DB=devdb \
  --env=POSTGRES_USER=devuser \
  --env=POSTGRES_PASSWORD=devpass \
  --port=127.0.0.1:5432:5432 \
  --volume=postgres-data:/var/lib/postgresql/data

# Redis
devex plugin run package-manager-docker install redis:alpine \
  --name=redis-dev \
  --port=127.0.0.1:6379:6379 \
  --volume=redis-data:/data

# Test Redis connection
devex plugin run package-manager-docker exec redis-dev -- redis-cli ping
```

### Development Environment Cleanup

```bash
#!/bin/bash
set -euo pipefail

# --with-volumes maps to `docker rm -v`, which removes only anonymous volumes;
# named volumes such as postgres-data and redis-data are kept.
for container in postgres-dev redis-dev; do
  if devex plugin run package-manager-docker is-installed "$container"; then
    devex plugin run package-manager-docker uninstall "$container" --with-volumes
  fi
done
```

To delete the named volumes and their data as well, run:

```bash
docker volume rm postgres-data redis-data
```
