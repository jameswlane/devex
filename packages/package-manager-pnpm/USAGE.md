# Using package-manager-pnpm

Inspect the plugin's item and settings schemas with:

```sh
devex plugin schema package-manager-pnpm
```

## Catalog item section

```yaml
- provider: pnpm
  platforms: [linux, macos, windows]
  pnpm:
    package: typescript
    version: latest # optional, defaults to latest
```

## Settings

- `registry` (`x-devex-source: url`): Custom npm registry URL passed via `--registry`.
- `global_dir`: pnpm global directory passed via `--global-dir` and `PNPM_HOME`.

## Commands

- `ensure-installed`: Installs missing global packages, or checks that `pnpm` is available when given no items.
- `install`: Runs `pnpm add -g <package>@<version>`.
- `uninstall`: Runs `pnpm remove -g <package>`.
- `upgrade`: Installs `<package>@<version>` (default `latest`), or runs `pnpm update -g` when given no items.
- `is-installed`: Parses `pnpm ls -g --json` and reports per-item status.
- `list`: Lists top-level globally installed pnpm packages.
- `describe`: Returns planned actions without executing `pnpm`.
- `schema`: Emits JSON Schemas for items and settings.
