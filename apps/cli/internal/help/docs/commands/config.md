# devex config

Manage DevEx configuration files, backups, and settings.

## Synopsis

```bash
devex config <subcommand> [flags]
```

## Description

The `config` command manages DevEx configuration files, including viewing status, editing, validating, comparing, backing up, exporting, importing, managing environments and team configs, and tracking configuration versions.

Shipped defaults live in `~/.local/share/devex/config/` and user overrides live in `~/.config/devex/config/`, organized into canonical directories:
- `applications/` - Per-application YAML definitions
- `environments/` - Programming languages, fonts, and shell settings
- `system/` - Git, global theme, SSH, and terminal settings
- `desktop/` - Desktop environment settings (optional)

CLI settings (such as `stack` and `channels`) live in `~/.config/devex/config.yaml`. Plugin settings live in `~/.config/devex/config/plugins.yaml`.

## Subcommands

### `devex config apply`

Update the configuration of installed applications (`config_files`, `shell_init`, `path`, `alias`, and `systemd_user`) without installing packages, running hook commands (`shell`, `copy`, or `sleep`), or calling plugins.

```bash
devex config apply [app...] [flags]
```

**Options:**
```
      --dry-run           Show changes without applying them
```

Without names, `devex config apply` checks every installed application that the configuration still defines and prints `Skipped <app>: <reason>` for any it cannot update. With names, it refuses the whole request without changing anything if any named application cannot be updated. It always uses the installed channel, so a changed channel preference causes no switch. Files you edited or deleted are kept (DevEx copies files and does not link them). A file that cannot be copied makes the command fail, unlike `devex install`, which only warns for package-backed applications. On Windows, it updates the DevEx block in every PowerShell profile, and changes nothing for an application while an edition can't load its profile. Run `devex undo` to reverse the last apply if nothing it touched changed since.

**Examples:**
```bash
# Preview configuration updates for installed applications
devex config apply --dry-run

# Apply configuration updates for one application
devex config apply neovim
```

### `devex config show`

Display status, sizes, modification times, and validation status for your DevEx configuration files, and count and list backups created by `devex config backup create` by ID. It also shows the machine name that DevEx looks for, and the tier that each application comes from.

```bash
devex config show [flags]
```

**Options:**
```
  -d, --detailed          Show detailed information
  -f, --format string     Output format (table, json, yaml) (default "table")
```

**Examples:**
```bash
# Show configuration summary
devex config show

# Show detailed configuration information
devex config show --detailed

# Show as JSON for scripting
devex config show --format json
```

### `devex config validate`

Validate the canonical DevEx configuration files and the `applications` list in the CLI config file (`$DEVEX_CONFIG_DIR/config.yaml`, or the file named by `--config` / `DEVEX_CONFIG`) for syntax and logic errors. It takes no file arguments.

