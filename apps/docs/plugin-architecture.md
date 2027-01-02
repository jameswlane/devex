# DevEx Plugin Architecture

DevEx uses a modular plugin architecture to keep the core CLI lightweight while supporting extensive platform-specific functionality. This document describes the plugin system architecture, development process, and distribution.

## Overview

The plugin system moves OS-specific and desktop environment-specific code out of the main binary into standalone executable plugins that are dynamically downloaded based on platform detection.

### Benefits

- **Lightweight Core**: Main binary is ~5MB instead of ~50MB
- **Platform-Specific**: Only downloads plugins needed for your platform
- **Extensible**: Easy to add new package managers and desktop environments
- **Independent Versioning**: Plugins can be updated independently
- **Offline Support**: Downloaded plugins are cached locally

## Architecture

```
┌─────────────────┐    ┌─────────────────┐    ┌─────────────────┐
│   DevEx Core    │    │  Plugin System  │    │ Plugin Registry │
│                 │    │                 │    │  (Vercel API)   │
│ • Platform      │───►│ • Detection     │───►│                 │
│   Detection     │    │ • Download      │    │ • Plugin Index  │
│ • Plugin        │    │ • Management    │    │ • Metadata      │
│   Bootstrap     │    │ • Execution     │    │ • Binaries      │
└─────────────────┘    └─────────────────┘    └─────────────────┘
                              │
                              ▼
                    ┌─────────────────┐
                    │     Plugins     │
                    │                 │
                    │ Package Mgr:    │
                    │ • apt, dnf      │
                    │ • brew, winget  │
                    │ • chocolatey    │
                    │ • scoop         │
                    │ • vendor        │
                    │ • windows-      │
                    │   feature       │
                    │                 │
                    │ Desktop:        │
                    │ • gnome, kde    │
                    │ • xfce, cosmic  │
                    └─────────────────┘
```

## Plugin Types

### 1. Package Manager Plugins

Handle installation and management of software packages.

**Examples**: `package-manager-apt`, `package-manager-brew`, `package-manager-winget`, `package-manager-chocolatey`, `package-manager-scoop`, `package-manager-vendor`, `package-manager-windows-feature`

**Commands**: `ensure-installed`, `install`, `uninstall`, `is-installed`, `upgrade`, `list`, `describe`, `schema` (plus optional standard commands such as `add-repository` or `item-from-operand`, and manager-specific commands such as `search` or `update`)

### 2. Desktop Environment Plugins

Configure desktop-specific settings, themes, and extensions.

**Examples**: `desktop-gnome`, `desktop-kde`, `desktop-xfce`, `desktop-cosmic`

**Commands**: `configure`, `set-background`, `install-extensions`, `apply-theme`

### 3. Platform System Plugin

Handles OS-specific system configuration.

**Plugin**: `system-setup`

**Commands**: `configure`, `apply`, `validate`, `dock`, `spotlight`, `iterm2`, `wallpaper`, `features`, `terminal`, `defender`, `backup`

## Plugin Discovery and Loading

### 1. Platform Detection

On startup, DevEx detects:
- Operating system (`linux`, `darwin`, `windows`)
- Linux distribution ID and the distributions it is based on (`/etc/os-release` `ID` and `ID_LIKE`, e.g., `ubuntu`, `debian`, `fedora`, `arch`)
- Desktop environment (`gnome`, `kde`, `xfce`, etc.)
- Available package managers (providers from loaded manifests whose OS/distribution matches and whose tool executable is on `PATH`)

### 2. Plugin Resolution

DevEx chooses which package-manager plugins to pre-download at startup from plugin manifests rather than a fixed per-OS list:

- Providers with the `system-packages` role (installed plugins count as known providers even when the registry index is not cached, including offline)
- Whose manifest supports the current OS — and on Linux, matches the host's distribution ID or the distributions it is based on (from `platforms.linux.distros` in `metadata.yaml`, served by the registry as `supports.distributions`; empty matches any Linux distribution). An installed-only plugin manifest without `platforms` is treated as running on this host.
- Whose tool is on `PATH` — any executable declared in manifest `detect` (served by the registry as `supports.detect`, e.g., `xbps-install` for `xbps`, `dpkg` for `deb`, `nix-env` or `nix` for `nixpkgs`), or the provider name (e.g., `apt`, `dnf`, `brew`, `winget`) when `detect` is omitted
- Ordered by manifest `priority` (lower numbers first), honoring manifest `conflicts`: when two selected providers conflict (for example, `package-manager-dnf` declares `conflicts: [package-manager-yum]`), only the higher-priority one is pre-downloaded

