# Template Runtime

DevEx lifecycle templates are YAML automation bundles for installing, inspecting, maintaining, and removing resources. They are used with `devex install --template`, `devex status --template`, `devex maintain --template`, `devex remove --template`, and `devex template plan`.

The older configuration-template workflow is managed through `devex template custom ...` and template version commands. Do not use `devex template apply` in lifecycle examples; lifecycle templates execute through the top-level lifecycle commands.

## Custom Templates

`devex template custom` stores installed templates in `~/.local/share/devex/config/templates/custom/`: personal templates in `user/<id>`, organization templates in `team/<organization>/<id>`, the template list in `registry.yaml`, and copies of the last 20 changes in `.undo/`.

- Creating or installing a template whose ID already exists in that folder replaces the whole folder instead of adding files to it.
- `devex template custom remove <id>` deletes the copy DevEx installed, whatever source it came from (Git, HTTP, a local folder, or `devex template custom create`).
- The source folder or repository a template was installed from is never touched. If `registry.yaml` names any other folder for the template, `remove` and `update` refuse and change nothing.
- A personal template and an organization's template can share the same ID. Use `<organization>/<id>` to select an organization's template in `info`, `update`, `remove`, and `export`. A bare `<id>` selects the personal template if one exists, otherwise the sole organization template with that ID; if multiple organizations use that ID and no personal template has it, DevEx exits with an ambiguity error listing each `<organization>/<id>`.
- `devex template custom list --output json` and `--output yaml` include a `reference` field (`<id>` for personal templates, `<organization>/<id>` for organization templates); default and table output show the same reference.
- Without `--output`, `devex template custom export <organization>/<id>` writes `<organization>_<id>-v<version>.zip` (personal templates write `<id>-v<version>.zip`). It doesn't replace an existing file. Name the file with `--output` to do that.
- `devex undo` reverses `create`, `install`, `update`, and `remove` without changing your configuration or other templates. For `create`, `install`, and `remove`, it puts the template's folder and `registry.yaml` entry back, keeps any files that were in the folder just before the undo, and prints their location. For `update`, it puts `manifest.yaml` and the `registry.yaml` entry back in place, keeps the `manifest.yaml` from just before the undo, and prints its location. Commands recorded by an older DevEx version kept no copy, so `devex undo` leaves them out and says why if given their operation ID.

## Supported Commands

```bash
# List lifecycle and versioned templates
devex template list
devex template list --include-user
devex template list --source builtin --format json

# Show template metadata
devex template info databases

# Validate and plan lifecycle templates
devex template validate ./templates/databases.yaml
devex template plan ./templates/databases.yaml --action install --answer databases=postgres,redis --non-interactive
devex template plan databases --action remove --format yaml

# Execute lifecycle actions (or preview the install plan as JSON)
devex install --template databases --answer databases=postgres,redis --non-interactive
devex install --template databases --dry-run --format json --non-interactive
devex status --template databases --run latest --format json
devex maintain --template databases --run latest --dry-run
devex remove --template databases --run latest --force

# Inspect recorded runs
devex runs list
devex runs show <run-id>
devex runs resources <run-id>
devex runs operations <run-id>
```

Commands that take a template ID or path (`template validate`, `template plan`, `template info`, and `install`/`status`/`maintain`/`remove --template`) also accept a directory template's `manifest.yaml` path, such as `./templates/my-stack/manifest.yaml`.

## Built-in Starter Templates

DevEx ships these lifecycle starters. Each one is also a `devex init --profile` name.

| ID | Installs | Required answers | Platforms |
| --- | --- | --- | --- |
| `devops` | Docker Engine (Linux), kubectl, Helm, kind, Terraform, OpenTofu, AWS CLI | none (`tools` defaults to docker, kubectl, terraform, awscli) | Linux, macOS |
| `mobile` | Node.js, JDK, Flutter, Android Studio, CocoaPods (macOS) | `targets` | Linux, macOS |
| `data-science` | JupyterLab (Python, R, or both) and MLflow containers | none (`components` defaults to jupyter) | Linux, macOS |
| `game-development` | Godot or Godot .NET | `engine=godot` (opt-in) | Linux, macOS |

```bash
devex install --template devops --answer tools=kubectl,helm --non-interactive
devex install --template mobile --answer targets=react-native,android --non-interactive
devex install --template data-science --answer components=jupyter,mlflow --non-interactive
devex install --template game-development --answer engine=godot --non-interactive
```

