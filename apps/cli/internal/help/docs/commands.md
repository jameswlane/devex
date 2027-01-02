# Command Reference

Complete reference for DevEx commands, flags, environment variables, and exit codes.

## Global Flags

All commands support these global flags:

- `--config <path>` - Config file (default: `$DEVEX_CONFIG_DIR/config.yaml`)
- `--dry-run` - Show what would be done without executing
- `--install-concurrency <int>` - Maximum concurrent installations (at least 1, default: `1`)
- `--install-git` - On macOS and Windows, install a missing Git without asking. Windows can still prompt for administrator rights.
- `--log-level <level>` - Log level (`debug`, `info`, `warn`, `error`; default: `info`)
- `--no-cache` - Bypass installation artifact and validation caches
- `--non-interactive` - Run without interactive prompts
- `--offline` - Use installed plugins and cached pinned installation artifacts only
- `--quiet`, `-q` - Suppress routine logs and notifications; preserve errors, results, and consent prompts
- `--skip-plugin-download` - Skip automatic plugin downloads
- `--verbose`, `-v` - Enable debug logging unless `log-level` is configured
- `--help`, `-h` - Show help for any command

`--version` is available on the root `devex` command only (`devex --version`).

## Core Commands

### `devex setup`

Interactive guided setup for programming languages, databases, coding agents, tools, shell, and themes.

```bash
devex setup [flags]
```

**Options:**
- `--ai-agents <strings>` - Optional AI coding agents to install
- `--ai-agents-preset <preset>` - Permission preset (`balanced` or `strict`)
- `--channel <name>` - Install channel (`official`, `mise`, `brew`, etc.; env: `DEVEX_CHANNEL`)
- `--git-email <email>` - Git email for automated setup, only when unset
- `--git-name <name>` - Git name for automated setup, only when unset
- `--no-defaults` - Skip the default tools; install only what you select
- `--non-interactive` - Run in non-interactive mode
- `--setup-config <path|url>` - Path or URL of a custom setup workflow file
- `--shell <shell>` - Shell for automated setup (`bash`, `zsh`, `fish`, and `powershell` on Windows)
- `--skip-default <strings>` - Skip a default tool by name
- `--windows-prerequisites <strings>` - On Windows, fix prerequisites without asking (`developer-mode`, `long-paths`, `powershell`, `windows-terminal`, or `all`)
- `-v, --verbose` - Enable verbose output

**Examples:**
```bash
# Start interactive setup
devex setup

# Automated setup with specific shell
devex setup --non-interactive --shell=fish
```

### `devex try`

Try what automated `devex setup` would install on a fresh Linux system, or name specific applications to install, inside a throwaway local Docker or Podman container. Reports what worked, what failed, and what could not be tried without changing this computer. Runs on Linux (including WSL) only.

```bash
devex try [apps...] [flags]
```

**Options:**
- `--allow-file <path>` - Copy one regular file from outside DevEx's config folders if the plan uses it (repeatable)
- `--keep` - Keep the container and print commands to open a shell in it and remove it
- `--timeout <duration>` - Stop the run after this duration (default `1h0m0s`)

Global flags such as `--config <path>` and `--dry-run` also apply (`--dry-run` works without a container engine).

**Examples:**
```bash
# Preview the image, files to copy, and upfront skips without an engine
devex try --dry-run

# Try what automated setup would install on a fresh system
devex try

# Try specific applications
devex try ripgrep Ollama

# Try a specific configuration file
devex try --config ./devex.yaml
```

### `devex init`

Initialize a new DevEx configuration or validate an existing one.

```bash
devex init [flags]
```

**Options:**
- `--export` - Export current configuration
- `-f, --force` - Overwrite existing configuration
- `--help-context` - Show contextual help for this command
- `--import <file>` - Import configuration from file
- `-i, --interactive` - Ask questions; with `--interactive=false`, pass `--profile`, `--import`, `--export` or `--validate` (default `true`)
- `-p, --profile <name>` - Use a predefined profile (`full-stack`, `backend`, `frontend`, `minimal`, `data-science`, `devops`, `game-development`, `mobile`)
- `-t, --templates` - Use the new template system (recommended)
- `--validate` - Validate existing configuration

