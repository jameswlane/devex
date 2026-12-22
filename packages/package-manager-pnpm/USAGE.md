# Using package-manager-pnpm

Inspect the plugin's item and settings schemas with:

```sh
devex plugin schema package-manager-pnpm
```

The plugin uses pnpm from `PATH` and ignores the project's `packageManager` pin.

## Catalog item section

```yaml
- provider: pnpm
  platforms: [linux, macos, windows]
  pnpm:
    package: typescript
    version: "^5" # optional
```

## Version checks

`is-installed` and `ensure-installed` check each installed package as follows:

- Omit `version` to accept any installed version. New installs and named upgrades
  default to `latest`.
- Exact versions ignore build metadata (for example, `5.4.2+local` matches
  `5.4.2`). Ranges such as `^5`, `~5.1`, `5`,
  `5.x` and `5.1` are checked locally. A prerelease can satisfy a range only
  when the range names a prerelease of the same major, minor and patch.
- An explicit dist-tag such as `latest` or `next` runs
  `pnpm view <package>@<tag> version` against the configured registry once
  per package and tag per request. A failed lookup or invalid response returns
  an error.

`ensure-installed` installs missing packages and replaces mismatched versions.

## Build scripts

For `install`, `ensure-installed`, and named `upgrade` runs, the plugin passes
`--allow-build` for each requested package on pnpm 10.4.0 and later (or when
pnpm's version cannot be determined). Older versions use pnpm's own defaults:
pnpm 9 runs build scripts by default, while pnpm 10.0–10.3 skips them by
default.

When pnpm reports version 10.4.0 or later, the plugin reads the global
project's `pnpm-workspace.yaml` (and the `pnpm` field of `package.json` in
pnpm 10's layout) and omits `--allow-build` for packages listed in
`ignoredBuiltDependencies`, set to `false` in `allowBuilds`, or given
`build: false` in pnpm 12's `permissions` (either as a map of packages or
under `permissions.rules`). On pnpm 12 it also reads these settings from
`globalPackagesConfig` in the global `config.yaml`, where
`pnpm approve-builds -g` saves them.

A denial can name exact versions, such as `esbuild@0.25.0` or
`esbuild@0.25.0 || 0.25.1`. When the requested version is exact, the plugin
compares it with them. For a dist-tag such as `latest` or a range, it omits
`--allow-build`, because pnpm may pick a denied version (with
`minimumReleaseAge`, for example, not the newest one), and warns that it did
not approve the build. Without this, pnpm 12 would skip the denied version's
build but save the approval for every other version.

If pnpm still
rejects an approval conflict, the plugin retries once without `--allow-build`
for the reported packages. Any denied package installed or upgraded this way
gets a warning on stderr and in `data.warnings`.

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
