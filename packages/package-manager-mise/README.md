# DevEx Mise Package Manager Plugin

[![Plugin Version](https://img.shields.io/badge/Version-1.0.0-green)](../../CHANGELOG.md)
[![License](https://img.shields.io/github/license/jameswlane/devex)](../../LICENSE)
[![Mise](https://img.shields.io/badge/Mise-Dev%20Tools-FF6B6B?logo=rust)](https://mise.jdx.dev/)

This plugin owns [mise](https://mise.jdx.dev/) for DevEx. It installs mise, installs
and removes the tools catalog entries ask for, and passes your mise settings to
mise. The DevEx CLI does not handle mise itself. It sends each catalog item to this
plugin.

## What it does

- **Installs mise.** On Linux and macOS, `ensure-installed` runs mise's signed
  [GitHub Releases installer](https://mise.jdx.dev/installing-mise.html)
  (`https://github.com/jdx/mise/releases/latest/download/install.sh`, verified
  against `install.sh.sig` from the same address) into `~/.local/bin` and sets
  up bash, zsh and fish activation. `install` runs the same step first when
  mise is missing, so one call can install mise and then the tools. On Windows,
  DevEx installs mise through `package-manager-curlpipe` using
  `https://github.com/jdx/mise/releases/latest/download/install.ps1`, verified
  against `install.ps1.sig` from the same address with the same built-in key
  (the verified script then checks the mise zip against `SHASUMS256.txt`
  fetched from GitHub Releases), with `winget` (`jdx.mise`) as the alternative
  channel.
- **Batches tools.** Declares `batch-install` in `--plugin-info`; one `install` call runs one `mise use` per config scope for every
  item in the request. Uninstall, is-installed and upgrade also handle the whole request
  together instead of one mise run per tool.
- **Installs runtime libraries.** An item can name the shared libraries its tools need
  (`runtime_deps`). The plugin installs the missing ones with the system package
  manager before mise runs, and the `devex setup` plan shows them.
- **Builds custom items.** Implements `item-from-operand` so `devex add --custom` converts a package operand such as `npm:@scope/pkg@1.2` into a structured `tools` catalog item.

## Catalog items

A catalog install option with `provider: mise` lists its tools:

```yaml
install:
  - provider: mise
    mise:
      tools:
        - tool: node
          version: lts
        - tool: "@moonshot-ai/kimi-code"
          version: latest
          backend: npm
      runtime_deps:
        - library: libatomic.so.1
          os: linux
          packages:
            apt: libatomic1
            dnf: libatomic
            zypper: libatomic1
```

| Field | Meaning |
| --- | --- |
| `tools[].tool` | The tool name, as mise knows it. |
| `tools[].version` | The version, such as `lts`, `latest` or `"3.12"`. Quote versions that look like numbers. |
| `tools[].backend` | The mise backend: `aqua`, `cargo`, `github`, `go`, `npm`, `pipx` or `ubi`. Leave it out for mise's default. |
| `tools[].backend_options` | Backend options, written into the spec as `[key=value]`. |
| `tools[].keep_on_uninstall` | Leave this tool installed when the app is removed, for a runtime other apps share. |
| `global` | `false` manages the tool in the nearest project's mise config (the working directory's config when there is no project) instead of the global config. Run it from a project, not the home directory: mise doesn't read config there as project config, so the plugin refuses. Scope lookups read each config file's pins separately (`mise config ls --json`): global lookups see any global config file (including `~/.tool-versions`, or only `write_targets.tools` when set) even under a `MISE_<TOOL>_VERSION` override, and project lookups see pins in the nearest project's own files (such as `mise.toml`) even when another file outranks them. `is-installed` and `ensure-installed` count a tool as installed only when a config file in that scope requests a matching version and that version is installed, and project uninstall skips a tool the project doesn't pin. A global config file inside the project directory (`write_targets.tools`, `settings.global_config_file` or `MISE_GLOBAL_CONFIG_FILE`) is never treated as project config: a project install writes to the project's existing base config file or to `<project>/mise.toml`, and refuses if that `mise.toml` is itself the global file. mise can keep only one global file out of a project upgrade: when it would read both `write_targets.tools` and your own global config file as project config, a project upgrade keeps your global file out, and refuses to upgrade a tool that `write_targets.tools` also pins. Defaults to `true`. |
| `runtime_deps` | Shared libraries to install with the system package manager when they are missing. |

Run `devex plugin schema package-manager-mise` for the full schema.

The plugin's manifest declares `requires: [mise]`, so DevEx plans the `mise` catalog
entry (and `curl` before `mise` on Linux when `curl` is missing) before any
`provider: mise` option and skips them when already installed.
Don't list `mise` in the entry's `depends_on`: `devex config validate` rejects it.
`devex uninstall --app mise` keeps mise while tracked apps still use it. Removing them
in the same command removes mise after they are removed successfully. `--force`
removes mise anyway.

`is-installed` and `ensure-installed` need mise 2026.11.10 or newer. Releases 2026.2.7
to 2026.11.9 leave a tool out of `mise ls --all-sources` when another tool has the same
version, so the plugin would reinstall that tool on every run. On an older mise these
commands stop with an error that says to run `mise self-update`.

These checks hide the config files of unrelated projects from mise with
`MISE_IGNORED_CONFIG_PATHS`, so those projects normally don't slow the check down or
change its result. The check reads them all if mise can't list the files it
has seen, if mise fails with them hidden, or if a `miserc` file sets
`ignored_config_paths`, because the variable would replace that list.

## Settings

Settings go under `plugins.package-manager-mise` in `plugins.yaml`:

```yaml
plugins:
  package-manager-mise:
    settings:              # passed to mise as MISE_* environment variables
      experimental: true
      jobs: 4
      "python.compile": true   # MISE_PYTHON_COMPILE=true
    write_targets:
      tools: ~/work/mise.toml   # write tools here instead of ~/.config/mise/config.toml
    trusted_config_paths:
      - ~/work
    shell_activation: false     # skip shell activation during ensure-installed
```

| Setting | Meaning |
| --- | --- |
| `settings` | mise settings. Each key becomes `MISE_<KEY>`. A key is dot-separated parts that each start with a letter and contain only letters, digits and underscores. |
| `write_targets.tools` | The mise config file that global tool installs, upgrades, removals and installed checks use. When placed inside a project directory, it is never treated as project config: project (`global: false`) installs write to the project's own existing base config file or `<project>/mise.toml`, and refuse if that `mise.toml` is the global file. |
| `trusted_config_paths` | Paths mise trusts, passed as `MISE_TRUSTED_CONFIG_PATHS`. |
| `shell_activation` | Set up shell activation during `ensure-installed`. Defaults to `true`. |

`devex config validate` checks the block against the plugin's schema. An unknown
field, a value of the wrong type, or a malformed `settings` key fails there. The
plugin checks `settings` keys again before it runs mise.

## Running under sudo

Under `sudo` on Linux or macOS, the plugin runs as the invoking user (`SUDO_USER`).
mise itself, the tools it installs, its settings, and the `mise activate` line in
the shell startup file go into that user's home and belong to that user. `list`,
`upgrade`, `uninstall`, and `is-installed` act on that same copy, so a second run
finds what the first run installed.

System `runtime_deps` are still installed as root before switching users. Running
as root without `SUDO_USER`, or passing `scope: system`, keeps using root's home.
Copies that an earlier `sudo devex` run left in `/root` are not moved or removed;
DevEx no longer uses them, and you can remove them by hand.

## Organization policy

Under organization `sources` rules, DevEx checks any mise tool that names a
repository (`github:`, `ubi:`, `aqua:`, `go:`, unknown backends, and `npm:`,
`pipx:` or `cargo:` tools pointing at an unscoped `owner/repo` or a URL) as a
`tool` source, whether written with a prefix or with `backend` and
`backend_options`, in catalog items, template steps and `devex plugin run`.
Plain tools (`node@24`) and registry packages (`npm:prettier`,
`npm:@scope/pkg`) are not checked. URLs in `plugins.package-manager-mise.settings`
(such as `node.mirror_url`) are checked as `url` sources. When mise itself is
missing, `install` and `ensure-installed` download
`https://github.com/jdx/mise/releases/latest/download/install.sh` and
`install.sh.sig`, so an allow list must include `https://github.com/jdx/mise/`
(an allow rule for only `https://mise.run/` no longer permits installing mise);
once mise is installed, they pass without it.

## Platform support

Linux and macOS for installing mise itself (because `install.sh` is a POSIX
shell script) and managing tools. On Windows, DevEx installs mise through
`package-manager-curlpipe` (signed
`https://github.com/jdx/mise/releases/latest/download/install.ps1`, with
`winget` `jdx.mise` as the alternative channel) and this plugin manages mise
tools once mise is installed.

## 📄 License

Licensed under the [Apache-2.0 License](../../LICENSE).

---

<div align="center">

**[DevEx CLI](../../apps/cli)** • **[Plugin Registry](https://registry.devex.sh)** • **[Report Issues](https://github.com/jameswlane/devex/issues)**

</div>