**Examples:**
```bash
# Interactive setup wizard
devex init

# Initialize with a predefined profile
devex init --profile full-stack

# Minimal setup without interactive prompts
devex init --profile minimal

# Overwrite existing configuration
devex init --force

# Validate existing configuration
devex init --validate
```

### `devex install`

Install applications defined in your configuration, or execute a lifecycle template.

```bash
devex install [apps...] [flags]
```

**Options:**
- `--answer <key=value>` - Template input answer (repeatable)
- `--answers <file>` - YAML file containing template input answers (repeatable)
- `--approval <file>` - Signed plan approval file for `--expect-plan`
- `--categories <strings>` - Install apps from specific categories
- `--channel <name>` - Install channel to use (e.g., `official`, `mise`, `brew`; env: `DEVEX_CHANNEL`; not supported with `--template`)
- `--expect-plan <digest>` - Install only if the plan digest from `install --dry-run --format json` still matches
- `--format <format>` - Output format (`table`, `json`; JSON requires `--dry-run`, default `"table"`)
- `--help-context` - Show contextual help for this command
- `--non-interactive` - Install without the TUI; fail instead of prompting for template inputs
- `--rollback-on-failure` - Roll back reversible steps if installation fails
- `--template <id|path>` - Install a DevEx lifecycle template by ID or path

**Examples:**
```bash
# Install default applications
devex install

# Install specific applications
devex install Docker git Python

# Install by category
devex install --categories "Development Tools"

# Select an install channel
devex install neovim --channel snap

# Preview plan without installing
devex install git --dry-run --format json

# Install a lifecycle template
devex install --template databases --answer databases=postgres,redis --non-interactive
```

### `devex uninstall`

Remove installed applications using their saved installation definitions or the current catalog. Takes no positional arguments.

```bash
devex uninstall [flags]
```

**Options:**
- `--all` - Uninstall all applications (requires confirmation)
- `--app <name>` - Name of one application to uninstall (a comma is part of the name)
- `--apps <strings>` - Comma-separated list of applications to uninstall
- `--backup` - Back up configuration and data files first; keep the application installed if the backup fails
- `--cascade` - Allow noncritical dependency conflicts
- `--category <name>` - Uninstall all applications in a category (case-insensitive)
- `--cleanup-system` - Clean up system files (service files, desktop files, icons)
- `--force` - Skip confirmation prompts
- `--forget <name>` - Clear only the tracking record and saved definition without running a package manager
- `--keep-config` - Keep configuration files and shell startup lines
- `--keep-data` - Keep user data and databases
- `--remove-docker-data` - Permanently delete Docker's images, containers and volumes with Docker, on Linux and Windows
- `--remove-orphans` - Remove orphaned dependencies
- `--stop-services` - Stop services before uninstalling

**Examples:**
```bash
# Remove a specific application
devex uninstall --app Docker

# Remove multiple applications
devex uninstall --apps "git,Docker"

# Remove an entire category
devex uninstall --category "Development Tools"

# Clear tracking record only
devex uninstall --forget curl
```

### `devex add`

Add an application to your configuration, interactively or by name (takes at most one application).

```bash
devex add [application-name] [flags]
```

**Options:**
- `-c, --category <name>` - Filter by application category (with `--custom`: category for the new app)
- `--custom` - Define a custom tool not in the catalog (paired with `--<platform>-method`, `--<platform>-package`, `--<platform>-pre-install`, `--<platform>-post-install`, and `--description`)
- `--dry-run` - Show what would be added without making changes
- `--force` - Replace an existing definition of the same name (backs up first)
- `--format <format>` - Output format (`table`, `json`; default `"table"`)
- `-s, --search <term>` - Search for applications
- `-y, --yes` - Accept the preview and add dependencies

**Examples:**
```bash
# Interactive application browser
devex add

# Add a specific application
devex add git

# Search for tools
devex add --search docker
```

### `devex remove`

