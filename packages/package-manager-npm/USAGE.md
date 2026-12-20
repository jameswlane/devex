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
    version: "^5" # optional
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

## Version checks

`is-installed` and `ensure-installed` check each installed package as follows:

- Omit `version` to accept any installed version. New installs and named upgrades
  default to `latest`.
- Exact versions ignore build metadata (for example, `5.4.2+local` matches
  `5.4.2`). Ranges such as `^5`, `~5.1`, `5`,
  `5.x` and `5.1` are checked locally. A prerelease can satisfy a range only
  when the range names a prerelease of the same major, minor and patch.
- An explicit dist-tag such as `latest` or `next` runs
  `npm view <package>@<tag> version` against the configured registry once
  per package and tag per request. A failed lookup or invalid response returns
  an error.

`ensure-installed` installs missing packages and replaces mismatched versions.

## Settings

- `registry` (`x-devex-source: url`): Custom npm registry URL passed via `--registry`.
- `global_dir`: Global installation prefix passed via `--prefix` and `npm_config_prefix`.

## Commands

If the plugin warns that it could not refresh mise's shims, the npm change
succeeded and you can run `mise reshim` manually.

- `ensure-installed`: Installs missing global packages, or checks that `npm` is available when given no items.
- `install`: Runs `npm install -g --allow-scripts=<package> <package>@<version>`.
- `uninstall`: Runs `npm uninstall -g <package>`.
- `upgrade`: Installs `<package>@<version>` (default `latest`), or runs `npm update -g` when given no items.
- `is-installed`: Parses `npm ls -g --json --depth=0` and reports per-item status.
- `list`: Lists top-level globally installed npm packages.
- `describe`: Returns planned actions without executing `npm`.
- `schema`: Emits JSON Schemas for items and settings.