For the `applications` list in the CLI config file, `devex config validate` reports the same error `devex install` reports and exits non-zero (severity `error`, category `schema` or the underlying finding's category such as `install_method_unknown`, `file` set to the config file path, `field` set to `applications` or the key at fault, such as `install[0].provider`). This covers malformed definitions, unknown application names, `applications:` with no value, and a `--config` file with no `applications` list. Unknown keys in a definition in the list are warnings, or errors with `--strict`. The MCP tool `validate_config` checks this list too.

An unknown word in an application's `platforms` list is always a warning (even with `--strict`), with a suggestion when a known platform name is close, because it can name a real distribution DevEx does not list.

When two or more applications, including their dependencies, write the same `config_files` destination, validation emits a warning (`application_conflict`) naming the applications and the destination. It stays a warning even with `--strict`.

DevEx also warns (in `devex config validate` and on stderr for other commands unless `--quiet` is set) when the CLI config file (`$DEVEX_CONFIG_DIR/config.yaml` or `--config`) contains sections read only from configuration tiers: `plugins` (`plugins.yaml`), `agents` (`agents.yaml`), `git`, `ssh`, `terminal`, and `global_theme` (`dotfiles.yaml`), `terminal_applications` (`terminal.yaml`), `terminal_optional_applications` (`terminal-optional.yaml`), `desktop_applications` (`desktop.yaml`), `desktop_optional_applications` (`desktop-optional.yaml`), `database_applications` (`databases.yaml`), `programming_languages` (`programming-languages.yaml`), `fonts` (`fonts.yaml`), `shell` (`shell.yaml`), and `security` (`$DEVEX_CONFIG_DIR/security.yaml`).

When no provider list is available (offline with no cached index and no installed provider plugins), provider names cannot be checked. Without `--strict`, applications get a missing catalog metadata warning, `stack.<role>` providers get a `provider_unchecked` warning (`config.yaml`), and the command succeeds. With `--strict`, validation fails with a `provider_unchecked` error for each distinct application provider and each `stack.<role>` provider. `official` and `native` in the stack (except for `vcs-host`, which always names a provider) and the built-in `plugin`, `script` and `config` methods are never reported. `stack.vcs-host` gets the same `provider_unchecked` warning, or error with `--strict`, when a provider list is available but no manifest in it declares the `vcs-host` role.

An install option's provider section (or the flags of a `provider: plugin` command) whose plugin is not installed, cannot be asked, or is older than the command's `@minVersion` is reported as `plugin_unvalidated` when you defined the section (it differs from DevEx's shipped or registry catalog for that app), the option matches this platform, and the provider supports this platform. It is a warning normally and an error with `--strict`. The shipped catalog alone passes `--strict` with no plugins installed. Installing the plugin with `devex plugin install <plugin>` and validating again clears it. `plugins.<name>` blocks that cannot be checked are warnings normally and errors with `--strict`, except blocks that only set `enabled` or package managers that do not run on this platform stay warnings. `install`, `update`, and `upgrade` are not stopped. The MCP tool `validate_config` never runs plugins, so it reports user-written plugin sections as `plugin_unvalidated` and providers absent from the registry index as `provider_unchecked`, and directs callers to `devex config validate`.

```bash
devex config validate [flags]
```

**Options:**
```
  -f, --format string     Output format (table, json) (default "table")
      --strict            Treat unknown keys, unchecked providers, and unvalidated plugin sections as errors
```

**Examples:**
```bash
# Validate all configuration files
devex config validate

# Strict validation with JSON output
devex config validate --strict --format json
```

### `devex config backup`

Create, restore, compare, and manage backups of your DevEx configuration.

```bash
devex config backup <action> [flags]
```

#### Actions

**create** - Create a new backup (takes no positional arguments)
```bash
devex config backup create [flags]
```

**Options:**
```
  -c, --compress            Compress the backup (default true)
  -d, --description string  Backup description
      --no-tui              Disable TUI progress display
  -t, --tags strings        Tags for the backup
```

Backups created with `devex config backup create` hold only your user configuration files in `$DEVEX_CONFIG_DIR/config` (`~/.config/devex/config/` on Linux). Automatic backups taken before `devex add`, `devex remove`, and `devex init` hold `$DEVEX_CONFIG_DIR/config`, `$DEVEX_DATA_DIR/config`, and `$DEVEX_CONFIG_DIR/config.yaml`. A user configuration folder that is itself a symbolic link (dotfiles) can be backed up; a symbolic link to a folder inside it cannot, and backup creation fails naming it. Pass `--no-tui` for now. Without it, `config backup create`, `config export`, `cache cleanup` and `cache metrics` show a progress bar but do nothing ([#1416](https://github.com/jameswlane/devex/issues/1416)).

The backup list is stored in `.backup-metadata.json` inside the backups folder (`$DEVEX_DATA_DIR/backups`, `~/.local/share/devex/backups` on Linux). If that file is missing, damaged, or unreadable, the next command that creates or pulls a backup rebuilds it from the backups in the folder; deleting a backup rebuilds a damaged or unreadable list too, but leaves a missing file alone. A damaged or unreadable list file is kept as `.backup-metadata.json.damaged-<date>-<time>`, and the command prints a warning that names it. If a backup's `metadata.json` cannot be used for the rebuild, the command fails, names that backup, and changes nothing; repair that file or move the backup folder elsewhere, then run the command again. The exception is a backup folder without a `metadata.json` when the list file was missing or held only `null`, as older versions wrote after the last backup was deleted: it is left out of the list with a warning.

Restoring gives each file and folder the read, write, and execute permissions for owner, group, and others that it had when backed up. Setuid, setgid, and sticky bits are never restored. Backups created with an older version do not record folder permissions (their `metadata.json` has no `folders`), so existing folders keep their permissions and new folders get `0750`. Windows has no such permissions, so permission restoration does not apply there.

If a backup cannot be written completely (for example, because the disk is full), `devex config backup create` fails and leaves neither an incomplete backup nor an entry in the backup list.

**Examples:**
```bash
# Create a simple backup
devex config backup create --no-tui

# Create backup with description
devex config backup create --no-tui --description "Before team template"

# Create compressed backup with tags
devex config backup create --no-tui --compress --description "Migration prep" --tags "migration,v2,production"
```

**list** - List available backups
```bash
devex config backup list [flags]
```

**Options:**
```
  -f, --filter string       Filter backups by ID, type, or tag
  -l, --limit int           Limit number of results
  -o, --output string       Output format (table, json, yaml) (default "table")
```

**restore <backup-id>** - Restore whatever parts the backup holds, each to its own location, after taking a pre-restore backup of the same parts (backups from older versions still restore)
```bash
devex config backup restore <backup-id> [flags]
```

**Options:**
```
  -f, --force               Skip confirmation prompt
```

**delete <backup-id>** - Delete a specific backup
```bash
devex config backup delete <backup-id> [flags]
```

**Options:**
```
  -f, --force               Skip confirmation prompt
```

**compare <backup-id-1> <backup-id-2>** - Compare two configuration backups
```bash
devex config backup compare <backup-id-1> <backup-id-2>
```

Compares the files in both backups by content, whether compressed or uncompressed, and lists files added (only in the second backup), removed (only in the first), or modified, or prints `No differences found` (a new modification time alone is not a difference). Files in your user configuration are named by their path inside it (such as `system/git.yaml`), and files from other locations by their full path. Any location that only one of the two backups holds is not compared, and the output names it.

**push / pull / remote** - Sync encrypted backups with S3-compatible remote storage (`backup.remote`, encrypted using `DEVEX_BACKUP_PASSPHRASE`)
```bash
DEVEX_BACKUP_PASSPHRASE=... devex config backup push backup-20240817-143022
devex config backup remote --format json
DEVEX_BACKUP_PASSPHRASE=... devex config backup pull backup-20240817-143022
```

### `devex config export`

Export configuration files to YAML, JSON, or a tar bundle. Writes to a file in the current directory unless `--output` is specified.

```bash
devex config export [flags]
```

**Options:**
```
      --bundle              Create a bundled archive
      --compress            Compress the output (with bundle)
      --exclude strings     Config types to exclude
  -f, --format string       Export format (yaml, json, bundle, archive) (default "yaml")
      --include strings     Config types to include (applications, environment, system, desktop, or machines for the folders of all machines)
      --no-tui              Disable TUI progress display
  -o, --output string       Output file (defaults to a dated file in the current directory)
```

**Examples:**
```bash
# Export all configs to a YAML file
devex config export --no-tui

# Export as JSON file
devex config export --no-tui --format json --output my-config.json

# Create a compressed tar bundle
devex config export --no-tui --bundle --compress --output devex-config.tar.gz

# Export only specific config types
devex config export --no-tui --include applications,environment

# Leave out the folders for single machines
devex config export --no-tui --exclude machines
```

### `devex config import`

Import configuration from a local YAML, JSON, or tar bundle file created by `devex config export`.

```bash
devex config import <file> [flags]
```

**Options:**
```
      --backup              Changed existing files are always backed up (default true)
      --dry-run             Show what would be imported without applying
      --force               Accept imported values for conflicts (also required to replace changed files)
      --format string       Output format (table, json) (default "table")
      --merge               Recursively merge with existing configuration; --merge=false replaces supplied files (default true)
      --validate            Semantic validation is always performed before import (default true)
```

**Examples:**
```bash
# Import from local YAML file
devex config import team-config.yaml

# Preview changes without writing
devex config import team-config.yaml --dry-run

# Import from a compressed bundle
devex config import devex-config.tar.gz --merge

# Accept conflicting values during import
devex config import new-setup.json --force
```

### `devex config edit`

Edit configuration files with your preferred editor.

```bash
devex config edit [config-type] [flags]
```

Available config types: `applications`, `environment`, `system`, `desktop`, `all`.

**Options:**
```
  -e, --editor string       Editor to use (defaults to $EDITOR or vim)
```

**Examples:**
```bash
# Edit applications configuration
devex config edit applications

# Edit system configuration with a specific editor
devex config edit system --editor nano

# Open all configuration files
devex config edit all
```

### `devex config diff`

Compare each file in your user configuration folder (`$DEVEX_CONFIG_DIR/config`, `~/.config/devex/config` on Linux) with its copy in a backup: the backup ID you pass, or the latest backup that holds the user configuration. Backup IDs come from `devex config backup list`. A path to a YAML file is not accepted.

Files on only one side are listed as only in the backup or not in the backup. Identical files are not shown, and the command prints `No differences found` if nothing differs. Differences do not change the exit status.

`devex config diff` compares only the files in `$DEVEX_CONFIG_DIR/config`, so `config.yaml` and the catalog in `$DEVEX_DATA_DIR/config` (where `devex add` writes) are not compared; its output says `Only the files in <dir> were compared.` If no backup holds the user configuration, it exits with an error telling you to run `devex config backup create`.

```bash
devex config diff [backup-id] [flags]
```

**Options:**
```
  -b, --backup string       Backup ID to compare against (same as the positional argument)
  -t, --tool string         Diff command to run, optionally with arguments; quote parts that contain spaces (default "diff", or "fc" on Windows)
```

For VS Code, DevEx adds `--wait` and `--diff` itself. Any other graphical tool must be told to wait, because the backup's copy is deleted when the tool exits.

**Examples:**
```bash
# Compare with the latest backup
devex config diff

# Compare with a specific backup
devex config diff backup-20240817-143022

# Use a specific diff tool
devex config diff --tool vimdiff
devex config diff --tool "code --diff"
```

### `devex config version`

Track, check compatibility, migrate, and roll back configuration versions.

```bash
devex config version <subcommand> [flags]
```

Subcommands: `show`, `list`, `update`, `compatibility`, `migrate`, `rollback`.

**Examples:**
```bash
# Show current configuration version
devex config version show

# List version history
devex config version list --limit 10

# Check compatibility with a target version
devex config version compatibility 2.0.0

# Migrate configuration to a target version
devex config version migrate 2.0.0

# Roll back to a previous version
devex config version rollback 1.0.0
```

A configuration has no version (`dev`) until you change it with DevEx or run `devex config version update`. Versions created at the same moment each get their own version number.

Every version keeps a backup of your user configuration (`$DEVEX_CONFIG_DIR/config`), the applications (`$DEVEX_DATA_DIR/config`, `~/.local/share/devex/config` on Linux), and `$DEVEX_CONFIG_DIR/config.yaml`. `devex config version rollback <version>` puts all of them back, including applications that `devex add` or `devex remove` changed since.

Rollback removes files that a newer version recorded or that DevEx shipped unchanged, and keeps and lists files that no version holds. `migrations/` and `templates/custom/` are not touched. Before changing any files, it creates a backup and prints its ID, so later edits can be recovered with `devex config backup restore <id>`. A version made by an older DevEx has no copy of the applications: rollback refuses, changes nothing, and names the `devex config backup restore <id>` command that restores only the user configuration.

`devex config version migrate <version>` finds the shortest path through the JSON migration files in `$DEVEX_CONFIG_DIR/config/migrations` (a linked `.json` file is used; a linked folder is an error). It creates a backup first, records each step in the version history so you can roll back to it, and leaves all files unchanged if any step fails. Migrations with a `script` field are refused because DevEx does not run scripts in migrations. Migrating to the current version reports that the configuration is already at that version rather than reporting no migration path.

### Other Subcommands

- `devex config effective` - Show allowlisted effective application settings and precedence (`--format json`)
- `devex config environment` (alias `env`) - Manage environment-specific overrides (`init`, `list`, `status`)
- `devex config inheritance` - Display how default, team, user, environment, and machine tiers merge, which tier each application comes from, and the machine name that DevEx looks for
- `devex config team` - Manage shared team configurations (`init`, `status`, `sync`)
- `devex config undo` - Inspect and roll back recent configuration operations, including `devex config apply` (`last`, `list`, `operation`, `status`)

### Settings for One Machine

Put what belongs to one machine, such as a graphics driver, in `$DEVEX_CONFIG_DIR/config/machines/<hostname>/`. It can hold the same files as your user configuration, and loads last. The name is the host name up to the first dot, in any letter case. On macOS it is the local host name (`scutil --get LocalHostName`), which is the same on every network. Folders for other machines change nothing, but `devex config validate` checks them. Backups, exports, and imports include them all.

```yaml
# $DEVEX_CONFIG_DIR/config/machines/tower/applications/drivers/nvidia-driver.yaml
name: nvidia-driver
description: NVIDIA graphics driver
category: drivers
default: true
install:
  - provider: apt
    platforms: [ubuntu]
    apt:
      packages: [nvidia-driver-580-open]
```

## Configuration File Structure

### Application Definitions (`applications/<category>/<app>.yaml`)
A file whose `name` matches a catalog app replaces that app's whole definition, so include every install option you still need.

```yaml
# applications/utilities/ripgrep.yaml
name: ripgrep
description: Recursively search directories for a regex pattern
category: Utilities
role: system-packages
default: true
install:
  - provider: apt
    platforms: [debian, ubuntu]
    official: true
    apt:
      packages: [ripgrep]
  - provider: brew
    platforms: [macos]
    official: true
    brew:
      packages: [ripgrep]
  - provider: winget
    platforms: [windows]
    official: true
    winget:
      packages: [BurntSushi.ripgrep.MSVC]
```

### Programming Languages (`environments/programming-languages/<name>.yaml`)
Each file defines one language in the same format:
```yaml
# environments/programming-languages/node.js.yaml
name: Node.js
description: Node.js runtime
category: Programming Languages
role: runtimes
install:
  - provider: mise
    mise:
      tools:
        - tool: node
          version: "22"
```

### System Settings (`system/`)
Each file under `system/` holds its own settings at the root without an outer wrapper:

```yaml
# system/git.yaml
name: "Your Name"
email: "you@example.com"
aliases:
  co: checkout
  br: branch
  ci: commit
  st: status
settings:
  init.defaultBranch: main
  pull.rebase: true
  fetch.prune: true
```

```yaml
# system/global.yaml
global_theme: Tokyo Night
```

Optional `system/ssh.yaml` and `system/terminal.yaml` hold SSH and terminal settings maps directly at the root.

### Desktop Settings (`desktop/<environment>/`)
Desktop settings live under `desktop/<environment>/` (`gnome`, `kde`, `macos`, `windows`). Each file holds one or more setting groups (`themes`, `extensions`, `settings`, `dock`) at the root without a `desktop_environments:` wrapper:

```yaml
# desktop/gnome/themes/themes.yaml
themes:
  - name: Tokyo Night
    theme_color: purple
    theme_background: assets/themes/tokyo-night/background.jpg
```

```yaml
# desktop/gnome/extensions/extensions.yaml
extensions:
  - id: tactile@lundal.io
```

```yaml
# desktop/gnome/settings/settings.yaml
settings:
  - name: Tweaks
    settings:
      - key: org.gnome.mutter center-new-windows
        value: true
```

## Backup Management

### Automatic Backups
DevEx automatically creates backups before:
- `devex add`, `devex remove` (unless `--no-backup`), and `devex init` (covering `$DEVEX_CONFIG_DIR/config`, `$DEVEX_DATA_DIR/config`, and `$DEVEX_CONFIG_DIR/config.yaml`)
- Configuration imports (changed files)
- Backup restorations (pre-restore backup of the same parts)
- Undo operations and version migrations

### Manual Backup Management
```bash
# Create tagged backup
devex config backup create --no-tui --description "Before experiment" --tags "experimental,testing"

# List recent backups
devex config backup list --limit 5

# Restore specific backup
devex config backup restore backup-20240115-143022

# Delete an old backup
devex config backup delete backup-20240110-091530
```

### Backup Storage
Backups are stored in `~/.local/share/devex/backups/`:
```
~/.local/share/devex/backups/
├── .backup-metadata.json
├── backup-20240115-143022/
│   ├── config.tar.gz       # Compressed backup (default)
│   └── metadata.json
└── backup-20240110-091530/
    ├── config/             # Uncompressed backup (--compress=false)
    └── metadata.json
```

## Import/Export Workflows

### Team Configuration Sharing
```bash
# Team lead exports configuration bundle
devex config export --no-tui --bundle --compress --output team-devex.tar.gz

# Team member imports
devex config import team-devex.tar.gz --backup --merge
```

### Migration Between Machines
```bash
# Export from old machine
devex config export --no-tui --bundle --compress --output full-config.tar.gz

# Import on new machine
devex config import full-config.tar.gz
```

## Validation and Testing

### Configuration Validation
```bash
# Basic validation
devex config validate

# Strict validation with all rules
devex config validate --strict
```

### Test Configuration Changes
```bash
# Dry-run installation with updated config
devex install --dry-run

# Validate before creating a backup
devex config validate && devex config backup create --no-tui --description "Validated config"
```

## Troubleshooting

### Configuration Errors
```bash
# Validate and get detailed errors
devex config validate --verbose

# Restore from a known-good backup
devex config backup list
devex config backup restore <backup-id>
```

### Backup Issues
```bash
# List backups as JSON
devex config backup list --output json

# Force restore without confirmation prompt
devex config backup restore <backup-id> --force
```

### Import/Export Problems
```bash
# Preview before import
devex config import file.yaml --dry-run

# Import with detailed logging
devex config import file.yaml --verbose
```

## Related Commands

- `devex init` - Initialize new configuration
- `devex template` - Work with configuration templates
- `devex install` - Install applications from configuration
- `devex status` - Check configuration status
- `devex undo` - Undo recent configuration changes

## See Also

- [devex init](init) - Initializing configuration
- [Template System](../templates) - Using and creating templates
- [devex recover](recover) - Recovery assistance
