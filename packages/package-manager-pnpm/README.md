# pnpm package manager plugin

Choose `pnpm` for the `js-packages` role to install global JavaScript CLIs with
`pnpm add -g`. Its manifest requires the
[**pnpm** catalog entry](../../apps/cli/config/applications/development/pnpm.yaml),
which installs pnpm through its official standalone installer for your platform,
and the **Node.js** catalog entry, because the CLIs pnpm installs run on `node`
and standalone pnpm does not put `node` on your `PATH`. Its `--plugin-info`
manifest also declares `batch-install` so multiple pnpm apps install in one
call.

Before it adds or upgrades a package at a dist-tag or exact version, the
plugin reads the package's
`engines.node` with `pnpm view` and compares it with the `node` first on
`PATH`, which runs the package's commands. When that Node.js is too old, it
stops with an error that names both versions; pnpm itself would only warn and
install a package that fails when it runs.

```yaml
stack:
  js-packages: pnpm
plugins:
  package-manager-pnpm:
    registry: https://registry.npmjs.org
    global_dir: ~/.local/share/pnpm
```

The plugin never escalates with `sudo`. Under `sudo` on Linux or macOS, it runs
as the invoking user (`SUDO_USER`) by default, including when `global_dir` is
unset, inside that user's home, or writable by that user. It stays root only
when `global_dir` is outside that user's home, is not writable by that user,
and root has `pnpm` (on `PATH` or in `global_dir`), or when running as plain
root without `SUDO_USER` or with `scope: system`, which use root's home.
Packages an earlier `sudo devex` run left in `/root` are not moved or removed.

For version checks, omit `version` to accept any installed version. Set an exact
version or range such as `^5` for a local check, or a dist-tag such as `latest`
to resolve against the configured registry.

Starting with pnpm 10.4.0, the plugin passes `--allow-build` for requested
packages unless your pnpm configuration explicitly denies them, in which case
it keeps the denial and warns that their build scripts did not run. It reads
`allowBuilds`, `ignoredBuiltDependencies`, and pnpm 12 `permissions`,
including denials for exact versions such as `esbuild@0.25.0`.

[Usage and commands](USAGE.md)