Along with those primary package-manager plugins, startup includes the detected Linux desktop environment plugin (when available) and essential tool plugins (`tool-shell`, `tool-git`). Universal managers such as `flatpak`, `snap`, and `appimage` are not pre-downloaded at startup; they are installed on first use like any other plugin.

### 3. Download Process

```
1. Check ~/.local/share/devex/plugins/ for existing plugins
2. Query registry for missing plugins
3. Download platform-specific binaries
4. Verify checksums
5. Make executable and cache locally
```

### 4. Protocol v2 Execution and Version Checks

DevEx discovers each plugin's manifest by invoking `<plugin> --plugin-info`, which prints JSON including `api_version: 2`, `capabilities`, `commands`, `supports_describe`, and per-command privilege metadata.

To execute a command, the CLI writes a JSON `sdk.Request` (`api_version`, `command`, `target_command`, `items`, `settings`, `environment`, `options`) into a private temporary run directory (`0700`, files `0600`) and invokes:

```bash
devex-plugin-<name> --request <dir>/request.json --response <dir>/events.ndjson
```

The request does not use stdin, and structured NDJSON events (`progress` and per-item `result` lines) go to `events.ndjson`. `stdin`, `stdout`, and `stderr` stay attached to the terminal so interactive prompts and sudo work normally across Unix and Windows. If a plugin exits `0` without reporting a `result` for a requested item, the CLI marks that item `failed` (`describe` and `schema` are exempt).

Version compatibility is strict:
- The CLI refuses plugins reporting a newer `api_version` than it supports.
- When an installed plugin reports an older `api_version`, the CLI downloads an updated release from the registry (when online) or fails with an actionable error.
- Plugins refuse requests whose `api_version` differs from their own.

Users can invoke installed plugins directly through `devex plugin run`:

```bash
devex plugin run package-manager-apt install firefox
devex plugin run desktop-gnome apply-theme Adwaita-dark
devex plugin run tool-stackdetector detect --path=.
```

## Plugin Development

### Creating a New Plugin

1. **Initialize Plugin Structure**:

```bash
mkdir packages/my-plugin
cd packages/my-plugin

# Create go.mod
go mod init github.com/jameswlane/devex/packages/my-plugin

# Add SDK dependency
go mod edit -require github.com/jameswlane/devex/packages/plugin-sdk@latest
go mod edit -replace github.com/jameswlane/devex/packages/plugin-sdk=../plugin-sdk
```

2. **Implement a Protocol v2 Provider**:

```go
package main

import (
    "context"
    "fmt"
    sdk "github.com/jameswlane/devex/packages/plugin-sdk"
)

var version = "dev"

type MyItem struct {
    sdk.PackagesItem
}

type MySettings struct{}

func NewMyPlugin() *sdk.Provider[MyItem, MySettings] {
    info := sdk.PluginInfo{
        APIVersion:  sdk.APIVersion,
        Name:        "my-plugin",
        Version:     version,
        Description: "My custom plugin",
        Commands: []sdk.PluginCommand{
            {
                Name:        "hello",
                Description: "Say hello",
                Usage:       "Print a greeting message",
            },
        },
    }

    prov := sdk.NewProvider[MyItem, MySettings](info)
    prov.Handle("hello", func(ctx context.Context, cc *sdk.CommandContext, items []MyItem, _ MySettings) ([]sdk.Result, error) {
        fmt.Println("Hello from my plugin!")
        if len(items) == 0 {
            return []sdk.Result{{Item: "hello", Status: sdk.StatusInstalled}}, nil
        }
        results := make([]sdk.Result, 0, len(items))
        for _, item := range items {
            results = append(results, sdk.Result{Item: item.ID, Status: sdk.StatusInstalled})
        }
        return results, nil
    })
    return prov
}

func main() {
    sdk.Serve(NewMyPlugin())
}
```

3. **Add Metadata** (`package.json`):