Platform-specific steps use `platform("linux")` or `platform("darwin")` guards. Each starter's `metadata.limitations` lists what it cannot automate, such as Xcode, Android SDK licenses, Docker Desktop, and Unity or Unreal accounts.

## Template Schema Reference

Canonical lifecycle templates use `schema_version: devex.template/v1`.

Required top-level fields:

- `schema_version`: must be `devex.template/v1`
- `id`: stable template identifier
- `name`: display name
- `version`: template version
- `lifecycle`: map of lifecycle actions to ordered steps

Optional top-level fields:

- `description`, `author`, `homepage`, `license`
- `tags`, `categories`
- `inputs`
- `metadata`

DevEx rejects keys it doesn't know and names the key. In a `devex.template/v1` template this covers every key. In the older flat and directory templates it covers each entry under `applications`, including nested keys. The old `install_method` and `install_command` keys are rejected too: use an `install` list instead.

An `applications` entry without an `install` list uses the catalog's definition of that app. It can only set `name`, `description`, `category`, and `default`. To set anything else, such as `hooks` or `depends_on`, give the entry an `install` list.

An inline application's `options.command` is split with the same shell quoting and escape rules as an application install command; unquoted backslashes act as escapes, so quote Windows paths. `devex template validate` (for flat and directory templates) and template planning reject an unclosed quote or disallowed shell syntax and name the application. An unknown word in an application's `platforms` produces a warning with a suggestion in `devex template validate` (and `diagnostics` in JSON/YAML output) without failing validation; `devex template plan` and `devex install --template` list applications left out for an unknown platform.

If one of your own templates doesn't load, installing it, validating it or running `devex template info` on it by ID shows the error. DevEx doesn't use a built-in template with the same ID instead.

Supported lifecycle actions:

- `install`: create or configure resources
- `maintain`: update, repair, restart, or reconcile recorded resources
- `status`: inspect recorded resources
- `remove`: remove resources created by a previous install

Supported step types:

- `app`: install or manage an application by reference, inline fields, or `definition`. Set `optional: true` alongside `ref` when a catalog app may have no install option for the current platform; DevEx omits that step during planning, prunes it from dependents' `depends_on`, and reports the omission in plan and dry-run output. Without `optional: true`, an unsupported `ref` fails planning.
- `plugin`: call a plugin command directly
- `shell`: run a validated executable with explicit arguments
- `file`: run a file operation such as write, copy, template, or remove
- `service`: run a service action such as start, stop, restart, enable, or disable
- `group`: logical dependency boundary; currently a no-op at execution time

Each lifecycle step must define exactly one primary action. Steps support `id`, `order`, `if`, `depends_on`, `on_error`, `description`, and `resources`.

A `depends_on` entry that names a step skipped by its own `if` condition counts as satisfied. A step can therefore depend on a platform-guarded setup step, such as Docker Engine installed only on Linux.

An `install` app step whose provider needs its own tool first, such as mise for `installer: mise` or Docker for `installer: docker`, waits for that tool, as `devex install` does. The tools come from the provider plugin's `requires`. A step that installs the tool counts: an `app` step for the catalog app (`ref: Docker`, `name: mise`) or the provider plugin's `ensure-installed` step. DevEx makes the app step depend on it, so you don't need to list it in `depends_on`. When the template has no such step, DevEx adds one named `requires-<tool>` that installs the tool from the catalog. It skips that step, and reports why in plan output, when the tool has no install option for the host, or when the tool's catalog entry sets `verify.binary` and that binary is already on `PATH`. When the template has its own step for the tool and that step's `if` leaves it out on this host, DevEx adds nothing. This lets a template leave Docker Desktop on macOS to the user.

Homebrew is an exception: `devex install --template` and `devex maintain --template` stop before changing anything when a planned `app` step uses `brew` and Homebrew is missing, unless the template's own declared steps for that action include `Homebrew`. Under `--dry-run`, they print `This template would stop here: <reason>` to stderr without failing.

## Inputs

Supported input types are `text`, `select`, `multiselect`, and `bool`.

Input fields:

- `type`: input type
- `prompt`: interactive prompt text
- `required`: fail when missing in non-interactive mode
- `sensitive`: redact from persisted state and displayed plans
- `default`: fallback value
- `options`: allowed values for `select` and `multiselect`
- `validation`: `pattern`, `message`, `min`, and `max` (`min` and `max` count characters, not bytes)
- `description`: additional documentation

