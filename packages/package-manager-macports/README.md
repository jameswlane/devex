# DevEx MacPorts Plugin

[![License](https://img.shields.io/github/license/jameswlane/devex)](../../LICENSE)

Installs, checks, upgrades, and removes ports for DevEx through
[MacPorts](https://www.macports.org). This plugin is experimental and runs only
on macOS. DevEx uses it only for an application that names `provider: macports`.

## Prerequisites

- **MacPorts.** DevEx does not install it. Get the installer for your macOS
  version from https://www.macports.org/install.php.
- **The MacPorts version for your macOS.** After a macOS upgrade, install
  MacPorts for the new macOS and
  [migrate your ports](https://trac.macports.org/wiki/Migration). Until then,
  `port` refuses most commands. DevEx shows its message, and does not report the
  ports as missing.
- **Administrator rights** for installs, upgrades, updates, and removals. They
  are requested through macOS, or through `sudo` when DevEx runs unattended.

The plugin runs `/opt/local/bin/port`. If that is missing, it looks for `port` on
`PATH`, so a MacPorts in another prefix works for status checks, searches and
lists. Changes find it only when they go through `sudo` with that prefix on
root's `PATH`: the macOS administrator prompt uses a short `PATH`, and there the
plugin reports that MacPorts is not installed.

With `--offline`, a command that would download is refused, because `port` has no
offline mode.

## Application configuration

```yaml
# applications/development/vim.yaml
name: Vim
description: Highly configurable text editor
category: Development Tools
default: false
install:
  - provider: macports
    platforms: [macos]
    macports:
      packages: [vim+python312]
```

Without `platforms`, or next to another option for macOS, the first option that
fits is used. List `macports` after `brew` to keep Homebrew the default.

## Variants

Variants are part of the package name: `vim+python312+ruby`, without spaces. The
order does not matter.

- A package is installed when the port is **active** with **at least** these
  variants. A port's default variants are on without being asked for, so `vim`
  matches any active build, and `vim+python312` does not match a build without
  `python312`. Every command uses this rule.
- If the port is active without a variant that you ask for, install builds it
  again with only the variants in the name and the port's defaults. MacPorts keeps
  the old build, but inactive. Name every variant that you need.
- When several packages of one install name the same port, they get one build
  with all their variants, because MacPorts activates only one.
- MacPorts ignores a variant that a port does not have and still reports success.
  The plugin asks for the port's variants first, and refuses the install.
- Uninstall removes each build that has the variants, by its exact version, and
  keeps the others.
- To turn a default variant off, use MacPorts' own `variants.conf`. A `-variant`
  in the name is not supported, because port names contain hyphens too.

Names of sets, such as `all`, `installed` and `outdated`, and versions, globs,
paths, and options are refused before `port` runs.

## Operations

| Command | Native command | Privilege |
| --- | --- | --- |
| `install`, `ensure-installed` | `port -q installed NAME...`, then for what is missing `port -q info --line --name --variants NAME...` (only for names with variants) and `port -N install NAME [+VARIANT...]...`, then the query again | system |
| `uninstall` | `port -q installed NAME...`, then `port -N uninstall NAME @VERSION+VARIANTS...`, then the query again | system |
| `is-installed` | `port -q installed NAME...` | user |
| `update` | `port -N selfupdate`: the list of ports and MacPorts itself. Installed ports stay as they are | system |
| `upgrade` | `port -N upgrade NAME...` for the named ports that are installed, or `port -N upgrade outdated`. It keeps the variants and does not refresh the list | system |
| `search` | `port search TERM...` | user |
| `list` | `port installed` | user |

`-N` makes `port` take its default answers, because a macOS administrator prompt
has no terminal. MacPorts therefore refuses to remove a port that other ports
need, and DevEx reports that.

## Homebrew on the same Mac

Both can install the same commands and libraries, and the order of `PATH` decides
which one runs. The first install through MacPorts prints one warning about it when
Homebrew is there. The plugin never changes `PATH`. To see the warning again,
remove `package-manager-macports/homebrew-warning-shown` from the DevEx state
folder. After an administrator prompt, that folder is in root's home.

## Testing

```bash
go test ./...
golangci-lint run ./...
```

The specs use a recorded `port`, because GitHub's Macs have no MacPorts.

## macOS smoke procedure

Run this on a Mac with MacPorts. It asks for an administrator password. `tree` and
`nano` are small; pick other ports if you use these.

```bash
cd packages/package-manager-macports
go build -o ~/.local/share/devex/plugins/devex-plugin-package-manager-macports .
run() { devex plugin run package-manager-macports "$@"; echo "exit $?"; }

run search tree                # rows of ports
run is-installed tree          # nonzero: not installed
run install tree               # asks for a password; warns once if Homebrew is there
run is-installed tree          # 0
run install tree               # 0, already installed; no Homebrew warning
run install tree+nosuchvariant # nonzero: tree has no such variant

port variants nano             # shows the variants of nano
run install nano+universal     # builds from source; takes some minutes
run is-installed nano+universal # 0
run is-installed nano          # 0: more variants than asked for
port installed nano            # the same variants as above
run uninstall nano+universal
run is-installed nano          # nonzero, unless there was another build

run update                     # port selfupdate; upgrades no port
port outdated                  # what an upgrade would change
run upgrade tree               # 0, already up to date or upgraded
run uninstall installed        # nonzero: a set of ports, and port not run
run uninstall tree
run list                       # no tree
```

To check the message for a missing MacPorts, run
`sudo mv /opt/local/bin/port /opt/local/bin/port.off`, then `run is-installed tree`,
and move it back.

## License

Licensed under the [Apache-2.0 License](../../LICENSE).