Remove one or more applications from your configuration, or remove resources created by a lifecycle template. DevEx checks every name first, so one bad name removes nothing. Dependents are also matched when `depends_on` names a package, tool, or command that an application installs on the current platform.

```bash
devex remove [application-name...] [flags]
```

**Options:**
- `--answer <key=value>` - Template input answer (repeatable)
- `--answers <file>` - YAML file containing template input answers
- `--cascade` - Also remove every application that depends on the named ones, directly or indirectly
- `--dry-run` - Show what would be removed without making changes
- `-f, --force` - Force removal even if dependencies exist
- `--format <format>` - Output format (`table`, `json`, `yaml`; default `"table"`)
- `--no-backup` - Don't create a backup before removal (`devex undo` then cannot undo it)
- `--non-interactive` - Fail instead of prompting for missing template inputs
- `--run <id>` - Template install run to remove (`latest` or run ID, default `"latest"`)
- `--template <id|path>` - Remove resources created by a lifecycle template

**Examples:**
```bash
# Remove an application from configuration
devex remove git

# Remove multiple applications at once
devex remove ripgrep fzf

# Preview removal without changing files
devex remove git --dry-run

# Remove lifecycle template resources
devex remove --template databases --run latest --force
```

### `devex list`

List installed applications, available catalog applications, or categories.

```bash
devex list <subcommand> [flags]
```

Subcommands: `installed`, `available`, `categories`. `devex list available` warns on stderr with a suggestion when a configured application is skipped for an unknown word in its `platforms` list.

**Options:**
- `-c, --category <name>` - Filter by category
- `-f, --format <format>` - Output format (`table`, `json`, `yaml`; default `"table"`)
- `--interactive` - Interactive selection mode
- `--method <method>` - Filter by installation method
- `--recommended` - Show only recommended applications
- `-s, --search <term>` - Search applications by name or description
- `-v, --verbose` - Show detailed information

### `devex status`

Check the installation status, health, and configuration drift (`config_changed`, `config_edited`, `config_missing`, `config_unknown`; in `config_drift` in JSON and YAML, never changing the exit code) of applications. Takes no positional arguments.

```bash
devex status [flags]
```

**Options:**
- `--all` - Check all installed applications
- `--answer <key=value>` - Template input answer
- `--answers <file>` - YAML file containing template input answers
- `-a, --app <strings>` - Specific applications to check
- `-c, --category <name>` - Check applications by category
- `--fix` - Attempt to fix common issues
- `-f, --format <format>` - Output format (`table`, `json`, `yaml`; default `"table"`)
- `--non-interactive` - Fail instead of prompting for missing template inputs
- `--run <id>` - Template install run to inspect (default `"latest"`)
- `--template <id|path>` - Check a DevEx lifecycle template by ID or path
- `-v, --verbose` - Show detailed status information

**Examples:**
```bash
# Check all installed applications
devex status --all

# Check specific apps
devex status --app "git,Docker,Python"

# JSON output for scripts
devex status --all --format json
```

### `devex update` and `devex upgrade`

`devex update` refreshes package repository metadata once per selected package manager without upgrading packages. `devex upgrade` upgrades packages belonging to selected applications. An application the catalog pins, such as Antigravity on Linux, is reinstalled when the installed version differs from the pin; if that fails, the old version is kept. For applications with hooks, `devex upgrade` also removes old DevEx-managed startup lines that the updated definition no longer declares. When DevEx can't upgrade an application, it says why. If a listed application cannot run on this machine (including one with an unknown platform target), both `devex update` and `devex upgrade` stop with an error. Under `--dry-run`, DevEx asks each installed plugin to preview its operation for up to 30 seconds; if a plugin does not answer in time, DevEx prints `<manager>: the plugin did not answer within 30s. Try again` (or the app name for a plugin step) and keeps the operation in the plan.

```bash
devex update [apps...] [flags]
devex upgrade [apps...] [flags]
```

**Options:**
- `--categories <strings>` - Select applications by category
- `--dry-run` - Show exact plugin arguments without executing
- `--non-interactive` - Run without interactive prompts

## Configuration Management

### `devex config`