Input precedence, from lowest to highest:

1. Template defaults
2. Environment variables named `DEVEX_INPUT_<KEY>`, for example `DEVEX_INPUT_DATABASES`
3. YAML files passed with `--answers path.yaml`
4. CLI flags passed with `--answer key=value`

Interactive prompts are used only for missing required inputs when non-interactive mode is off. In non-interactive mode (`--non-interactive`, `DEVEX_NONINTERACTIVE=1`, `non-interactive: true` in `config.yaml`, CI, or `TERM=dumb`), missing required inputs fail fast.

Required inputs are enforced for `install`. For `maintain`, `status` and `remove`, an input is enforced only when that action's own steps reference it (`{{ inputs.key }}` or `inputs.key` in a condition). Those actions normally work from recorded resources, so they need no answers.

```yaml
# prod.answers.yaml
databases:
  - postgres
  - redis
postgres_name: devex-postgres
postgres_password: change-me
```

```bash
DEVEX_INPUT_POSTGRES_NAME=ci-postgres \
  devex install --template databases \
  --answers prod.answers.yaml \
  --answer databases=postgres,redis \
  --non-interactive
```

## Conditions And Interpolation

Supported condition helpers:

- `equals(value, expected)`
- `contains(list, value)`
- `exists(value)`
- `platform(os)`
- `has_resource(step_id)`
- `command_exists("name")`: takes a quoted command name (not an input reference). True when `name` is found on `PATH` at plan time, or (on non-Windows hosts, for bare command names) in `/usr/local/sbin`, `/usr/sbin`, or `/sbin`. Recorded probe results are saved with the run and replayed by `devex runs resume`, so a command the interrupted run installed itself does not invalidate its plan fingerprint. Resume runs every step again except completed steps marked `idempotent: true`, which it inherits. Resume refuses and asks for a new install if the live host would no longer plan a step that would run again, or if that step needs a tool that was installed when the run started and has since been removed.
- boolean operators: `&&`, `||`, `!`

Interpolation supports:

- `{{ inputs.key }}`
- `{{ resource.step_id.external_id }}`
- `{{ system.os }}`
- `{{ system.arch }}`

Placeholders are filled in inside every string of `app.definition` and inside lists in a resource's `metadata`, including lists inside nested maps such as `removal.args`. Inside an install command (or a provider or uninstall command string), an answer stays one word, even when it contains spaces.

Shell text accepts only `system.*` placeholders: install hooks, `shell_updates`, a `script` application's install command, packages and inline `args`, and the uninstall command of a `script` or `curlpipe` application. The shell could run an answer as code. Use a `shell` step and pass the answer in `args`.

DevEx expands only `inputs.*`, `system.*`, and `resource.*` placeholders, so other tools' braces such as `{{.State.Status}}` stay as written. Validation and planning reject unknown `inputs.*` and unknown `system.*` references in every `devex.template/v1` step, both in `if:` conditions and in `{{ ... }}` placeholders.

Use `if: has_resource("step-id")` for `maintain`, `status`, and `remove` steps that operate on resources from a previous install.

## bbolt State Store

Lifecycle runs are recorded in a local bbolt database. The default path is `~/.local/state/devex/state.db`.

State path precedence follows normal DevEx configuration:

- config key: `state.db_path`
- environment variable: `DEVEX_STATE_DB`
- compatibility environment variable: `DEVEX_STATE_DB_PATH`
- default: `~/.local/state/devex/state.db`

The state store records:

- `TemplateRun`: lifecycle action, resolved inputs, redacted plan, status, host, platform, timestamps, and error
- `OperationRecord`: each planned step, execution request, status, outputs, timestamps, and error
- `ManagedResource`: resources created by a run, external IDs, installer/plugin metadata, state, timestamps, and removal metadata

If only `on_error: continue` steps fail or are skipped because a dependency failed, the run is still recorded as `succeeded` with the error saved, so `status`, `maintain`, and `remove` accept an install run recorded this way and `devex runs resume <run-id>` can retry its failed step. A skipped step with `stop` (the default) or `rollback` fails the run. Resume also repeats completed steps that don't set `idempotent: true`.

