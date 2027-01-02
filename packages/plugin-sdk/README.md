# DevEx Plugin SDK

[![Go Version](https://img.shields.io/badge/Go-1.26+-blue?logo=go)](https://golang.org/)
[![SDK Version](https://img.shields.io/badge/Version-0.1.0-green)](../../CHANGELOG.md)
[![License](https://img.shields.io/github/license/jameswlane/devex)](../../LICENSE)
[![Plugin SDK](https://img.shields.io/badge/Plugin-SDK-8A2BE2?logo=go)](https://github.com/jameswlane/devex)

The official Software Development Kit for creating DevEx plugins. Provides common interfaces, utilities, and tools for building consistent, high-quality plugins across the DevEx ecosystem.

## 🚀 Features

- **🔌 Plugin Interface**: Standard plugin contract and lifecycle management
- **⚙️ Configuration System**: Unified configuration loading and validation
- **📊 Logging Framework**: Structured logging with multiple output formats
- **🧪 Testing Utilities**: Mock helpers and test frameworks for plugin development
- **🛡️ Error Handling**: Consistent error types and handling patterns
- **📦 Package Management**: Common utilities for different package managers

## Protocol v2

DevEx communicates with standalone plugin executables (`devex-plugin-<name>`) using plugin protocol v2 (`sdk.APIVersion == 2`).

### Transport

- **Manifest and schema inspection**: `<plugin> --plugin-info` prints the plugin's `sdk.PluginInfo` JSON manifest (`api_version: 2`, `provides`, `roles`, `requires` (catalog app names that install the plugin's own tool, which DevEx plans before any option using the provider; names that aren't catalog apps count as native packages and are left out of plans), `schemas`, `capabilities`, `commands`, `supports_describe`, privilege declarations, and metadata) to stdout. `<plugin> --schema` prints the generated JSON Schema document to stdout.
- **Request/response files**: For every command run, the CLI creates a private temporary run directory (`0700`) with two `0600` files — `request.json` and an empty `events.ndjson` — and invokes:
  ```sh
  <plugin> --request <dir>/request.json --response <dir>/events.ndjson
  ```
- **Terminal I/O**: The request is not sent on stdin, and structured events are not sent on stdout. In plain CLI runs, `stdin`, `stdout`, and `stderr` stay attached to the terminal so sudo prompts, interactive tools, and live command output work normally, including across sudo elevation and on Windows. In the full-screen installer, `stdin` is closed and `stdout` and `stderr` go line by line to the install log pane and the persistent log, so a plugin must not depend on reading stdin there. On Unix, when running elevated for a `ScopeUser` command, the SDK chowns the run directory and files to the target user; the plugin opens the response file with `O_WRONLY|O_APPEND` (without `O_CREATE`) to preserve ownership. The run directory is always removed before `RunBinary` returns.

### Request format

One request carries a single command and any number of items, so installing or checking several packages is a single plugin call:

```json
{
  "api_version": 2,
  "command": "install",
  "target_command": "",
  "items": [
    { "id": "git", "packages": ["git"] },
    { "id": "curl", "packages": ["curl"] }
  ],
  "settings": {},
  "environment": {
    "os": "linux",
    "distribution": "ubuntu",
    "version": "24.04",
    "arch": "amd64",
    "desktop": "gnome"
  },
  "options": {
    "dry_run": false,
    "unattended": false,
    "scope": ""
  }
}
```

- `api_version`: required integer (`2`).
- `command`: command name to run.
- `target_command`: used when `command` is `"describe"`.
- `items`: array of provider-specific JSON objects. Package managers typically use `sdk.PackagesItem` (`{id, packages, options}`).
- `settings`: optional provider-wide JSON object.
- `environment`: host `{os, distribution, version, arch, desktop}` metadata.
- `options`: `{dry_run, unattended, scope, offline, no_cache, strict_settings}` per-call execution options (`scope` is `"user"`, `"system"`, `"machine"`, or empty; `strict_settings` refuses unknown flag keys from command-line invocations).

### Response format (NDJSON)

The plugin appends one JSON `sdk.Event` per line to `events.ndjson`:

- `progress` events (`{"type":"progress","item":"...","message":"...","percent":10}`): progress updates; non-empty messages are also mirrored to stderr.
- `result` events (`{"type":"result","item":"git","status":"installed","version":"...","changes":[...],"data":{...},"error":""}`): one per requested item.

Result statuses (`sdk.ResultStatus`):

`installed`, `already_installed`, `removed`, `not_installed`, `upgraded`, `planned`, `skipped`, `failed`.

Structured mutation records in `changes` (`sdk.Change`) have the shape `{kind, action, name, version, detail}`.

If a plugin exits `0` but leaves any requested item without a `result` event, the CLI synthesizes a `failed` result for that item and returns an error (`describe` and `schema` are exempt).

### Standard commands

Standard protocol v2 commands (`sdk.Command*`):

- `ensure-installed` (`sdk.CommandEnsureInstalled`)
- `install` (`sdk.CommandInstall`)
- `uninstall` (`sdk.CommandUninstall`)
- `is-installed` (`sdk.CommandIsInstalled`)
- `upgrade` (`sdk.CommandUpgrade`)
- `list` (`sdk.CommandList`)
- `describe` (`sdk.CommandDescribe`)
- `schema` (`sdk.CommandSchema`)
- `add-repository` (`sdk.CommandAddRepository`): writes package sources (repositories and signing keys) for every request item before an install. Combined with `sdk.CapabilityBatchInstall` and the `"item"` schema, this lets the CLI prepare every app's sources in one call and send `skip_update: true` to `install` (except apps with `pre_install` hooks on `refresh_lists` providers, which receive `update: true, skip_update: false`).
- `item-from-operand` (`sdk.CommandItemFromOperand`): converts a single CLI operand (from `devex add --custom`) into the provider-owned fields of a catalog item, returned in a `planned` result's `Data`. Register with `Provider.HandleItemFromOperand(func(string) (any, error))`, which returns the `*sdk.Provider` for chaining and rejects a `nil` converter. Declare the command without a `Privilege` (like `describe` and `schema`), since it is a pure conversion and a privilege scope would make elevated Windows shells refuse it. For hosts where the plugin cannot run, `metadata.yaml` can also declare declarative `item_from_operand` rules (`sdk.OperandRule`: an RE2 `match` for the whole operand paired with either an `item` template or a `reject` error message—placed before converting rules to refuse invalid operands—both expanding `$0`, `$1`/`${1}`, `$name`/`${name}`, and `$$`, served by the registry under `supports.item_from_operand`); keep them in step with `HandleItemFromOperand`.

Plugins may also declare extra commands in `PluginInfo.Commands` (for example, `package-manager-docker` adds `pull`, `restart`, `remove-engine`, `compose`, and others; package managers with a separate index refresh step add `update`). Callers can check whether a plugin advertises a command with `PluginInfo.HasCommand(name)`.

### Capabilities

`PluginInfo.Capabilities` (JSON `capabilities`, printed only by `--plugin-info` and not present in `metadata.yaml`) lists optional behaviors a plugin supports beyond its command list:

- `batch-install` (`sdk.CapabilityBatchInstall`): declares that `install` accepts several items (or packages) in one request and reports a result for each, so the CLI may combine several apps' installs into one call. Plugins whose items each need their own request (such as download providers with a per-item install scope) leave it out. The CLI picks its batch path from `Capabilities`, the `"item"` schema, and `sdk.CommandAddRepository` rather than from provider names.
- `downloads-artifacts` (`sdk.CapabilityDownloadsArtifacts`): marks providers whose items download scripts or binaries and require URL and checksum/signature verification settings that a single package operand cannot express (such as `curlpipe` and `appimage`). When the provider's plugin runs on the current host's OS, `devex add --custom` rejects providers with this capability and instructs users to edit the application YAML directly.
- `requires-installed-binary` (`sdk.CapabilityRequiresInstalledBinary`): indicates that `is-installed` can only probe items that supply a non-empty `installed_binary` (such as `curlpipe`). `devex status` skips `is-installed` and reports `unknown` for items without `installed_binary`.

Download-verifying plugins read a catalog item's structured `verification` field and apply any integrity keys in `item.Options` over it with `sdk.VerificationFromOptions`. See [DOWNLOAD_VERIFICATION.md](DOWNLOAD_VERIFICATION.md).

### Catalog policy

Embed the plugin’s `metadata.yaml` and set `PluginInfo.Catalog` to `sdk.CatalogFromMetadata(data)`. The registry publishes the same block as `supports.catalog` so hosts can plan operations across platforms. Declare `catalog: {}` for default behavior. An installed plugin's `catalog` declaration takes precedence as a unit (including an explicit `catalog: {}`), while an installed plugin that omits it uses the registry's `supports.catalog`. Policy is unknown only when neither source declares one (for example, offline before the registry is cached, or a local-only plugin without `catalog:`): the catalog still loads and `config validate` warns, while installing, removing, switching channels, updating/upgrading, or rolling back refuses with `plugin_unavailable: missing catalog metadata` naming `devex plugin update package-manager-<name>`. `devex update`/`upgrade` also require the installed executable's own declaration and refresh an older plugin first when downloads are allowed, and rollback removes a package automatically only when the installed executable itself declares `reversible`.

| Field under `catalog` | Meaning |
| --- | --- |
| `aliases`, `verb`, `default_remote` | Additional executable spellings, a launch verb, and the remote omitted from package identifiers |
| `flags`, `values`, `short`, `choices` | Boolean flags, value flags, short-to-long spellings and permitted values keyed by flag |
| `selector`, `scope_option`, `target_option` | Propagate a package kind, map an option to the protocol scope, or identify a target without overriding explicit removal commands |
| `query_uninstall` | Use the uninstall identifier for a file install, carrying over any declared `selector` or `scope_option` |
| `structured`, `upgrade_item` | Send a raw install item even for plain packages, or forward provider fields for upgrade |
| `maintenance` | Safe operations. Use `update` for metadata only and `upgrade` for selected packages only |
| `refresh_pin`, `require_url` | Upgrade from the current channel pin, or require a download URL |
| `script_download` | Require interpreter-specific platforms, allow hooks alone, and require an explicit shell uninstall command |
| `inventory`, `artifact_suffix`, `probe_tracked` | Support per-package version queries, exclude file operands from those queries, or recheck tracked installs |
| `resource`, `retry` | Shared database lock key and optional audited retry classifier (`acquisition` or `mirrors`) |
| `setup_platforms`, `refresh_lists`, `ensure_tool` | Setup OS or Linux distribution IDs, package-list refresh preview and post-`pre_install` refresh (a provider declaring `refresh_lists` must accept the boolean settings `update` and `skip_update` in its `install` command), and a prerequisite `ensure-installed` step for templates |
| `dependents`, `protect` | System dependency lookup and additional protected package globs |
| `reversible` | Allow compensation of a plain single-package install only after explicit prior absence |
| `debian_packages`, `container_exclusion` | Packages suitable for a Debian-based devcontainer, or a reason to omit them |

Use `Provider.HandlePackageQuery` for `dependents` (reverse dependencies), `package-info` (backup details), and `security-updates` (diagnostics), or `Provider.HandlePackageItemQuery` when the query also needs the command context, decoded item, and settings (as `repository-status` does to read declared package sources). Each accepts one package ID, registers the user-scope command if not already declared, and returns a planned result with a JSON string array in `data`. Return an error for a failed query. Lines that you return with the error are kept in the failed result, and `devex status` shows both. An answer such as "no updates" is not a failure, even if the tool has an exit code for it. `RunQuery` runs a native command in English (`LC_ALL=C`) and puts the tool's own message in its error; `RunQueryWithEnv` adds tool-specific environment variables (such as `HOMEBREW_NO_AUTO_UPDATE=1`) alongside `LC_ALL=C`; `ExitStatus` reads the exit code from that error; and `InfoField` reads a labeled value from colon-separated output. A command that you register with `Provider.Handle` instead can build the same results with `QueryResult`. The separate system operation `autoremove` takes no items and must honor dry runs.

### Protocol version checks

- The CLI refuses any plugin that reports a newer `api_version` than `sdk.APIVersion` (prompting the user to upgrade `devex`).
- When a plugin reports an older or missing `api_version`, the CLI automatically downloads an updated release from the registry when online; offline or failed updates return an actionable `*sdk.PluginAPIVersionError`.
- A plugin refuses any request whose `api_version` differs from its own and exits non-zero.

### Inline flag parsing (`ParseFlagArgs` and `RequestFromArgs`)

When CLI callers (`devex plugin run`, templates, and catalog plugin steps) convert argv tokens into a v2 `Request`:

- Flag values must be inline: `--key=value` or `-k=value`.
- A bare `--flag` means `true` (so `--cask docker` sets `cask: true` and keeps `docker` as an item, not `cask: "docker"`).
- Repeating a value flag builds a list.
- Dashes in flag keys become underscores (`--with-volumes` becomes `with_volumes`).
- Positional tokens become `PackagesItem` entries.
- `--dry-run` (boolean) and `--scope=user|system|machine` become `Request.Options` fields (each may be given at most once), and `RequestFromArgs` sets `strict_settings: true` so unknown flags fail.
- Before any operand, `--` only ends flag parsing and the words after it become operands. After an operand, words after `--` become that item's `command` list; Docker uses them on `install`, `exec`, and `ensure-installed` with image operands, and other Docker commands refuse them. Plugins whose items run no command treat them as extra operands.

## Writing a plugin with `sdk.Provider`

Use `sdk.NewProvider[Item, Settings](info)` to decode typed items and settings, register handlers, and serve requests from `main()` with `sdk.Serve`:

```go
package main

import (
	"context"

	sdk "github.com/jameswlane/devex/packages/plugin-sdk"
)

type MyItem struct {
	sdk.PackagesItem
}

type MySettings struct {
	Purge bool `json:"purge,omitempty"`
}

func NewMyPlugin() *sdk.Provider[MyItem, MySettings] {
	info := sdk.PluginInfo{
		APIVersion:  sdk.APIVersion,
		Name:        "package-manager-example",
		Version:     "0.1.0",
		Description: "Example protocol v2 plugin",
		Provides:    []string{"example"},
		Roles:       []string{"system-packages"},
		Commands: []sdk.PluginCommand{
			{
				Name:        sdk.CommandInstall,
				Description: "Install packages",
				Privilege:   &sdk.OperationPrivilege{Scope: sdk.ScopeSystem},
			},
			{
				Name:        sdk.CommandUninstall,
				Description: "Uninstall packages",
				Privilege:   &sdk.OperationPrivilege{Scope: sdk.ScopeSystem},
			},
		},
	}

	p := sdk.NewProvider[MyItem, MySettings](info)
	p.Handle(sdk.CommandInstall, func(ctx context.Context, cc *sdk.CommandContext, items []MyItem, settings MySettings) ([]sdk.Result, error) {
		cc.Progress("", "Installing packages", 10)
		results := make([]sdk.Result, 0, len(items))
		for _, item := range items {
			results = append(results, sdk.Result{
				Item:    item.ID,
				Status:  sdk.StatusInstalled,
				Changes: []sdk.Change{{Kind: "package", Action: "installed", Name: item.ID}},
			})
		}
		return results, nil
	})
	p.Handle(sdk.CommandUninstall, func(ctx context.Context, cc *sdk.CommandContext, items []MyItem, settings MySettings) ([]sdk.Result, error) {
		results := make([]sdk.Result, 0, len(items))
		for _, item := range items {
			results = append(results, sdk.Result{
				Item:    item.ID,
				Status:  sdk.StatusRemoved,
				Changes: []sdk.Change{{Kind: "package", Action: "removed", Name: item.ID}},
			})
		}
		return results, nil
	})
	return p
}

func main() {
	sdk.Serve(NewMyPlugin())
}
```

Pass the handler's `ctx` as the first argument to `sdk.ExecCommandWithTimeout`,
`sdk.ExecCommandWithTimeoutAndOperation`, and `PackageManagerPlugin.ExecManagerCommand`,
so a stop signal ends the child command.

### Changing the user's settings files

Use `settingsfile.Edit` or `settingsfile.Replace` instead of `os.WriteFile` for a
settings file that the user can also change. They save a private copy next to the
file first, never leave half a file, and leave a file alone when it already has
the right content. Pass the changes they return to `settingsfile.Status`.

For a command that saves a backup, use `settingsfile.MakeBackupDir` and
`settingsfile.NewBackup`, so that only the user can read the new backup and the
earlier ones. They don't change the permissions of an existing folder that the
user chose.

For desktop settings, list the folders under the config directory in
`settingsfile.Folders`. Its `Backup` saves the folders that exist. `Restore`
checks the archive and backs up current settings before replacing the folders
in the archive. Return its changes so the user can find that backup.

### Declaring `provides`, `roles`, and `requires`

The CLI keeps no hardcoded provider list. A provider exists only because a plugin manifest declares it under `provides` — read from the cached registry index (fetched once in memory when the cached index is missing, older than an hour, or declares no providers, unless `--offline` or `--skip-plugin-download` is set) and from locally installed plugins (`--plugin-info`). Non-empty declarations from an installed plugin override its registry entry, while any field omitted or empty in `--plugin-info` (including `platforms`, or an empty `provides`, `roles`, or `requires` list) falls back to the registry entry — so an empty local list cannot clear a registry declaration. Publishing a provider plugin to the registry makes its `provides` names usable in catalog entries with no CLI change.

Keep these three fields in sync between `sdk.PluginInfo` and `metadata.yaml`:

- **`Provides` / `provides`**: Catalog `provider:` names the plugin serves (exact match, e.g. `["example"]` on `package-manager-example`; `tool-<name>` plugins declaring role `vcs-host` resolve separately as setup-only VCS hosts).
- **`Roles` / `roles`**: Stack roles the provider can fill (such as `system-packages`, `desktop-apps`, `runtimes`, `js-packages`, `python-packages`, `vcs-host`, `shell`, or custom role names). Leave `Roles` empty for providers like `curlpipe`, `docker`, and `nixflake` that are not selected by role.
- **`Requires` / `requires`**: Catalog application names that install the provider's own tool (for example `["mise"]` or `["Node.js"]`). DevEx automatically plans these prerequisites before any install option using the provider; names that do not match a catalog application are treated as native packages and left out of plans.

`metadata.yaml` can also declare `detect` (up to 10 executable names matching `[A-Za-z0-9_.-]` and at most 63 characters), served by the registry under `supports.detect` (`sdk.PluginSupport.Detect`). Any listed executable on `PATH` shows the provider's tool is installed for startup pre-download; when omitted, DevEx looks for an executable named after the provider. Because `--plugin-info` does not report `detect`, the CLI uses the registry entry's list.

See [Roles and stacks](../../apps/docs/content/docs/guides/plugin-authoring.mdx#roles-and-stacks) and [`requires` and implicit `ensure-installed`](../../apps/docs/content/docs/guides/plugin-authoring.mdx#requires-and-implicit-ensure-installed).

See `packages/package-manager-apk/main.go` for a complete package-manager implementation.

## Owning your configuration schema

A plugin owns its own configuration. The SDK generates a JSON Schema from the
`Item` and `Settings` types a provider is built with, and every provider answers
it:

```bash
devex-plugin-package-manager-example --schema
devex plugin run package-manager-example schema
devex plugin schema package-manager-example
```

The document has two sections. `item` is the provider section a catalog install
option may carry, and `settings` is the block allowed under
`plugins.<name>` in the user's configuration. The CLI validates both against
the schema, caches it by plugin name, version and binary checksum, and sends the
settings block in every request.

Embed `sdk.ItemBase` in your item type for the fields the CLI fills on every
item (`id`, `packages`, `options`); `sdk.PackagesItem` is that same type under
its original name, so a simple package manager needs no item type of its own.
A provider that downloads an item's `packages` or `id` when it has no `url`
embeds `sdk.DownloadItemBase` instead: the same fields, with `id` and
`packages` marked `x-devex-source: url`, so organization policy checks them. A
marked value without a scheme, such as a package name or local file, is not
checked.
Embed `sdk.SettingsBase` in your settings type to accept the settings the CLI
reads itself. The generated settings schema always includes them, whether or
not your type embeds it, because the CLI consumes them and never forwards them:

| Setting | Meaning |
| --- | --- |
| `enabled: false` | The CLI refuses to run this plugin at all. It consumes the setting rather than forwarding it, so `--enabled` is not a flag your provider receives. |

The `devex` struct tag annotates a field. Its parts are comma-separated, so a
description cannot contain a comma:

```go
type ExampleItem struct {
	sdk.ItemBase
	URL   string `json:"url,omitempty" devex:"required,source=url,description=Script that is downloaded and run"`
	Key   string `json:"key,omitempty" devex:"source=key"`
	Scope string `json:"scope,omitempty" devex:"enum=user|system"`
}

type ExampleSettings struct {
	sdk.SettingsBase
	Token string `json:"token,omitempty" devex:"secret,description=Registry token"`
}
```

| Tag part | Effect |
| --- | --- |
| `required` | The field is listed in the schema's `required`. Nothing is required unless it says so. On a plugin's `settings` schema, `sdk.Provider` refuses a request right after decoding it and before the handler runs whenever a required setting is missing or null (including inside nested sections, list entries, and map entries), combining `plugins.<name>` and flags on every command except `schema` (`plugin <name> is missing required setting "<path>": set plugins.<name>.<path> in your configuration` plus `or pass --<flag>` for top-level scalar settings). The CLI's `config validate` skips top-level `required` on a settings block because a flag can supply it. Top-level `required` on an `item` field is not enforced by the SDK, so plugins must check those themselves. |
| `source` or `source=<kind>` | Emits `x-devex-source: <kind>` (default `url`). The value names something the plugin will trust: a URL, repository, tap, remote, image, context, flake, tool, or signing key. On a map field, marks every value of the map. DevEx lists them and checks them against organization `sources` policy without knowing your fields. A trusted value you leave unannotated is invisible to that policy. |
| `prefix=<field>`, `options=<field>` | Beside `source=...`, emits `x-devex-source-parts` (`{"prefix": "<field>", "options": "<field>"}`) for a source written over several sibling fields (such as `backend` and `backend_options`). DevEx joins them as `prefix:value[key=value,...]` before checking organization `sources` policy. |
| `operands=<cmd>:<kind>\|...` | On an embedded item base (such as ``sdk.PackagesItem `devex:"operands=pull:image\|install:image"` ``) or on the `id` field of an item type with no embedded base (such as mise's `operands=install:tool\|ensure-installed:tool\|upgrade:tool`), emits `x-devex-operand-sources` mapping each command to a source kind. For those commands, DevEx checks `packages` (or `id` when `packages` is empty) against organization `sources` policy; operands of other commands are not checked. |
| `fetches=<cmd>:<url>\|...` | On an embedded item base (or on the `id` field of an item type without one), emits `x-devex-command-sources` (`{"<cmd>": ["<url>", ...]}`) for fixed URLs built into the plugin that a command always fetches. Repeat a command for several URLs; put a URL only some uses of the command need under `describes` instead, because policy refuses the whole command when it refuses one URL. |
| `describes=<cmd>\|...` | On an embedded item base (or on the `id` field of an item type without one), emits `x-devex-described-sources` (`["<cmd>", ...]`) for commands that fetch a built-in URL only in some cases. Before such a request runs under `sources` policy, DevEx asks `describe` and checks every URL in its `Downloads`, so the handler must work for each request the command accepts and fetch nothing itself. DevEx refuses the request when `describe` fails. |
| `secret` | Emits `x-devex-secret: true`. The CLI redacts the value in `devex config show`, plugin command logs, setup command previews, template plans, saved template runs, and schema-validation errors, and scrubs it from plugin stdout/stderr, progress messages, result errors, returned errors, `describe` display fields, and `devex plugin run` JSON output. A plugin that encodes or transforms a value (such as base64 or only part of `KEY=value`) can still print it, so never print secrets from a plugin. |
| `description=<text>` | Sets the field's `description`. |
| `enum=a\|b\|c` | Sets the field's `enum`. |
| `keys=<regex>` | On a map field, emits `propertyNames: {pattern: <regex>}`, so the CLI rejects a key the pattern does not match when it validates config. The regex uses Go `regexp` syntax and cannot contain a comma; a pattern Go cannot compile constrains nothing. Other fields ignore it. Until #1025 is fixed, the CLI's config loader lowercases these keys and splits them at dots before it validates them, so write a pattern that accepts lowercase keys. |

Structs become objects with `additionalProperties: false`, so a key the plugin
does not define is reported as an unknown field. Embedded structs are flattened
the way `encoding/json` promotes their fields, maps become objects, slices
become arrays, `sdk.StringList` accepts a string or a list of strings, and
`json.RawMessage` and `any` accept any JSON.

`HandleSchema` replaces the generated document when a plugin would rather
publish one it writes itself.

## Testing plugins

Use the [`sdktest`](sdktest/README.md) package:

- `sdktest.NewRequest` / `sdktest.RunProvider` / `sdktest.DescribeProvider` run a `sdk.RequestHandler` in-process over a real per-run `--request`/`--response` file pair.
- `sdktest.RunBinary` and `sdktest.PluginInfo` test compiled plugin binaries out-of-process.
- `sdktest.NewRecorder` fakes native executables (`apt-get`, `dnf`, `sudo`, etc.) and isolates `HOME`/XDG paths for deterministic command-contract tests.

#### `is-installed` result contract

`devex status`, uninstall, and dependency checks send an `is-installed` request with one item per package. The plugin must distinguish three outcomes:

| Outcome | Handler returns | Result status | DevEx reports |
| --- | --- | --- | --- |
| Package is installed | `sdk.Result{Item: id, Status: sdk.StatusInstalled}`, `nil` error | `installed` (exit `0`) | `healthy` (installed) |
| Query ran and package is absent | `sdk.Result{Item: id, Status: sdk.StatusNotInstalled}`, `nil` error | `not_installed` (exit `0`) | `not_installed` |
| Query itself failed (manager missing, database locked, bad input) | non-nil error (or `sdk.StatusFailed` result) | `failed` (non-zero exit) | `error`; uninstall keeps its tracking record |

Callers inspect `resp.MissingItems()` for absent item IDs. Never report a failed query as `not_installed`, and do not call `os.Exit` from a handler — return results and errors and let `sdk.Serve` write the response stream and choose the exit status.

When invoked via `devex plugin run <plugin> is-installed <pkg>...`, the CLI exits non-zero if `resp.MissingItems()` is non-empty so shell conditionals continue to work. `devex status` and uninstall pre-checks query `is-installed` for any provider plugin that lists `is-installed` in `--plugin-info` (`info.HasCommand(sdk.CommandIsInstalled)`), including third-party plugins. For package-manager providers whose plugin is unavailable (not installed, offline, or denied), `devex status` reports an `error` with category `plugin_unavailable`, not `unknown`. Built-in install methods (`plugin` and `script`) have no provider-level installed query and report `unknown` (not an `error`), as do loaded plugins without `is-installed` and items under a `sdk.CapabilityRequiresInstalledBinary` (`requires-installed-binary`) plugin that do not set a non-empty `installed_binary`.

## Authoring and releasing a plugin

See the full [Provider Plugin Authoring Guide](../../apps/docs/content/docs/guides/plugin-authoring.mdx) and the runnable sample provider at [`testdata/sample-provider/`](testdata/sample-provider/main.go) (verified by [`sample_provider_test.go`](sample_provider_test.go)).

### Typical plugin layout

```text
packages/package-manager-example/
├── main.go             # sdk.NewProvider + sdk.Serve entry point
├── metadata.yaml       # Registry & GoReleaser manifest (platforms, provides, detect, roles, requires, schemas, item_from_operand)
├── .goreleaser.yml     # Generated by `pnpm release:generate` — never edit by hand
├── go.mod              # Independent Go module replacing ../plugin-sdk
├── go.sum
├── Taskfile.yml        # build, test, lint, install:local, clean
├── package.json
└── turbo.json
```

### Build, test, and install locally

```bash
# Build and run tests in a plugin directory
task build
task test
task lint

# Install the binary into the resolved DevEx plugins directory
task install:local

# Regenerate and check plugin .goreleaser.yml files after editing metadata.yaml
pnpm release:generate
pnpm release:check
```

## 📄 License

Licensed under the [Apache-2.0 License](../../LICENSE).

---

<div align="center">

**[DevEx CLI](../../apps/cli)** • **[Plugin Registry](https://registry.devex.sh)** • **[Plugin Authoring Guide](https://docs.devex.sh/guides/plugin-authoring)** • **[Report Issues](https://github.com/jameswlane/devex/issues)**

</div>

Operation privileges and platform adapter extension points are documented in [PRIVILEGES.md](PRIVILEGES.md).

## Unattended execution

The host sets `DEVEX_UNATTENDED=1` on plugin processes when non-interactive mode
is selected, including `--non-interactive`, its Viper configuration/environment
aliases, and CI detection. Plugins call `sdk.Unattended()` to read this contract;
`CI=true` also enables it when a plugin is invoked directly. An unset variable
keeps existing interactive behavior. No positional arguments or metadata fields
are required, so existing plugin entry points remain compatible.

Go hosts can use `sdk.WithUnattended(ctx)` or `Request.Options.Unattended` with
`ExecutableManager.Run` and `sdk.RunBinary`, or set `ExecutionRequest.Unattended`
for a scoped operation. An unattended plugin
always gets EOF on stdin. A scoped operation gets EOF instead of an inherited
terminal or file, but keeps in-memory input such as a file body piped to `tee`.
The SDK also passes the environment
contract to child plugins, and uses `sudo -n` for elevation. macOS unattended
operations also use non-prompting sudo instead of an authorization dialog;
Windows requires an already-authorized administrator process. Missing elevation
credentials return an `AuthorizationError` promptly, preserving the native exit
status. Package-manager failures remain ordinary command failures. Provision
sudo authorization before unattended runs; no password is read from stdin.
`ExecutionRequest.Env` supplies per-operation environment assignments, including
across identity/elevation boundaries, without changing host process globals.

Mutating operations confirm transactions by default when the manager supports a
safe confirmation option. Native mappings are:

| Manager | Confirmation / input behavior |
| --- | --- |
| DNF | `install/remove/upgrade --assumeyes`; repository refresh uses `makecache` |
| Zypper | Global `--non-interactive` before `install`, `remove`, `refresh`, or `update` |
| APK | `--no-interactive` on add, delete, and upgrade, overriding interactive configuration |
| emerge | `--ask=n` on package mutations and repository synchronization |
| eopkg | `--yes-all` on install/remove |
| XBPS | `xbps-install --yes` and `xbps-remove --yes` |
| RPM | Native `--install` / `--erase` do not ask for confirmation; repository refresh is unsupported |
| Snap | Native install/remove/refresh do not prompt; the SDK handles sudo |
| Flatpak | `-y` on install/uninstall/update; unattended mode also adds `--noninteractive` to package mutations |
| Homebrew | `NONINTERACTIVE=1` for mutating operations, preserving user scope |
| APT | Existing `-y` on install/remove/upgrade; unattended mode sets `DEBIAN_FRONTEND=noninteractive` |
| pip | `uninstall -y`; unattended mutations also use `--no-input` to reject credential prompts |
| mise | Install/uninstall/upgrade require no transaction confirmation; stdin is closed in unattended mode |

DEB/dpkg, AppImage, Docker, curlpipe and Nix inherit the same closed-input SDK
contract. Native tools and installer scripts must fail on EOF if they still need
input; unattended mode does not grant new authority or accept licenses/trust
configuration. Use the normal caller context to bound commands that do not obey
EOF. Pacman and yay's native argv/confirmation work is tracked separately in
[PR #286](https://github.com/jameswlane/devex/pull/286) and
[PR #287](https://github.com/jameswlane/devex/pull/287).

Tests use `sdktest.NewRecorder` and `sdktest.CloseStdin` to run exact native argv
contracts without native package managers or the real home directory.

See [Download verification](DOWNLOAD_VERIFICATION.md) for direct artifact metadata,
trust configuration, verification policy, and installed plugin validation.

## Describing changes before they run

A `describe` request (`command: "describe"`, `target_command: "<command>"`, `options: {dry_run: true, unattended: true}`) asks a plugin what a command would change without changing anything. The plugin emits one `result` event whose `data` field holds a JSON `sdk.Description` (with status `planned`, or `already_installed` when `already_satisfied` is true) and exits `0`. DevEx's setup Confirmation screen, `devex install --dry-run`, and `--describe` output stay unchanged.

```json
{
  "schema_version": 1,
  "plugin": "package-manager-mise",
  "command": "ensure-installed",
  "already_satisfied": false,
  "actions": [
    {"kind": "shell", "target": "sh <verified mise installer>", "scope": "user", "detail": "installs mise to ~/.local/bin/mise"},
    {"kind": "file", "target": "/home/dev/.bashrc", "scope": "user", "detail": "append mise activation"}
  ],
  "downloads": [
    {"url": "https://github.com/jdx/mise/releases/latest/download/install.sh", "verification": {"policy": "required", "signature_url": "…", "fingerprint": "…"}}
  ],
  "notes": []
}
```

- `kind` is `package`, `repository`, `service`, `group`, `file`, `download` or `shell`.
- `scope` is `user`, or `system` when the change needs sudo.
- `already_satisfied` is true when the command would change nothing, and `actions` is then empty.
- `downloads` carry the same `ArtifactVerification` the command checks before it uses the file.
- `notes` are things the user should know, such as logging out for a new group.

To support it, register a `sdk.DescribeHandler[Item, Settings]` with `Provider.HandleDescribe`. Write the command once against `*sdk.Changes`, so the description comes from the same code path that runs:

```go
func (p *Plugin) ensureInstalled(ctx context.Context, changes *sdk.Changes) error {
	if installed() {
		return nil // nothing recorded: already_satisfied
	}
	changes.Download(sdk.PlannedDownload{URL: url, Verification: verification})
	return changes.Do(sdk.PlannedAction{Kind: sdk.ActionShell, Target: "sh install.sh", Scope: sdk.ScopeUser},
		func() error { return runInstaller(ctx) }) // skipped when describing
}

func (p *Plugin) handleDescribe(ctx context.Context, _ *sdk.CommandContext, targetCommand string, _ []MyItem, _ MySettings) (sdk.Description, error) {
	if targetCommand != sdk.CommandEnsureInstalled {
		return sdk.Description{}, sdk.ErrDescribeUnsupported
	}
	changes := sdk.NewChanges(true)
	if err := p.ensureInstalled(ctx, changes); err != nil {
		return sdk.Description{}, err
	}
	return changes.Description(p.Info().Name, targetCommand, nil), nil
}
```

`Provider` routes `command: "describe"` to the registered describe handler, runs it unattended, and sets `supports_describe: true` in `Provider.Info()` (returned by `--plugin-info`). Hosts only send `describe` to plugins that advertise `supports_describe`. A command the plugin cannot describe returns `sdk.ErrDescribeUnsupported`, which exits with status `3` (`sdk.DescribeUnsupportedExitCode`). The host then shows the step as "not previewed". Read-only probes such as `which mise` are fine while describing; downloads, package changes and file writes belong inside `Changes.Do`. Test it with `sdktest.DescribeProvider`: a describe call must record no mutating native calls.

Hosts call `ExecutableManager.DescribePlugin(ctx, pluginName, req)`, which never elevates or reads stdin, and returns `sdk.ErrDescribeUnsupported` for plugins without support. Users can also inspect a plugin's plan from the CLI with `devex plugin run <plugin> describe <command> [args...]`.