Manage DevEx configuration files, backups, environments, team configs, and versions.

```bash
devex config <subcommand> [flags]
```

Available subcommands: `apply`, `backup`, `diff`, `edit`, `effective`, `environment` (`env`), `export`, `import`, `inheritance`, `show`, `team`, `undo`, `validate`, `version`.

#### `devex config apply`

Update `config_files`, `shell_init`, `path`, `alias`, and `systemd_user` for installed applications on their installed channel without installing packages, running hook commands, or calling plugins. Keeps edited or deleted files and fails if a file cannot be copied.

```bash
devex config apply [app...] [--dry-run]
```

#### `devex config show`

Display configuration file status, sizes, modification times, validation status, and the count and IDs of backups created by `devex config backup create`.

```bash
devex config show [flags]
```

**Options:**
- `-d, --detailed` - Show detailed information
- `-f, --format <format>` - Output format (`table`, `json`, `yaml`; default `"table"`)

#### `devex config validate`

Validate the canonical DevEx configuration files and the `applications` list in the CLI config file (`$DEVEX_CONFIG_DIR/config.yaml`, or `--config` / `DEVEX_CONFIG`) for syntax and logic errors. Warns (also with `--strict`) when two or more applications write the same `config_files` destination. Takes no file arguments.

```bash
devex config validate [flags]
```

**Options:**
- `-f, --format <format>` - Output format (`table`, `json`; default `"table"`)
- `--strict` - Treat unknown keys, unchecked providers, and unvalidated plugin sections on this platform as errors

#### `devex config backup`

Manage configuration backups.

```bash
devex config backup <action> [flags]
```

**Actions:**
- `create` - Create a new backup (`-c/--compress` default `true`, `-d/--description`, `--no-tui`, `-t/--tags`)
- `list` - List available backups (`-f/--filter`, `-l/--limit`, `-o/--output` default `"table"`)
- `restore <backup-id>` - Restore from backup (`-f/--force`)
- `delete <backup-id>` - Delete a backup (`-f/--force`)
- `compare <backup-id-1> <backup-id-2>` - Compare two backups
- `push <backup-id>` / `pull <backup-id>` / `remote` - Sync encrypted backups with S3-compatible storage

**Examples:**
```bash
# Create backup with description
devex config backup create --no-tui --description "Before team template"

# Create tagged backup
devex config backup create --no-tui --description "Pre-migration" --tags "migration,v2"

# List backups
devex config backup list

# Restore a backup
devex config backup restore backup-20240115-143022
```

#### `devex config export`