Removal uses recorded resources and removal hints from the state store. If the template file changes after install, `devex remove --template <id> --run <run-id>` still targets resources recorded by the selected install run. When current remove steps are incomplete, DevEx augments or synthesizes remove operations from recorded resources where removal hints exist. A remove step that declares `resources` counts only for recorded resources of a type it declares; if it has the install step's ID and declares some of that step's resources, it counts only for those. When a name or external ID in a remove step's arguments fits several different recorded resources, the step counts only for those whose recorded removal it carries out; DevEx removes the others with their own recorded removal, or refuses the removal and names a resource without a removal hint. If removal fails or is interrupted partway, resources whose targeting remove steps all succeeded (and were not undone by automatic rollback) are recorded as `removed`. Retrying `devex remove --template` matches resources the same way and runs only the unfinished remove steps, even when every resource is already `removed`. A finished step runs again only if the template changed it or a rollback undid it. If an unfinished step would now be left out and a command that was installed when it was planned is gone, DevEx refuses the retry; install the command again and retry, or pass `--force` to leave the step out. Running `devex rollback --run <removal-run-id>` records restored files as present again.

## Plugin Argument Conventions

Template runtime plugin calls are structured as:

```yaml
plugin:
  name: package-manager-docker
  command: uninstall
  args:
    - "{{ resource.postgres.external_id }}"
    - --with-volumes
  env:
    EXAMPLE: value
  working_dir: /tmp
```

At execution time, DevEx turns `command` and `args` into a protocol v2 JSON request (item IDs plus options/settings). Standard plugin commands are `ensure-installed`, `install`, `uninstall`, `is-installed`, `upgrade`, `list`, `describe`, and `schema`.

Flag values in `args` must be inline:

- Use `--key=value` or `-k=value` for flags that take a value.
- A bare `--flag` means `true` (so `--cask docker` sets `cask=true` and passes `docker` as an item, not `cask="docker"`).
- Repeating a value flag builds a list.
- Dashes in flag keys become underscores (`--with-volumes` becomes `with_volumes`).
- Prefer one argument per list item. Do not encode shell pipelines or multiple commands inside one string.

Set `min_version` when a step depends on behavior that older plugin releases lack, for example `min_version: 0.2.9`. Before the step runs, DevEx checks the installed plugin. If it is older, DevEx downloads the latest verified release from the registry. The step fails with the command to run instead when `--offline` or `--skip-plugin-download` is set, or when the registry has nothing new enough. Locally built plugins whose version is not a semantic version, such as `dev`, are not checked.

For Docker-style templates, use explicit inline flags such as `--name=...`, `--port=...`, `--env=...`, `--volume=...`, `--restart=...`, `--detach`, and `--with-volumes` on `uninstall`. Put the container command after a `--` argument, for example `- --` followed by `- mlflow` and `- server`. Arguments after `--` are passed to the container and are not checked as Docker flags.

## Sensitive Input Redaction

Set `sensitive: true` for passwords, tokens, private keys, API keys, and secret-like values.

Sensitive values may be held in memory long enough to build and execute a plan. Persisted runs, step IDs, operation IDs, step dependencies, resources, operation requests, plan snapshots, logs, and metadata redact sensitive values with `[REDACTED]`. This applies whether the value came from `--answer`, `--answers`, environment variables, defaults, or interactive prompts. Displayed and saved plans also redact plugin flag values marked secret by the plugin's schema, including when a flag value is quoted or escaped and contains spaces. If the schema can't be read, for example because the plugin isn't installed, only flags whose names suggest a secret, such as `token` or `password`, are redacted. Mark secret inputs `sensitive: true` so that DevEx redacts them either way.

Steps are rolled back in reverse plan order even when a step ID contains a sensitive answer. Runs saved by an older version still roll back; if a record doesn't tell the step order, DevEx changes nothing and says so.

A template's own remove step also finds a resource whose external ID is a sensitive answer: DevEx saves a keyed fingerprint instead of the ID. A recorded removal or `{{ resource.<step>.external_id }}` can't use such an ID because only `[REDACTED]` is saved, so the remove step must use the input.

## Database Template Example

