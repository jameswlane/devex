---
name: devex
description: Inspect, preview, install, check and remove development tools on Linux, macOS or Windows with the DevEx CLI (`devex`). Use when asked to set up a development environment, install or uninstall developer applications, check what DevEx installed, or explain DevEx configuration. Always previews before changing the system and asks the user before any install or removal.
metadata:
  cli: devex
  cli-compatibility: ">=0.9.0"
---

# DevEx CLI

DevEx installs and configures developer tools (languages, CLI tools, databases,
desktop apps) from YAML application definitions, using the platform's package
managers through plugins. These instructions assume the `devex` binary is on
`PATH`.

## Ground rules

- **Discover before acting.** Check the installed CLI's own help instead of
  copying examples from memory or old docs: flags change between versions.
- **Preview, then ask.** Every install or removal starts with a `--dry-run`
  preview that you show the user. Only run the real command after the user
  approves that exact plan.
- **Never escalate on your own.** Don't add `sudo`, don't pass `--force` to get
  past a conflict or a privilege check, and don't edit security settings to make
  a command pass. Report the problem and ask.
- **Stay non-interactive.** Bare `devex` (no subcommand) can start the guided
  setup TUI. Always name a subcommand and pass `--non-interactive` when running
  unattended.

## 1. Discover

```bash
devex --version
devex --help
devex install --help
devex list available --search docker --format json
devex list installed --format json
devex list categories
devex paths
```

- `devex list available` shows the application definitions DevEx knows.
  `--search`, `--category` and `--method` narrow it; `--format json` is for
  parsing.
- `devex list installed` shows what DevEx has recorded as installed.
- `devex paths` shows the config, data, state, cache, plugin and log
  directories in use.
- Use `--config PATH` to select a specific configuration file. Without it DevEx
  reads `$DEVEX_CONFIG_DIR/config.yaml` plus the shipped defaults.

## 2. Understand what will run

Two different things are involved:

- **Application definitions** are YAML files (`applications/<category>/<app>.yaml`,
  or inline entries under `applications:` in a `--config` file) with `name`,
  `description`, `category`, optional `role`, `depends_on`, `verify`,
  `config_files`, and `hooks` (`pre_install`/`post_install` with `shell`,
  `shell_init`, `alias`, `path`, or `systemd_user` actions), plus an ordered `install` list. Each
  `install` entry declares `provider`, optional `platforms`, and a section named
  after that provider. They describe *what* to install. `provider: config` has no
  section: it installs nothing and only applies `config_files` and `hooks`.
- **Plugins** are separate executables (`package-manager-apt`,
  `package-manager-dnf`, `tool-git`, `desktop-gnome`, …) that do the work on
  this platform. DevEx downloads the ones the platform needs from its registry,
  checksum-verified.

A complete application definition:

```yaml
name: jq
description: Command-line JSON processor
category: Utilities
install:
  - provider: apt
    platforms: [debian, ubuntu]
    apt:
      packages: [jq]
  - provider: brew
    platforms: [macos]
    brew:
      packages: [jq]
```

Inspect plugins with:

```bash
devex plugin list
devex plugin search apt
devex plugin info package-manager-apt
```

`--offline` and `--skip-plugin-download` stop plugin downloads. In that mode a
missing plugin makes the related step fail instead of being fetched; say so
rather than retrying online without asking.

## 3. Preview an install

```bash
devex install git --dry-run --config ./devex.yaml
devex install git docker --dry-run
devex install --categories Databases --dry-run
```

Show the user the preview: which applications, which package manager, any
dependencies DevEx adds (for example mise for languages or Docker for
databases), and any shell or desktop changes. Ask for approval of that plan.

Templates (`devex install --template ID`) can ask for inputs. When running
unattended, provide them with `--answer key=value` or `--answers FILE`; a
missing answer then fails instead of prompting.

## 4. Install (after approval)

```bash
devex install git --non-interactive --config ./devex.yaml
devex install git docker --non-interactive
```

Installs can need administrator rights for system packages. If DevEx reports
that authorization is required, stop and tell the user; let them run the
command themselves or set up credentials. Don't retry with `sudo`.

Not every package manager plugin supports fully unattended operation yet, so a
plugin may still fail where it would have prompted. Report that failure as-is.

