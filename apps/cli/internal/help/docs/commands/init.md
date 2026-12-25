# devex init

Initialize a new DevEx development environment configuration.

## Synopsis

```bash
devex init [flags]
```

## Description

The `init` command creates a new DevEx configuration through an interactive wizard. It detects your system, asks about your development preferences, and generates the necessary configuration files in `~/.local/share/devex/config/` and `~/.config/devex/`.

This command is typically the first thing you run when setting up DevEx on a new machine or starting a new project.

## Options

```
      --export              Export current configuration
      --force               Overwrite existing configuration without prompting
      --import string       Import configuration from file
      --template string     Start with a specific template (e.g., "react-fullstack")
      --minimal             Create minimal configuration without interactive wizard
      --non-interactive     Skip interactive questions and use defaults
  -h, --help               help for init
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

When run without flags, `devex init` launches an interactive wizard that guides you through:

### 1. Development Type Selection
Choose your primary development focus:
- **Full-Stack Web Development** - React, Vue, Angular with backend
- **Backend API Development** - REST APIs, GraphQL, microservices
- **Frontend Development** - Modern web applications
- **Mobile Development** - React Native, Flutter, native apps
- **Data Science** - Python, R, Jupyter, ML tools
- **DevOps/SRE** - Infrastructure, monitoring, automation
- **Custom Setup** - Manual configuration

### 2. Programming Languages
Select languages you work with:
- JavaScript/TypeScript
- Python
- Go
- Java
- Rust
- C/C++
- Ruby
- PHP
- And more...

### 3. Development Tools
Choose tools to include:
- **Editors**: VS Code, IntelliJ IDEA, Vim/Neovim
- **Version Control**: Git, GitHub CLI
- **Containers**: Docker, Podman
- **Databases**: PostgreSQL, MySQL, MongoDB
- **And many more...**

### 4. System Preferences
Configure system-level settings:
- Terminal preferences
- Shell configuration
- Git setup
- SSH configuration

## Examples

### Basic Interactive Setup
```bash
devex init
```
Launches the full interactive wizard.

### Start with Template
```bash
devex init --template react-fullstack
```
Initialize using the React full-stack template as a starting point.

### Minimal Setup
```bash
devex init --minimal --non-interactive
```
Create a basic configuration without any interactive prompts.

### Force Overwrite
```bash
devex init --force
```
Overwrite existing configuration without prompting for confirmation.

### Dry Run
```bash
devex init --dry-run
```
See what files would be created without actually creating them.

### Export and Import
```bash
devex init --export > my-config.yaml
devex init --import my-config.yaml
```
Export the merged applications, environment, system, and desktop configuration to one YAML file and import it elsewhere (pass `--force` if a configuration already exists).

## Templates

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

The init command creates the DevEx configuration directories:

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

### system.yaml
System-level configurations:
```yaml
git:
  user:
    name: "Your Name"
    email: "you@example.com"
  core:
    editor: "code --wait"

ssh:
  generate_key: true
  key_type: "ed25519"
```

## Post-Initialization

After running `devex init`, you can:

1. **Review configuration**:
   ```bash
   devex config list
   ```

2. **Install applications**:
   ```bash
   devex install --all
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
devex config backup create "Before reinit"
devex init --force
```

### Template Not Found
```bash
# List available templates
devex template list

# Built-in templates ship with DevEx; update DevEx to get newer ones
devex self-update
```

### Non-Interactive Mode Issues
```bash
# Use minimal mode for automated setups
devex init --minimal --non-interactive
```

## Related Commands

- `devex config` - Manage configuration after initialization
- `devex template` - Work with templates
- `devex install` - Install configured applications
- `devex add` - Add more applications

## See Also

- [Quick Start Guide](../quick-start) - Complete setup walkthrough
- [Configuration Guide](../config) - Advanced configuration options
- [Template System](../templates) - Using and creating templates