```json
{
	"name": "@devex/plugin-my-plugin",
	"version": "1.0.0",
	"description": "My custom DevEx plugin",
	"keywords": ["devex", "plugin"],
	"author": "Your Name",
	"license": "Apache-2.0",
	"devex": {
		"plugin": {
			"type": "utility",
			"platforms": ["linux", "darwin", "windows"],
			"dependencies": [],
			"priority": 5
		}
	}
}
```

4. **Add Build Configuration** (`Taskfile.yml`):

```yaml
version: "3"

vars:
  PLUGIN_NAME: devex-plugin-my-plugin

tasks:
  build:
    desc: Build plugin for all platforms
    cmds:
      - mkdir -p dist
      - GOOS=linux GOARCH=amd64 go build -ldflags="-s -w" -o dist/{{.PLUGIN_NAME}}-linux-amd64 .
      - GOOS=linux GOARCH=arm64 go build -ldflags="-s -w" -o dist/{{.PLUGIN_NAME}}-linux-arm64 .
      - GOOS=darwin GOARCH=amd64 go build -ldflags="-s -w" -o dist/{{.PLUGIN_NAME}}-darwin-amd64 .
      - GOOS=darwin GOARCH=arm64 go build -ldflags="-s -w" -o dist/{{.PLUGIN_NAME}}-darwin-arm64 .
      - GOOS=windows GOARCH=amd64 go build -ldflags="-s -w" -o dist/{{.PLUGIN_NAME}}-windows-amd64.exe .

  test:
    desc: Run tests
    cmds:
      - go test -v ./...
```

### Testing Plugins

Use Ginkgo BDD framework for comprehensive testing:

```go
// my_plugin_suite_test.go
package main_test

import (
    "testing"
    . "github.com/onsi/ginkgo/v2"
    . "github.com/onsi/gomega"
)

func TestMyPlugin(t *testing.T) {
    RegisterFailHandler(Fail)
    RunSpecs(t, "My Plugin Suite")
}

// my_plugin_test.go
var _ = Describe("My Plugin", func() {
    Describe("Plugin Information", func() {
        It("should return valid plugin info", func() {
            // Test plugin info command
        })
    })

    Describe("Command Execution", func() {
        It("should execute hello command", func() {
            // Test hello command
        })
    })
})
```

## Plugin Distribution

### Build System Integration

Plugins are built using GoReleaser with the main CLI:

```yaml
# .goreleaser.yml
builds:
  - id: plugin-my-plugin
    main: ./packages/my-plugin
    binary: devex-plugin-my-plugin
    env:
      - CGO_ENABLED=0
    goos:
      - linux
      - darwin
      - windows
    goarch:
      - amd64
      - arm64
```

### Registry Structure

The CLI fetches plugin metadata from `GET https://registry.devex.sh/api/v1/registry?resource=plugins` using `page` and `limit` pagination (`data.plugins[]`).

`GET https://registry.devex.sh/api/v1/registry.json` returns a JSON object (`base_url`, `version`, `last_updated`, `plugins`) whose `plugins` map is keyed by plugin name with each plugin's binaries and manifest fields (`api_version`, `provides`, `roles`, `requires`):

```json
{
	"base_url": "https://registry.devex.sh/api/v1/plugins",
	"version": "2.0.0",
	"last_updated": "2026-01-01T12:00:00Z",
	"plugins": {
		"package-manager-apt": {
			"name": "package-manager-apt",
			"version": "1.2.0",
			"description": "APT package manager support",
			"type": "package-manager",
			"priority": 10,
			"status": "active",
			"api_version": 2,
			"provides": ["apt"],
			"roles": ["system-packages"],
			"requires": [],
			"platforms": {
				"linux-amd64": {
					"url": "https://github.com/.../devex-plugin-package-manager-apt_linux_amd64.tar.gz",
					"checksum": "abc123...",
					"size": 5242880
				}
			},
			"tags": ["package-manager"]
		}
	}
}
```

`/api/v1/registry` (`data.plugins[]`), `/api/v1/registry.json` (`plugins.<name>`), and `/api/v1/plugins/<name>/versions/<version>` serve the same `api_version` (`number | null`), `provides` (`string[]`), `roles` (`string[]`), and `requires` (`string[]`) fields. `/api/v1/registry` and `/api/v1/registry.json` also serve the latest version's `supports` metadata (including `distributions` and, when declared, `detect` and `item_from_operand`).

