# Using package-manager-npm

Inspect the plugin's item and settings schemas with:

```sh
devex plugin schema package-manager-npm
```

## Catalog item section

```yaml
- provider: npm
  platforms: [linux, macos, windows]
  npm:
    package: typescript
    version: latest # optional, defaults to latest
    allow_scripts: [esbuild] # optional dependencies whose install scripts may run
```

npm 12 skips install scripts that its `allow-scripts` setting does not cover.
`install`, `upgrade` and `ensure-installed` pass `--allow-scripts=<package>`
for each requested package, so its own `postinstall` runs. List a dependency
in `allow_scripts` when the package needs that dependency's install script,
such as a native build (MiniMax Code lists `better-sqlite3`). npm ignores
your configured `allow-scripts` when the flag is passed, so the plugin reads it
with `npm config get -g allow-scripts` and passes those entries too. npm 10 and 11
accept the flag and run every script anyway.

## Settings

- `registry` (`x-devex-source: url`): Custom npm registry URL passed via `--registry`.
- `global_dir`: Global installation prefix passed via `--prefix` and `npm_config_prefix`.

## Commands

- `ensure-installed`: Installs missing global packages, or checks that `npm` is available when given no items.
- `install`: Runs `npm install -g --allow-scripts=<package> <package>@<version>`.
- `uninstall`: Runs `npm uninstall -g <package>`.
- `upgrade`: Installs `<package>@<version>` (default `latest`), or runs `npm update -g` when given no items.
- `is-installed`: Parses `npm ls -g --json --depth=0` and reports per-item status.
- `list`: Lists top-level globally installed npm packages.
- `describe`: Returns planned actions without executing `npm`.
- `schema`: Emits JSON Schemas for items and settings.
