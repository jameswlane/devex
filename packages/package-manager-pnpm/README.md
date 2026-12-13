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

[Usage and commands](USAGE.md)