Pass `--no-tui` for now. Without it, `config backup create`, `config export`, `cache cleanup` and `cache metrics` show a progress bar but do nothing ([#1416](https://github.com/jameswlane/devex/issues/1416)).

Export configuration files to YAML, JSON, or a tar bundle.

```bash
devex config export [flags]
```

**Options:**
- `--bundle` - Create a bundled archive
- `--compress` - Compress the output (with `--bundle`)
- `--exclude <strings>` - Config types to exclude
- `-f, --format <format>` - Export format (`yaml`, `json`; use `--bundle` for an archive; default `"yaml"`)
- `--include <strings>` - Config types to include (`applications`, `environment`, `system`, `desktop`)
- `--no-tui` - Disable TUI progress display
- `-o, --output <path>` - Output file (defaults to a dated file in the current directory)

**Examples:**
```bash
# Export as YAML
devex config export --no-tui --format yaml

# Create compressed bundle for team sharing
devex config export --no-tui --bundle --compress --output team-config.tar.gz
```

#### `devex config import`

Import configuration from a local YAML, JSON, or tar bundle file.

```bash
devex config import <file> [flags]
```

**Options:**
- `--backup` - Changed existing files are always backed up (default `true`)
- `--dry-run` - Show what would be imported without applying
- `--force` - Accept imported values for conflicts
- `--format <format>` - Output format (`table`, `json`; default `"table"`)
- `--merge` - Recursively merge with existing configuration (default `true`)
- `--validate` - Semantic validation is always performed before import (default `true`)

**Examples:**
```bash
# Preview import
devex config import team-config.yaml --dry-run

# Import and merge
devex config import team-config.tar.gz --merge
```

#### `devex config edit` and `devex config diff`

```bash
devex config edit [config-type] [flags]
devex config diff [backup-id] [flags]
```

- `edit` options: `-e, --editor <cmd>` (defaults to `$EDITOR` or `vim`); config types: `applications`, `environment`, `system`, `desktop`, `all`.
- `diff` options: `-b, --backup <id>` (backup ID from `devex config backup list`; defaults to the latest backup that holds the user configuration; YAML file paths are not accepted), `-t, --tool <cmd>` (default `diff`, `fc` on Windows; accepts arguments such as `vimdiff` or `"code --diff"`; VS Code gets `--wait` and `--diff` automatically; other graphical tools must wait because the backup's copy is deleted on exit). Compares `$DEVEX_CONFIG_DIR/config` with the backup; `config.yaml` and `$DEVEX_DATA_DIR/config` are not compared.

#### `devex config version`

Track, check compatibility, migrate, and roll back configuration versions (`show`, `list`, `update`, `compatibility`, `migrate`, `rollback`).

## Template Management

### `devex template`

Manage built-in lifecycle templates and custom configuration templates. To execute a lifecycle template, use `devex install --template <id>`, `devex status --template <id>`, `devex maintain --template <id>`, and `devex remove --template <id>`.

```bash
devex template <subcommand> [flags]
```

**Subcommands:**
- `list` - List available templates (`--format`, `--include-user`, `--source`, `--updates-only`)
- `info <template-name>` - Show detailed template information (`--format`)
- `plan <id-or-path>` - Build and display a template execution plan (`--action`, `--answer`, `--answers`, `--format`, `--non-interactive`)
- `validate <id-or-path>` - Validate a template schema (`--format`)
- `status` - Show template system summary (`--format`)
- `check-updates` - Check for available built-in template updates (`--format`)
- `init` - Initialize template versioning system
- `update [template-name]` - Record the built-in template versions shipped with this release (`--all`, `-f/--force`, `--format`)
- `custom` - Manage custom templates (`create`, `export`, `info`, `install`, `list`, `remove`, `update`); see `devex help templates` for removal and undo details

## Cache Management

### `devex cache`

Manage installation, download, and validation caches.

```bash
devex cache <subcommand> [flags]
```

**Subcommands:**
- `cleanup` - Remove expired and least-used entries, including verified downloads past `--max-age` (default 30 days; accepts days such as `30d` or durations such as `720h`) or over `--max-size`. Keeps performance metrics. (`--dry-run` lists each entry that would be removed with key, type, size, created time, and reason: `expired`, `over max age`, or `over max size`; `--no-tui`). A `.deb` upgrade that fails partway can't go back to a version whose download was removed.
- `clear` - Remove all cached items, including verified downloads and performance metrics (`-f/--force`)
- `config` - Show cache directories (including verified download folders) and size and age limits
- `list` - List cached items, including verified downloads (type `download`, SHA256 as key) and performance metrics (type `performance`). Uses of these files are not recorded, so `USAGE` is `-` and `LAST USED` is when the file was stored (`--type`, `-v/--verbose`)
- `metrics [application]` - Show installation duration, success, and timestamp for every application or one, newest first (`-l/--limit` default 20, `--no-tui`)
- `remove <key>` - Remove a specific cached item (use the SHA256 key for a verified download)
- `stats` - Show cache statistics and usage information, including verified downloads and performance metrics

Downloads from system-wide (root) installs in `/var/cache/devex/artifacts` are included only with `sudo` (`sudo devex cache stats`, `list`, `remove`, `cleanup`, or `clear`). Without `sudo`, those commands print the `sudo` command to run when there may be some.

**Examples:**
```bash
# Clean cache older than 30 days (accepts days like 30d or durations like 720h)
devex cache cleanup --no-tui --max-age 30d

# Limit cache size
devex cache cleanup --no-tui --max-size 500MB

# Show cache statistics and metrics
devex cache stats
devex cache metrics --no-tui
```

## Recovery, Plugins, and System Commands

### `devex undo`, `devex rollback`, and `devex recover`

- `devex undo [operation-id]` - Undo recent configuration, `config apply`, custom template, or setup changes (`-f/--force`, `--format`, `--limit`, `--list`, `--status`). For `add`, `remove`, and `init`, undo puts back only the files the command changed, refuses if any was edited since (even with `--force`), and fails without skipping to an earlier operation when the last operation cannot be undone. For `config apply`, undo refuses and changes nothing if any file, DevEx startup block, unit, record, or saved definition changed since (lines outside the DevEx block may change).
- `devex rollback` - Restore an uninstalled application, its tracking, and optionally backed-up config files, shell startup lines, and data files, or compensate a lifecycle run (`--app`, `--force`, `--format`, `--list`, `--restore-config`, `--restore-data`, `--run`)
- `devex recover` - Guided error analysis and recovery (`--analyze-last`, `--dry-run`, `--error`, `--execute`, `-f/--format`, `--list-options`, `--operation`)

### `devex plugin`

Install, inspect, run, update, and remove DevEx plugins (`info`, `install`, `list`, `registry`, `remove`, `run`, `schema`, `search`, `update`).

```bash
devex plugin list --format json
devex plugin install tool-stackdetector
devex plugin update --all
```

### `devex platform`, `devex paths`, and `devex system`

- `devex platform [--format table|json]` - Inspect the current OS, distribution, and architecture without initializing plugins
- `devex paths` - Show resolved DevEx directories (config, data, state, cache, binary, plugins, backups, logs)
- `devex system` - Prints the plugin commands that manage system settings (`tool-shell`, `tool-git`, `desktop-gnome`, `desktop-kde`); takes no subcommands

### Additional Commands

- `devex agent` - Manage coding agent integrations (`apply`, `diff`, `doctor`, `init`, `install-skill`, `login`, `sandbox`, `skills`)
- `devex approval` - Sign and verify installation plan approvals (`keygen`, `sign`, `verify`)
- `devex detect` - Detect technologies in a project (`analyze`, `apply`, `suggest`)
- `devex devcontainer generate` - Generate `.devcontainer/devcontainer.json` and a `Dockerfile`
- `devex dotfiles` - Deploy files from a dotfiles Git repository (`rollback`, `status`, `sync`)
- `devex inventory` - Export DevEx-managed applications and check package and configuration drift (`--check` fails on all drift, including edited files, and on an invalid `applications:` list; `--format`, `--include-hostname`, `--include-unmanaged`)
- `devex maintain` - Maintain resources created by lifecycle templates
- `devex mcp serve` - Serve DevEx tools and resources over Model Context Protocol stdio
- `devex policy show` - Show the active organization installation policy
- `devex profile` - Create and switch between named configuration profiles (`create`, `list`, `show`, `switch`)
- `devex remote install` - Install applications on another host over SSH
- `devex runs` - Inspect recorded lifecycle runs and audit events (`audit`, `list`, `operations`, `resources`, `resume`, `show`)
- `devex self-update` - Check for or install a verified DevEx CLI release (`--check`, `--pre`, `--rollback`, `--version`)
- `devex shell [shell-name]` - Switch your default login shell (`bash`, `zsh`, `fish`) on Linux and macOS (not supported on Windows; pick a shell in Windows Terminal under Settings > Startup > Default profile)

### `devex completion`

Generate shell autocompletion scripts.

```bash
devex completion bash > /etc/bash_completion.d/devex
devex completion zsh > "${fpath[1]}/_devex"
devex completion fish > ~/.config/fish/completions/devex.fish
devex completion powershell > devex.ps1
```

### `devex help`

Show help information with the interactive viewer or search topics. In non-interactive mode (`--non-interactive`, `DEVEX_NONINTERACTIVE=1`, or `non-interactive: true` in `config.yaml`) it prints the command list instead.

```bash
devex help [command|topic] [flags]
```

**Options:**
- `-l, --list` - List all available topics
- `--non-interactive` - Run in non-interactive mode
- `-s, --search <term>` - Search help topics

## Advanced Usage

### Environment Variables

Every global flag except `--help` and `--version` has a `DEVEX_<FLAG>` variable, with dashes replaced by underscores. The config, data, state, and cache directories must be absolute paths.

- `DEVEX_CONFIG_DIR` - Override config directory (default: `~/.config/devex`)
- `DEVEX_DATA_DIR` - Override data directory (default: `~/.local/share/devex`)
- `DEVEX_STATE_DIR` - Override state directory, including `logs/` (default: `~/.local/state/devex`)
- `DEVEX_CACHE_DIR` - Override cache directory (default: `~/.cache/devex`)
- `DEVEX_TEAM_CONFIG_DIR` - Override team configuration directory (default: `$DEVEX_CONFIG_DIR/team`)
- `DEVEX_CONFIG` - Config file path (default: `$DEVEX_CONFIG_DIR/config.yaml`)
- `DEVEX_LOG_LEVEL` - Set log level (`debug`, `info`, `warn`, `error`)
- `DEVEX_VERBOSE` - Enable debug logging unless a log level is configured (`DEVEX_DEBUG` and `DEBUG` are lower-priority aliases)
- `DEVEX_QUIET` - Suppress routine logs and notifications
- `DEVEX_DRY_RUN` - Show what would be done without executing in commands that support `--dry-run`
- `DEVEX_NONINTERACTIVE` - Run without interactive prompts (`DEVEX_NON_INTERACTIVE` also accepted)
- `DEVEX_OFFLINE` - Use installed plugins and cached pinned installation artifacts only
- `DEVEX_NO_CACHE` - Bypass installation artifact and validation caches
- `DEVEX_INSTALL_CONCURRENCY` - Maximum concurrent installations (at least 1)
- `DEVEX_SKIP_PLUGIN_DOWNLOAD` - Skip automatic plugin downloads
- `DEVEX_NO_UPDATE_CHECK` - Set to `1` to disable background release update checks
- `DEVEX_KEEP_AWAKE` - Set to `false` to let a Mac go to sleep during installs (config key: `keep_awake`)
- `DEVEX_CHANNEL` - Preferred install channel
- `DEVEX_ENV` - Active DevEx environment/profile name
- `DEVEX_PLUGIN_REGISTRY_URL` - Override plugin registry URL
- `DEVEX_PLUGIN_DIR` - Override plugin installation directory
- `DEVEX_STATE_DB` - Override lifecycle template state database path (`DEVEX_STATE_DB_PATH` also accepted)
- `DEVEX_BACKUP_PASSPHRASE` - Passphrase for encrypting/decrypting remote backups
- `DEVEX_DOTFILES_REPOSITORY` / `DEVEX_DOTFILES_REF` - Default repository and ref for `devex dotfiles sync`

### Configuration File Precedence

1. Command-line flags
2. Environment variables (`DEVEX_*`)
3. Configuration files (`$DEVEX_CONFIG_DIR/config.yaml`, user/team/environment overrides)
4. Shipped defaults (`$DEVEX_DATA_DIR/config/`)

### Exit Codes

- `0` - Success
- `1` - Failure (including unknown commands or flags, invalid configuration, failed installations, or a `devex status` that finds an `error` or `not_installed` application, or gets an `--app` name it does not know; `warning` and `unknown` results alone exit 0)
- `3` - Partial completion with no failures (for example, `devex try` when nothing failed but some steps could not be tried or checked, or installs waiting for Docker or another Windows terminal)
- Other non-zero exit codes - Passed through when an invoked plugin or child process exits with a non-zero status

### Scripting and Automation

```bash
# Check installed application status (exits 0 if all checked apps are healthy)
devex status --all --format json

# Install with error handling
if ! devex install --non-interactive; then
    echo "Installation failed"
    exit 1
fi

# Batch operations
devex config backup create --no-tui --description "Automated backup $(date +%Y%m%d)"
devex install --dry-run > planned-changes.txt
```

---

*For more detailed help on any command, use `devex <command> --help` or the interactive help system with `devex help`.*