```yaml
schema_version: devex.template/v1
id: databases
name: Databases
version: 1.0.0
description: Local PostgreSQL and Redis containers
inputs:
  databases:
    type: multiselect
    prompt: Databases to install
    required: true
    options:
      - label: PostgreSQL
        value: postgres
      - label: Redis
        value: redis
  postgres_name:
    type: text
    prompt: PostgreSQL container name
    default: devex-postgres
  postgres_password:
    type: text
    prompt: PostgreSQL password
    sensitive: true
    required: true
lifecycle:
  install:
    - id: docker-catalog
      order: 5
      idempotent: true
      # Docker Desktop on macOS and Windows runs dockerd in its VM, so only `docker` is on the host.
      if: (contains(inputs.databases, "postgres") || contains(inputs.databases, "redis")) && !command_exists("dockerd") && (platform("linux") || !command_exists("docker"))
      app:
        ref: Docker
        optional: true
    - id: docker-engine
      order: 10
      depends_on:
        - docker-catalog
      if: contains(inputs.databases, "postgres") || contains(inputs.databases, "redis")
      plugin:
        name: package-manager-docker
        command: ensure-installed
        args:
          - --add-user
    - id: postgres
      order: 20
      if: contains(inputs.databases, "postgres")
      app:
        name: PostgreSQL
        category: databases
        installer: docker
        command: install
        args:
          - postgres:16
          - --name={{ inputs.postgres_name }}
          - --port=127.0.0.1:5432:5432
          - --env=POSTGRES_PASSWORD={{ inputs.postgres_password }}
          - --detach
      resources:
        - type: container
          name: "{{ inputs.postgres_name }}"
          external_id: "{{ inputs.postgres_name }}"
  status:
    - id: postgres-status
      order: 10
      if: has_resource("postgres")
      plugin:
        name: package-manager-docker
        command: status
        args:
          - "{{ resource.postgres.external_id }}"
  maintain:
    - id: postgres-restart
      order: 10
      if: has_resource("postgres")
      plugin:
        name: package-manager-docker
        command: restart
        args:
          - "{{ resource.postgres.external_id }}"
  remove:
    - id: postgres-remove
      order: 10
      if: has_resource("postgres")
      plugin:
        name: package-manager-docker
        command: uninstall
        args:
          - "{{ resource.postgres.external_id }}"
          - --with-volumes
```

## Gaming Server Template Example

```yaml
schema_version: devex.template/v1
id: factorio-server
name: Factorio Server
version: 1.0.0
description: Dedicated Factorio server in Docker
inputs:
  server_name:
    type: text
    prompt: Server container name
    default: factorio
  save_dir:
    type: text
    prompt: Host save directory
    default: ~/.local/share/devex/factorio
lifecycle:
  install:
    - id: factorio
      order: 10
      app:
        name: Factorio Server
        category: gaming
        installer: docker
        command: install
        args:
          - factoriotools/factorio:stable
          - --name={{ inputs.server_name }}
          - --port=34197:34197/udp
          - --volume={{ inputs.save_dir }}:/factorio
          - --restart=unless-stopped
          - --detach
      resources:
        - type: container
          name: "{{ inputs.server_name }}"
          external_id: "{{ inputs.server_name }}"
  status:
    - id: factorio-status
      order: 10
      if: has_resource("factorio")
      plugin:
        name: package-manager-docker
        command: status
        args:
          - "{{ resource.factorio.external_id }}"
  remove:
    - id: factorio-remove
      order: 10
      if: has_resource("factorio")
      plugin:
        name: package-manager-docker
        command: uninstall
        args:
          - "{{ resource.factorio.external_id }}"
```

## Automation Examples

```bash
# Validate and plan in CI
devex template validate ./templates/databases.yaml --format json
devex template plan ./templates/databases.yaml \
  --action install \
  --answers ./ci.answers.yaml \
  --non-interactive \
  --format json

# Use an isolated state database for ephemeral automation
DEVEX_STATE_DB=/tmp/devex-state.db \
  devex install --template ./templates/databases.yaml \
  --answers ./ci.answers.yaml \
  --non-interactive

# Remove the latest recorded run in automation
DEVEX_STATE_DB=/tmp/devex-state.db \
  devex remove --template ./templates/databases.yaml \
  --run latest \
  --force \
  --non-interactive
```

## Troubleshooting

```bash
# Missing input in automation
devex template plan databases --non-interactive

# Inspect what was recorded
devex runs list --format table
devex runs show <run-id> --format yaml
devex runs operations <run-id> --format json

# Preview removal from recorded state
devex remove --template databases --run latest --dry-run --format yaml
```

If removal fails after a template changed, inspect `devex runs resources <run-id>`. Resources without removal hints may require a template remove step or manual cleanup.
