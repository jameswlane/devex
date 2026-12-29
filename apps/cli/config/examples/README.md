# DevEx Setup Configuration Examples

This directory contains example setup configurations that demonstrate how to create custom setup workflows for DevEx.

## Available Examples

### 1. `minimal-setup.yaml`
A streamlined setup for developers who want just the essentials:
- One programming language (`Node.js`, `Python`, `Go`, or `Rust`)
- Git configuration (`git_full_name` and `git_email`)

Plugins download on demand, so no plugin-installation step is needed.

**Use case:** Quick setup for new developers or minimal environments

```bash
devex setup --setup-config=config/examples/minimal-setup.yaml
```

### 2. `full-stack-setup.yaml`
Comprehensive setup for full-stack web developers:
- Programming languages (`Node.js`, `Python`, `Go`, `Rust`, `Ruby`)
- Databases (`postgresql`, `mysql`, `redis`, `mongodb`)
- Developer tools (`Docker`, `LazyDocker`, `LazyGit`, `GitHub CLI`)
- Shell configuration (`zsh`, `bash`, or `fish` — configures the shell rc file on Linux/macOS)
- Git configuration

**Use case:** Full-stack developers setting up languages, databases, developer tools, shell, and Git

```bash
devex setup --setup-config=config/examples/full-stack-setup.yaml
```

## Creating Your Own Setup Configuration

### Configuration Structure

A setup configuration file consists of:

1. **Metadata** - Information about the configuration
2. **Timeouts** - Operation timeouts
3. **Steps** - The workflow screens/questions
4. **Actions** (optional) - Reusable action definitions

### Basic Example

```yaml
metadata:
  name: "My Custom Setup"
  description: "Custom development environment"
  version: "1.0.0"

timeouts:
  plugin_install: 300s
  plugin_verify: 30s
  plugin_download: 120s
  network_operation: 30s

steps:
  - id: welcome
    title: "Welcome"
    type: info
    info:
      message: "Welcome to my custom setup!"
      style: info
    navigation:
      allow_back: false

  - id: language_select
    title: "Programming Language"
    type: question
    question:
      type: select
      variable: language
      prompt: "Choose your language:"
      options:
        - label: "Python"
          value: "Python"
        - label: "Node.js"
          value: "Node.js"
      validation:
        required: true
```

### Step Types

#### 1. Info Steps
Display information to the user:

```yaml
- id: welcome
  title: "Welcome"
  type: info
  info:
    message: "Welcome message here"
    style: info  # info, warning, error, success
```

#### 2. Question Steps
Ask the user for input:

```yaml
# Text Input
- id: name
  type: question
  question:
    type: text
    variable: user_name
    prompt: "Enter your name:"
    validation:
      required: true
      min: 2

# Single Select
- id: choice
  type: question
  question:
    type: select
    variable: selection
    prompt: "Choose one:"
    options:
      - label: "Option A"
        value: "a"
      - label: "Option B"
        value: "b"

# Multi-Select
- id: tools
  title: "Developer Tools"
  type: question
  question:
    type: multiselect
    variable: selected_tools
    prompt: "Select tools (Space to select):"
    options:
      - label: "Docker"
        value: "Docker"
      - label: "LazyGit"
        value: "LazyGit"
    validation:
      min: 1
      max: 5
```

#### 3. Action Steps
Execute installation, configuration, shell commands, or plugins:

```yaml
- id: install_tools
  title: "Installing Developer Tools"
  type: action
  action:
    type: install
    progress_message: "Installing developer tools..."
    success_message: "Done!"
    on_error: continue  # stop, continue
    params:
      install_desktop_apps: "{{.selected_tools}}"
```

Supported `params` by action `type`:
- `install`: one of `install_languages`, `install_databases`, or `install_desktop_apps` (a string, `"{{.variable}}"`, or list of strings)
- `configure`: one of `configure_shell` (shell name or `"{{.variable}}"`) or `configure_git` (`true`/`false`; reads `git_full_name` and `git_email`)
- `execute`: `command` (non-empty shell command string)
- `plugin`: `plugin_name` (required), optional `command` (default `setup`), optional `config_mapping` (variable name or key/value map using `"{{variable}}"` references)

### Conditional Steps

Show steps or options based on conditions. Setup checks the whole file before the first step runs, and rejects:

