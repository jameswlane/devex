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
    version: "^5" # optional
```

## Version checks

`is-installed` and `ensure-installed` check each installed package as follows.

- Omit `version` to accept any installed version. New installs and named upgrades
  default to `latest`.
- Exact versions such as `5.4.2` must match. Ranges such as `^5`, `~5.1`, `5`,
  `5.x` and `5.1` are checked locally. A prerelease can satisfy a range only
  when the range names a prerelease of the same major, minor and patch.
- An explicit dist-tag such as `latest` or `next` runs
  `pnpm view <package>@<tag> version` against the configured registry once
  per package and tag per request. A failed lookup or invalid response returns
  an error.

`ensure-installed` installs missing packages and replaces mismatched versions.

## Build scripts

For install, ensure-installed and named upgrades, the plugin passes
`--allow-build` for each requested package on pnpm 10.4.0 and later, or when
the version is unknown. Older versions use pnpm's own build policy. pnpm 9
runs dependency scripts by default. pnpm 10.0–10.3 skips them by default.

On supported versions the plugin checks the global project's
`pnpm-workspace.yaml` and, on pnpm 10, the `pnpm` field of `package.json`.
It omits approvals for names in `ignoredBuiltDependencies` or set to `false`
in `allowBuilds` (the pnpm 11 setting). If pnpm still reports a conflict, the
plugin retries once without approvals for the reported names. Successful
installs and upgrades of denied packages include a postinstall warning in
`data.warnings` and on stderr.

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
