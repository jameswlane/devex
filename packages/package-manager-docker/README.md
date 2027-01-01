# DevEx Docker Package Manager Plugin

[![Plugin Version](https://img.shields.io/badge/Version-1.0.0-green)](../../CHANGELOG.md)
[![License](https://img.shields.io/github/license/jameswlane/devex)](../../LICENSE)
[![Docker](https://img.shields.io/badge/Docker-Container%20Platform-2496ED?logo=docker)](https://www.docker.com/)

Container-based application management plugin for DevEx. Provides container, image, and Docker Compose management across platforms, plus Docker Engine installation on Fedora, RHEL, Arch Linux, and openSUSE. On Debian and Ubuntu, Docker Engine is installed through the `apt` provider (`devex install docker`).

## 🚀 Features

- **🐳 Container Management**: Deploy applications in isolated containers
- **📦 Image Registry**: Access to Docker Hub and private registries
- **🔒 Isolation**: Complete environment separation and security
- **🚀 Fast Deployment**: Instant application startup and scaling
- **📊 Resource Control**: CPU, memory, and network resource limits  
- **🔄 Version Management**: Multiple application versions side-by-side

## 🚀 Quick Start

```bash
# Install containerized applications
devex install postgresql redis

# List running containers
devex plugin run package-manager-docker list

# Pull an image
devex plugin run package-manager-docker pull node:20

# Check Docker daemon status
devex plugin run package-manager-docker status
```

## Docker as a prerequisite

The plugin's manifest declares `requires: [docker]`, so DevEx plans the `docker`
catalog entry before any `provider: docker` option (databases such as `postgresql`
and `redis`). That entry installs Docker Engine through `package-manager-apt` on
Debian and Ubuntu, through this plugin on Fedora, RHEL, and Arch Linux, and
Docker Desktop from Docker's own download (`package-manager-vendor`) on macOS
and Windows. On Linux, DevEx
asks `package-manager-docker describe ensure-installed --add-user` and skips
Docker only when it answers `already_satisfied` (macOS and Windows still check
for the `docker` command). When `dockerd` is already present on Linux but not
ready, this plugin sets it up in place (starts and enables `docker.service`,
adds the user to the `docker` group, and installs a missing matching `docker`
CLI package when available) without replacing its packages or recording that
Docker as DevEx-owned. On macOS and Windows, `ensure-installed` never installs
Docker Engine, and both `install` and `ensure-installed` require a running
Docker engine and fail in one line if it is not ready
(`docker daemon is not running; start Docker Desktop, or the tool that runs your Docker daemon`,
``install Docker Desktop with `devex install docker` ``, or Docker's socket
permission error). Don't list `docker` in a container entry's `depends_on`:
`devex config validate` rejects it. `depends_on: [docker]` is only for apps that
use Docker without installing through this provider, such as LazyDocker.
`devex uninstall --app Docker` keeps Docker while tracked container apps still use
it. Removing them in the same command removes Docker after they are removed
successfully. `--force` removes Docker anyway.

## Container status and removal

`is-installed` and `uninstall` identify the target container by the name `install`
gives it with `docker run --name`: the item's `name` field, then a non-empty `name`
option (such as `--name=postgres16` in the catalog), then the provider-wide `name`
setting. Without any of those they use the item's `container` field, and they fall
back to the image reference only when no container name is set.

## Socket access and sudo

When the current session can't open the Docker socket (usually right after
installing Docker, before logging out and back in), DevEx reruns `docker` with
`sudo`. It uses the daemon selected with `DOCKER_HOST`, `DOCKER_CONTEXT`, or
`docker context use` by passing that unix socket to `docker` with `--host`. If
the selected daemon is not a local unix socket (for example `ssh://`), DevEx
does not use `sudo` and stops with Docker's own error.

## 🔧 Configuration

This plugin owns its configuration schema. Read it with:

```bash
devex plugin schema package-manager-docker
```

Settings go in the plugin's block in `~/.config/devex/config/plugins.yaml`, and DevEx
validates the block against the schema before anything runs:

```yaml
plugins:
  package-manager-docker:
    add_user: true
    restart: unless-stopped
    env:
      - REGISTRY_TOKEN=…
```

`image` is annotated `x-devex-source: image`, and the item schema declares
`x-devex-operand-sources` (`image`) for `install`, `ensure-installed`, `pull`,
and `upgrade`, so image fields and image operands on those commands are checked
against organization `sources` policy (matching short, `library/`, and
`docker.io/` spellings), while container names on other commands such as
`restart` are not. `env`, `build_arg` and `build_args` are annotated
`x-devex-secret`, so DevEx never prints their values in a plan, a log or
`devex config show`.

Installing Docker Engine on Fedora or RHEL adds Docker's own repository. `install`
and `ensure-installed` say so when asked, so `sources` rules must permit
`https://download.docker.com/` there; when the engine is already installed, they
pass without it.

## 🚀 Platform Support

- **Linux**: Containers, images, and Compose on all distributions with Docker Engine; `ensure-installed` installs Docker Engine on Fedora, RHEL, Arch Linux, and openSUSE (on Debian and Ubuntu, `devex install docker` installs Docker Engine through `package-manager-apt`)
- **Ubuntu**: 18.04+, 20.04+, 22.04+, 24.04+ (containers/service/group; engine installed via `apt`)
- **Debian**: 10+, 11+, 12+ (containers/service/group; engine installed via `apt`)
- **CentOS/RHEL**: 7+, 8+, 9+
- **Fedora**: 35+, 36+, 37+, 38+, 39+, 40+
- **Arch Linux**: Rolling release
- **openSUSE**: Leap / Tumbleweed

## 📄 License

Licensed under the [Apache-2.0 License](../../LICENSE).

---

<div align="center">

**[DevEx CLI](../../apps/cli)** • **[Plugin Registry](https://registry.devex.sh)** • **[Report Issues](https://github.com/jameswlane/devex/issues)**

</div>
