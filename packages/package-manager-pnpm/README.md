# pnpm package manager plugin

Choose `pnpm` for the `js-packages` role to install global JavaScript CLIs with
`pnpm add -g`. Its manifest requires the
[**pnpm** catalog entry](../../apps/cli/config/applications/development/pnpm.yaml),
which installs pnpm through its official standalone installer for your platform,
and the **Node.js** catalog entry, because the CLIs pnpm installs run on `node`
and standalone pnpm does not put `node` on your `PATH`. Its `--plugin-info`
manifest also declares `batch-install` so multiple pnpm apps install in one
call.

```yaml
stack:
  js-packages: pnpm
plugins:
  package-manager-pnpm:
    registry: https://registry.npmjs.org
    global_dir: ~/.local/share/pnpm
```

The plugin always runs at user level and never escalates with `sudo`.

For version checks, omit `version` to accept any installed release. Specify an
exact version or range such as `^5` for a local check, or a dist-tag such as
`latest` to compare against the configured registry.

The plugin uses `--allow-build` starting with pnpm 10.4.0. If pnpm denies a
requested package's builds, the plugin reports that its scripts were skipped.

[Usage and commands](USAGE.md)