- unknown keys, with the line number
- a `show_if` that is empty, mixes forms (`variable`, `system`, `and`, `or`, `not`) or has a missing or unknown `operator`
- a `matches` or `not_matches` value that isn't a valid regular expression
- a `greater_than` or `less_than` value that isn't a number, or a variable that can never be one
- a `next_step`, `prev_step` or `next_step_if` target that doesn't exist
- an invalid `validation.pattern`, a `min` greater than `max`, or a `max` below 1
- an `options_source` that can't give any options
- a broken template in `info.message`
- unknown or invalid action `params`, including a reference to a variable that no question sets

A condition that depends on what you type can still fail during setup, such as `greater_than` on a text answer that isn't a number. The step then doesn't run. The wizard shows the error and stays on the question or info step you're on, so you can change the answer. After an action, it ends with the error instead, so the action doesn't run twice.

Supported `operator` values are `equals`, `not_equals`, `contains`, `not_contains`, `exists`, `not_exists`, `greater_than`, `less_than`, `matches`, and `not_matches`. On a `multiselect` answer they compare whole options: `contains: go` doesn't match `mongodb`, `equals` needs exactly the options you list, and `matches` needs one option that matches. Combine multiple tests by nesting them under `and` or `or`:

```yaml
# Platform-based
- id: linux_only
  type: question
  show_if:
    system:
      os: linux

# Desktop environment
- id: desktop_tools
  type: question
  show_if:
    system:
      has_desktop: true

# Based on previous answers
- id: advanced
  type: question
  show_if:
    variable: experience_level
    operator: equals
    value: advanced

# Complex conditions
- id: conditional
  show_if:
    or:
      - system:
          os: linux
      - and:
          - variable: os_override
            operator: equals
            value: linux
```

### Dynamic Options

Load options from configuration or system:

```yaml
- id: languages
  type: question
  question:
    type: multiselect
    variable: languages
    prompt: "Select languages:"
    options_source:
      type: config
      path: "config/environments"
      key: "languages"
      transform: "get_language_names"

- id: shell
  type: question
  question:
    type: select
    variable: shell
    prompt: "Select shell:"
    options_source:
      type: system
      system_type: shells
```

### Variable Interpolation

Use Go templates to interpolate variables:

```yaml
- id: confirm
  type: info
  info:
    message: |
      You selected:
      • Language: {{.language}}
      • Tools: {{join .selected_tools ", "}}

      {{if .has_errors}}
      Warning: Some errors occurred
      {{end}}
```

### Validation Rules

Add validation to questions:

```yaml
question:
  type: text
  variable: email
  validation:
    required: true
    pattern: '^[a-zA-Z0-9._%+-]+@[a-zA-Z0-9.-]+\.[a-zA-Z]{2,}$'
    message: "Please enter a valid email"

question:
  type: multiselect
  validation:
    min: 1
    max: 5
    message: "Select between 1 and 5 options"
```

### Navigation Control

Control step navigation:

```yaml
navigation:
  allow_back: true        # Allow going back
  auto_advance: true      # Auto-advance after completion
  next_step: custom_step  # Jump to specific step
  next_step_if:           # Conditional navigation
    language=python: python_setup
    language=go: go_setup
```

The first `next_step_if` rule in the file that matches wins. `variable=value` tests like `equals`, and `variable` alone like `exists`. If the step you jump to is hidden by its `show_if`, the wizard goes on to the next step that is shown.

## Testing Your Configuration

Run the workflow with verbose logging:

```bash
devex setup --setup-config=your-config.yaml --verbose
```

## Best Practices

1. **Start Simple** - Begin with a basic configuration and add complexity gradually
2. **Test Thoroughly** - Test your configuration on a clean system or VM
3. **Document Steps** - Add clear descriptions to help users understand each step
4. **Handle Errors** - Use appropriate error handling (`on_error` settings)
5. **Use Conditions** - Skip irrelevant steps based on platform or user selections
6. **Validate Input** - Always validate user input to prevent errors
7. **Provide Feedback** - Use info steps to keep users informed of progress

## Schema Reference

For the complete schema definition, see:
- `internal/types/setup_config.go` - Type definitions
- `internal/config/setup_loader.go` - Loader and validator
- `config/setup.yaml` - Default configuration

## Contributing

To contribute example configurations:

1. Create your configuration in this directory
2. Test it thoroughly
3. Add documentation to this README
4. Submit a pull request

Example configurations should be:
- **Working** - Tested on real systems
- **Documented** - Clear description of purpose and features
- **Useful** - Solve real-world use cases
- **Maintainable** - Use clear, readable YAML
