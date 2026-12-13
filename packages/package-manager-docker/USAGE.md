# Docker Package Manager Plugin - Usage Guide

The Docker plugin (`package-manager-docker`) manages Docker Engine installation, containers, images, and Docker Compose projects over DevEx plugin protocol v2.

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

If Docker Engine is not installed, `devex install docker` runs the plugin's `ensure-installed --add-user`:

```bash
devex install docker
```

Log out and back in afterwards to use `docker` without sudo.

You can also run the engine commands directly:

```bash
# Check Docker daemon status (or inspect specific containers)
devex plugin run package-manager-docker status
devex plugin run package-manager-docker status postgres-dev

# Check whether Docker (or named containers) are installed
devex plugin run package-manager-docker is-installed
devex plugin run package-manager-docker is-installed postgres-dev

# Ensure Docker Engine is installed and running, using Docker's documented
# install for Debian, Ubuntu, Fedora and RHEL (Arch and openSUSE use their own
# packages); --add-user also adds you to the docker group
devex plugin run package-manager-docker ensure-installed --add-user

# Preview what ensure-installed would change, as JSON, without changing anything
devex plugin run package-manager-docker describe ensure-installed --add-user

# Remove the Docker Engine packages, keeping images, containers and volumes.
# It removes only the packages ensure-installed installs. If its engine package
# is missing but another Docker daemon is installed (such as docker.io), it fails.
devex plugin run package-manager-docker remove-engine
```

## Container Management

### Creating and Removing Containers

`install` runs a container from an image (detached by default; pass `--detach=false` to run in the foreground). Supported flags are `--name=`, `--port=`, `--env=`, `--volume=`, `--restart=`, `--detach` / `--detach=false`, and `--engine` (when given with no image, delegates to `ensure-installed`). Pass container commands after `--`.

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

`image` is annotated `x-devex-source: image` for organization `sources` policy checks. `env`, `build_arg`, and `build_args` are annotated `x-devex-secret`; DevEx redacts them wherever it has the plugin's schema (plans, logs, and `devex config show`).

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

### Docker Daemon Not Running

```bash
sudo systemctl start docker
sudo systemctl enable docker
devex plugin run package-manager-docker status
```

### Permission Denied

```bash
sudo usermod -aG docker "$USER"
newgrp docker
groups | grep docker
```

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
