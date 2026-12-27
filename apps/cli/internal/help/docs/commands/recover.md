# devex recover

Guided error recovery and troubleshooting assistance for DevEx operations.

## Overview

The `devex recover` command analyzes error messages and operation context, suggests recovery strategies ranked by priority, and can execute supported recovery procedures such as backup restoration, undo, configuration reset, and cache cleanup.

## Usage

```bash
devex recover [flags]
devex recover --error "error message" --operation "operation-name"
devex recover --list-options
devex recover --error "error message" --operation "operation-name" --execute <option-id>
```

## Command Options

```
      --analyze-last         Analyze the last error from logs
      --dry-run              Show what would be done without executing
      --error string         Error message to analyze
      --execute string       Execute specific recovery option by ID
  -f, --format string        Output format (table, json, yaml) (default "table")
  -h, --help                 help for recover
      --help-context         Show contextual help for this command
      --interactive          Launch interactive recovery wizard
      --list-options         List all available recovery strategies
      --operation string     Operation that failed (install, config, init, etc.)
```

`--analyze-last` does not read the logs yet; it always shows a sample error ([#1407](https://github.com/jameswlane/devex/issues/1407)). Pass the message with `--error` instead. `--interactive` prints a menu and exits.

## Examples

### Basic Error Analysis

```bash
# Analyze a specific error
devex recover --error "failed to install docker" --operation "install"
```

### List Strategies

```bash
# List all recovery capabilities
devex recover --list-options
```

### Execute a Recovery Option

`--execute` selects an option by ID from the strategies matched for the given `--error` and `--operation` (plus any available backup, undo, or manual options):

```bash
# Preview cache cleanup for a disk space error
devex recover --error "disk space full" --execute cleanup-cache --dry-run

# Restore the most recent backup
devex recover --execute restore-recent-backup
```

### Output Formats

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
| `restore-recent-backup` | Backup exists before the error timestamp | Yes | Restores the most recent backup |
| `choose-backup` | Operation mentions `config` or `backup` and multiple backups exist | No | Guides manual selection with `devex config backup list` / `restore` |
| `undo-recent-operation` | Undoable operation within the last hour | Yes | Runs undo on the recent operation |
| `reset-config-defaults` | Error mentions `validation`, `invalid yaml`, or `parse` | Yes | Creates an emergency backup and resets config to defaults |
| `fix-permissions` | Error mentions `permission` or `access denied` | No | Prints `chmod` commands for DevEx configuration files |
| `update-package-cache` | Install operation/error mentions `package` or `repository` | No | Recommends updating package manager metadata |
| `reinstall-with-force` | Install operation/error mentions `dependency` or `conflict` | Yes | Records manual reinstall guidance |
| `retry-with-fallback` | Install operation/error mentions `network`, `download`, or `timeout` | No | Suggests trying an alternative install method |
| `cleanup-cache` | Error mentions `cache`, `disk space`, or `storage` | Yes | Clears files under `~/.cache/devex` |
| `manual-recovery` | Always offered (last resort) | No | Prints manual diagnostic commands |

## Recovery Priorities

Options are sorted by priority:

- **critical**: High-urgency failures
- **recommended**: Standard recovery procedures with high success rate
- **optional**: Alternative procedures or higher-impact actions (such as config reset)
- **last-resort**: Manual diagnostic and troubleshooting steps

## Recovery Logging

Executed recovery sessions write a log file under `$DEVEX_STATE_DIR/logs/recovery/`:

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
