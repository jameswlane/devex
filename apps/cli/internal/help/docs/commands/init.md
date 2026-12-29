# devex init

Initialize a new DevEx configuration or validate an existing one.

## Synopsis

```bash
devex init [flags]
```

## Description

The `init` command creates a new DevEx configuration through an interactive wizard or from a predefined profile. It detects your platform, records your preferences, and writes configuration files in `~/.local/share/devex/config/` and `~/.config/devex/`.

You can also use `devex init` to validate an existing configuration, export a merged configuration file, or import one.

## Options

```
      --export                   Export current configuration
  -f, --force                    Overwrite existing configuration
  -h, --help                     help for init
      --help-context             Show contextual help for this command
      --import string            Import configuration from file
  -i, --interactive              Ask questions; with --interactive=false, pass --profile, --import, --export or --validate (default true)
  -p, --profile string           Use a predefined profile (full-stack, backend, frontend, minimal, or a lifecycle template profile: data-science, devops, game-development, mobile)
  -t, --templates                Use the new template system (recommended)
      --validate                 Validate existing configuration
```

## Global Flags

```
      --config string             Config file (default: $DEVEX_CONFIG_DIR/config.yaml)
      --dry-run                   Show what would be done without executing
      --install-concurrency int   Maximum concurrent installations (at least 1) (default 1)
      --log-level string          Log level (debug, info, warn, error) (default "info")
      --no-cache                  Bypass installation artifact and validation caches
      --non-interactive           Run without interactive prompts
      --offline                   Use installed plugins and cached pinned installation artifacts only
  -q, --quiet                     Suppress routine logs and notifications; preserve errors, results and consent prompts
      --skip-plugin-download      Skip automatic plugin downloads
  -v, --verbose                   Enable debug logging unless log-level is configured
```

## Interactive Wizard

When run without flags, `devex init` launches an interactive wizard that walks through:

1. **Platform detection**: OS, distribution, version, architecture, and desktop environment.
2. **Profile selection**: choose `full-stack`, `backend`, `frontend`, `minimal`, a lifecycle template profile (`data-science`, `devops`, `game-development`, `mobile`), or `custom`.
3. **Custom selections** (when `custom` is chosen): application categories, programming languages, and whether to install defaults.
4. **Environment and system preferences**: default shell (`bash`, `zsh`, `fish`), preferred editor, Git and SSH configuration, optional global theme, and desktop environment settings when a desktop is detected.

Pass `--templates` (`-t`) to initialize using the template-based wizard.

If input ends (closed stdin or Ctrl-D) or the process receives Ctrl-C or `SIGTERM` before every question is answered, `devex init` exits with an error and writes no configuration.

In non-interactive mode (`--non-interactive`, `DEVEX_NONINTERACTIVE=1`, `non-interactive: true` in `config.yaml`, CI, `TERM=dumb`, or `--interactive=false`), `devex init` never asks questions. Pass `--profile <name>` (any profile except `custom`), `--import <file>`, `--export`, or `--validate`; otherwise, including with `--templates` or `--profile custom`, it fails before writing any configuration and names those flags.

## Examples

### Basic Interactive Setup
```bash
devex init
```
Launches the interactive configuration wizard.

### Template-Based Wizard
```bash
devex init --templates
```
Runs the interactive wizard using the template system.

### Use a Predefined Profile
```bash
devex init --profile full-stack
```
Initialize using the `full-stack` profile.

### Minimal Setup
```bash
devex init --profile minimal
```
Create a minimal configuration without interactive prompts.

### Force Overwrite
```bash
devex init --force
```
Overwrite existing configuration without prompting for confirmation.

### Validate Existing Configuration
```bash
devex init --validate
```
Validate your current DevEx configuration files.

### Export and Import
```bash
devex init --export > my-config.yaml
devex init --import my-config.yaml
```
Export the merged applications, environment, system, and desktop configuration to one YAML file and import it elsewhere (pass `--force` if a configuration already exists).

## Profiles and Templates

`--profile` accepts the built-in profiles `full-stack`, `backend`, `frontend` and `minimal`, plus one profile per starter lifecycle template:

- `data-science` - isolated JupyterLab and MLflow containers
- `devops` - Docker, kubectl, Helm, kind, Terraform or OpenTofu, and the AWS CLI
- `game-development` - opt-in Godot editor
- `mobile` - React Native, Flutter, Android and iOS prerequisites

A starter profile takes its tools and languages from its template. `init` writes configuration only. Install the template afterwards:

```bash
devex init --profile devops
devex template plan devops --action install
devex install --template devops
```

List available templates:
```bash
devex template list
```

## Files Created

The `init` command creates the DevEx configuration directories:

```
~/.local/share/devex/config/   # Shipped default configuration
~/.config/devex/
├── config.yaml                # CLI settings
├── config/                    # User overrides
└── templates/                 # Custom templates
```

## Configuration Structure

### Application Definitions (`applications/<category>/<app>.yaml`)
Each file defines one application with an ordered `install` list. A file whose `name` matches a catalog app replaces that app's whole definition, so include every install option you still need.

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
Git settings live at the root of `system/git.yaml` (without a `git:` wrapper), and the global theme lives in `system/global.yaml`:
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
```

```yaml
# system/global.yaml
global_theme: Tokyo Night
```

## Post-Initialization

After running `devex init`, you can:

1. **Review configuration**:
   ```bash
   devex config show
   ```

2. **Install applications**:
   ```bash
   devex install
   ```

3. **Check status**:
   ```bash
   devex status --all
   ```

4. **Add more tools**:
   ```bash
   devex add
   ```

## Troubleshooting

### Permission Issues
```bash
# If you get permission errors, ensure DevEx directories are writable
chmod 755 ~/.config/devex ~/.local/share/devex
```

### Existing Configuration
```bash
# Back up existing config before overwriting
devex config backup create --no-tui --description "Before reinit"
devex init --force
```

### Template Not Found
```bash
# List available templates
devex template list

# Built-in templates ship with DevEx; update DevEx to get newer ones
devex self-update
```

### Unattended Initialization
```bash
# Initialize with the minimal profile without prompts
devex init --profile minimal
```

## Related Commands

- `devex config` - Manage configuration after initialization
- `devex template` - Work with templates
- `devex install` - Install configured applications
- `devex add` - Add more applications

## See Also

- [Quick Start Guide](../quick-start) - Complete setup walkthrough
- [Configuration Guide](config) - Advanced configuration options
- [Template System](../templates) - Using and creating templates