## 5. Check status

```bash
devex status --app git --format json
devex status --format json
```

- Without `--app`, `--all` or `--category`, status checks every application
  DevEx has recorded.
- `status` exits `0` when every checked app is healthy, has warnings or can't be
  checked (`unknown`), and `1` when any app is `not_installed`, in `error`, or an
  `--app` name is unknown. Warnings go to stderr, so `--format json` stdout stays
  parseable.

## 6. Remove (preview and explicit approval required)

```bash
devex uninstall --app git --dry-run
devex uninstall --app git --non-interactive
devex uninstall --app neovim --keep-config --non-interactive
```

- Always run the `--dry-run` preview first and get the user's explicit approval
  for the exact apps and options.
- Managed config files and shell startup lines are reverted (restoring backed-up
  originals) and user data may be removed unless `--keep-config` / `--keep-data`
  are passed. Ask which the user wants.
- `--all`, `--category`, `--cascade`, `--remove-orphans`, `--cleanup-system` and
  `--remove-docker-data` can remove much more than one app or delete data
  permanently. Only use them when the user asked for exactly that, after a
  preview.
- Don't use `--force` to skip confirmations or to get past a dependency
  conflict. Explain the conflict and let the user decide.

## Exit codes and failures

- Commands exit `0` on success and `1` on a handled error. Don't assume more
  detailed exit codes, except for `status` (see above).
- Diagnostics are written to stderr; the log file path is under `devex paths`.
- A multi-app install or removal can partly succeed. Read the output for each
  application and report what succeeded and what didn't, instead of re-running
  everything.
- If a run is cancelled or fails midway, check `devex status --format json` and
  `devex list installed` before suggesting a retry. `devex recover` offers
  guided recovery; use it only with the user.
- Not every preview is guaranteed to be free of side effects in every plugin.
  Treat `--dry-run` as a plan to review, not as proof that nothing changes.

## Package maintenance

Preview metadata refresh with `devex update git --dry-run` and selected package
upgrades with `devex upgrade git --dry-run`. Show the plan and obtain approval
before running either operation; use `--non-interactive` for unattended runs.
`update` never upgrades packages, and `upgrade` never substitutes a system-wide
upgrade for the selected packages. Unsupported managers return errors; consult
`devex update --help` and the CLI README's capability table.

## Coding agent configuration and MCP servers

`devex agent diff` and `devex agent apply` render declarative `agents.yaml`
settings (instructions, model defaults, conservative permission presets,
allowed/denied command rules, `mcp_servers`, and optional `devex_mcp: true` for
`devex mcp serve`) into installed coding agents (`claude`, `codex`, `gemini`,
`opencode`) via the `tool-agents` plugin:

```bash
devex agent diff
devex agent apply --dry-run
devex agent apply
devex agent apply --agents claude,codex --preset strict
```

Always preview with `devex agent diff` (zero writes and zero external CLI
commands) and get user approval before running `devex agent apply`. Secrets in
`agents.yaml` must use `${env:VAR_NAME}` references (or `Bearer ${env:VAR_NAME}`
for `Authorization`); DevEx rejects literal tokens and warns (without printing
values) if existing native MCP configs contain literal secrets. If an older
`tool-agents` plugin rejects `mcp_servers`, update it with
`devex plugin update tool-agents`.

## Install or update this skill

Ask which agent and user/project scope the user wants. Preview that exact
selection, then install only after approval:

```bash
devex agent install-skill --agent codex --scope user --dry-run
devex agent install-skill --agent codex --scope user
```

A Codex install under `.agents/skills` is also visible to Kimi Code, so a Kimi
install skips when that shared copy exists. Codex still installs its own copy
when a Kimi-specific copy exists, but warns with the exact Kimi path to remove
so Kimi does not load DevEx twice. Use `--agent claude` for Claude Code, or
`--agent kimi` only for a Kimi-specific location. Project scope defaults to the
current working directory; `--project-dir PATH` selects another project.

The installer uses only the bundle embedded in the running CLI and works
offline. After a CLI upgrade, preview again and use `--overwrite` only if the
user wants to replace local edits; the prior directory is retained as a backup.
