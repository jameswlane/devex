# devex recover

Guided error recovery and troubleshooting assistance for DevEx operations.

## Overview

The `devex recover` command analyzes an error message or the last failed run in the run history (`devex runs list`), suggests recovery strategies ranked by priority, runs automated options (such as backup restoration, undo, configuration reset, and cache cleanup), and prints steps to follow for manual options.

## Usage

```bash
devex recover [flags]
devex recover --analyze-last
devex recover --error "error message" --operation "operation-name"
devex recover --list-options
devex recover --error "error message" --operation "operation-name" --execute <option-id>
```

## Command Options

```
      --analyze-last         Analyze the last failed install or template run
      --dry-run              Show what would be done without executing
      --error string         Error message to analyze
      --execute string       Execute specific recovery option by ID
  -f, --format string        Output format (table, json, yaml) (default "table")
  -h, --help                 help for recover
      --help-context         Show contextual help for this command
      --list-options         List all available recovery strategies
      --operation string     Operation that failed (install, config, init, etc.)
```

`--analyze-last` reads the most recent failed run from the run history (`devex runs list`: install and template runs, not canceled runs) and displays its run ID, target, error, time, and options, or reports that no failed run is recorded. It cannot be combined with `--error` or `--operation`, and works with `--execute` and `--format`. Failures of other commands (such as `config`) are not in the run history; use `--error` for those.

## Examples

### Basic Error Analysis

```bash
# Analyze the last failed install or template run
devex recover --analyze-last

# Analyze a specific error
devex recover --error "failed to install docker" --operation "install"
```

### List Strategies

```bash
# List all recovery option IDs and when each is offered
devex recover --list-options
```

### Execute a Recovery Option

`--execute` selects an option by ID from the strategies matched for `--analyze-last` or the given `--error` and `--operation` (plus any available backup, undo, or manual options). Automated options (`🤖`) run and write a JSON log; manual options (`👤`) print the steps to follow instead of reporting completion:

```bash
# Preview cache cleanup for a disk space error
devex recover --error "disk space full" --execute cleanup-cache --dry-run

# Restore the most recent backup that differs from the configuration
devex recover --execute restore-recent-backup
```

### Output Formats

`json` and `yaml` contain the same fields, including `operation` and `error`, plus `run_id`, `target`, and `failed_at` with `--analyze-last`:

```bash
# JSON output for scripting
devex recover --error "disk space full" --operation "install" --format json

# YAML output
devex recover --error "invalid yaml" --operation "config" --format yaml
```

## Recovery Option IDs

`devex recover` generates options based on available backups, undo history, and patterns in `--error` and `--operation`:

| Option ID | Trigger | Automated | Action |
|-----------|---------|-----------|--------|
| `restore-recent-backup` | A backup from before the error timestamp differs from the current configuration | Yes | Restores the most recent such backup, leaving out those that a restore, undo, or reset made first |
| `choose-backup` | Operation mentions `config` or `backup` and multiple backups exist | No | Guides manual selection with `devex config backup list` / `restore` |
| `undo-recent-operation` | Undoable operation within the last hour | Yes | Shows the operation's description and undo risks, runs undo, and shows its result and any warnings, which the recovery log also records with the pre-undo backup ID. Undoing `add`, `remove`, `init`, or `config apply` refuses if anything it touched changed since |
| `reset-config-defaults` | Error mentions `validation`, `invalid yaml`, or `parse` | Yes | Creates an emergency backup and resets config to defaults |
| `fix-permissions` | Error mentions `permission` or `access denied` | No | Prints ownership and `chmod` commands for the configuration directory |
| `update-package-cache` | Install operation/error mentions `package` or `repository` | No | Recommends updating package manager metadata |
| `reinstall-application` | Install operation/error mentions `dependency` or `conflict` | No | Prints `devex uninstall <app>` and `devex install <app>` commands |
| `retry-with-fallback` | Install operation/error mentions `network`, `download`, or `timeout` | No | Suggests `devex install <app> --channel <channel>` |
| `cleanup-cache` | Error mentions `cache`, `disk space`, or `storage` | Yes | Clears what `devex cache clear` clears and keeps the database, history, pins, plugins, and backups |
| `manual-recovery` | Always offered (last resort) | No | Prints manual diagnostic commands |

## Recovery Priorities

Options are sorted by priority:

- **critical**: High-urgency failures
- **recommended**: Standard recovery procedures with high success rate
- **optional**: Alternative procedures or higher-impact actions (such as config reset)
- **last-resort**: Manual diagnostic and troubleshooting steps

## Recovery Logging

Executed automated recovery options write a JSON log file under `$DEVEX_STATE_DIR/logs/recovery/`:

```
~/.local/state/devex/logs/recovery/recovery-<YYYYMMDD-HHMMSS>.json
```

## Advanced Usage

### Scripting Support

```bash
# Get recovery options in JSON
options=$(devex recover --error "disk space full" --operation "install" --format json)

# Inspect the first option ID
echo "$options" | jq -r '.recovery_options[0].id'
```

### Custom Recovery Contexts

```bash
# Save recovery analysis as JSON
devex recover \
  --error "Connection refused: docker daemon not running" \
  --operation "install" \
  --format json > recovery-analysis.json
```

### In Installation Scripts

```bash
#!/bin/bash
if ! devex install Docker --non-interactive; then
    echo "Installation failed, inspecting recovery options..."
    devex recover --error "docker install failed" --operation "install"
fi
```

### In CI/CD Pipelines

```yaml
- name: Setup Development Environment
  run: |
    devex install --non-interactive || {
      devex recover --error "install failed" --operation "install" --format json > recovery.json
      cat recovery.json
      exit 1
    }
```

## Troubleshooting

### Manual Backup Recovery

```bash
# List and restore a backup manually
devex config backup list
devex config backup restore <backup-id>

# Or reinitialize default configuration
devex init --force
```

### No Automated Options Available

```bash
# Get manual troubleshooting guidance
devex help troubleshooting

# Check system status
devex status --all --verbose

# Validate configuration
devex config validate --verbose
```

## Related Commands

- `devex undo` - Undo recent configuration operations
- [`devex config backup`](config.md#backup-management) - Manual backup management
- `devex status` - Check installed application health
- [`devex help troubleshooting`](../troubleshooting.md) - Manual troubleshooting guide

## See Also

- [Troubleshooting Guide](../troubleshooting.md)
- [Configuration Management](config.md)
- [Command Reference](../commands.md)