### Release Process

1. **Automatic Detection**: CI detects plugin changes using Turborepo
2. **Build**: GoReleaser compiles plugins for all platforms
3. **Release**: Binaries are published to GitHub releases
4. **Registry Update**: Script generates new registry.json
5. **Deployment**: Registry deployed to Vercel

## Plugin Management Commands

### User Commands

```bash
# List installed plugins
devex plugin list

# Search available plugins
devex plugin search gnome

# Install specific plugin
devex plugin install desktop-gnome

# Update all plugins
devex plugin update --all

# Show plugin information
devex plugin info desktop-gnome

# Remove plugin
devex plugin remove desktop-gnome
```

### Development Commands

```bash
# Build plugin locally
cd packages/my-plugin
task build

# Install for local testing
task install:local

# Run tests
task test

# Lint code
task lint
```

## Plugin SDK Reference

### Core Interfaces

```go
// RequestHandler is implemented by sdk.Provider[Item, Settings].
type RequestHandler interface {
    Info() PluginInfo
    ExecuteRequest(ctx context.Context, req Request, emitter *EventEmitter) ([]Result, error)
}

// CommandHandler handles one command with decoded typed items and provider settings.
type CommandHandler[Item any, Settings any] func(
    ctx context.Context,
    cc *CommandContext,
    items []Item,
    settings Settings,
) ([]Result, error)
```

### Helper Functions

```go
// Command utilities
sdk.CommandExists(cmd string) bool
sdk.ExecCommand(useSudo bool, name string, args ...string) error
sdk.RunCommand(name string, args ...string) (string, error)

// File utilities
sdk.FileExists(path string) bool

// System utilities
sdk.RequireSudo() bool
sdk.IsRoot() bool
sdk.GetEnv(key, defaultValue string) string
```

### Plugin Types

```go
// Base plugin for all plugins
type BasePlugin struct {
    info PluginInfo
}

// Package manager plugin with common functionality
type PackageManagerPlugin struct {
    *BasePlugin
    managerCommand string
}
```

## Best Practices

### 1. Error Handling

- Provide helpful error messages with suggestions
- Gracefully handle missing dependencies
- Use proper exit codes

### 2. Platform Compatibility

- Check for required tools before executing
- Provide meaningful error messages when unavailable
- Handle different OS behaviors appropriately

### 3. Security

- Validate all inputs
- Use exec.Command instead of shell execution where possible
- Check file permissions before operations

### 4. Performance

- Cache expensive operations
- Minimize startup time
- Use efficient algorithms for bulk operations

### 5. User Experience

- Provide progress feedback for long operations
- Use consistent command naming
- Include helpful examples in usage text

## Examples

### Package Manager Plugin

See `packages/package-manager-apt/` for a complete example of a package manager plugin with:
- Installation and removal commands
- Package search and listing
- Security validation
- Comprehensive error handling

### Desktop Environment Plugin

See `packages/desktop-gnome/` for a complete example of a desktop plugin with:
- Configuration management
- Theme and wallpaper setting
- Extension installation
- Backup and restore functionality

## Troubleshooting

### Plugin Not Found

- Check platform compatibility in plugin metadata
- Verify internet connection for downloads
- Use `--offline` flag to run with cached plugins only

### Plugin Execution Errors

- Ensure required dependencies are installed
- Check plugin permissions (should be executable)
- Use `--verbose` flag for detailed debugging

### Development Issues

- Verify SDK import paths are correct
- Run `task build` to compile plugin locally
- Use `task install:local` for testing
- Check plugin implements all required interface methods

## Future Enhancements

### Planned Features

1. **Plugin Sandboxing**: Restrict plugin file system and network access
2. **Plugin Signing**: Cryptographic verification of plugin authenticity
3. **Hot Reloading**: Update plugins without CLI restart
4. **Plugin Marketplace**: Community plugin discovery and sharing
5. **Configuration Plugins**: Custom YAML schema support

### Contributing

1. Follow the plugin development guide above
2. Include comprehensive Ginkgo tests
3. Document all commands and flags
4. Submit PR with plugin in `packages/` directory
5. Update this documentation for new plugin types
