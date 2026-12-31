# npm package manager plugin

Choose `npm` for the `js-packages` role to install global JavaScript CLIs with
`npm install -g`. Its manifest requires the
[**Node.js** catalog entry](../../apps/cli/config/environments/programming-languages/node.js.yaml),
because `npm` ships with the Node.js runtime selected by your stack, and its
`--plugin-info` manifest declares `batch-install` so multiple npm apps install
in one call.

```yaml
stack:
  runtimes: mise
  js-packages: npm
plugins:
  package-manager-npm:
    registry: https://registry.npmjs.org
    global_dir: ~/.local
```

The plugin never escalates with `sudo`. If npm's global prefix is not writable
(for example, a distro-packaged Node.js in `/usr` when running as a normal
user), DevEx fails with an error directing you to set
`plugins.package-manager-npm.global_dir` or switch to a user-level Node.js
runtime such as `mise`.

When mise has a Node.js runtime with `npm` (its shim in `MISE_SHIMS_DIR`, under
`MISE_DATA_DIR`, or in mise's default data directory: `~/.local/share/mise` or
`%LOCALAPPDATA%\mise` on Windows), the plugin runs that `npm`, even if a
distro-packaged `npm` comes first on `PATH`. It uses the `npm` on `PATH` only
when mise has no `npm` shim, or the shim has no Node.js version for the current
directory. After a successful global change with mise's `npm`, the plugin runs
`mise reshim` to refresh the commands available on `PATH`; if it cannot refresh
shims, the npm change still succeeds and the plugin prints a warning asking you
to run `mise reshim`.

Under `sudo` on Linux or macOS, the plugin runs as the invoking user
(`SUDO_USER`) when `global_dir` is in that user's home, when `global_dir` is
unset and either that user's mise provides `npm` or their `npm prefix -g`
(such as from `~/.npmrc` or `npm_config_prefix`) is in their home, or when
`global_dir` is outside their home, their mise provides `npm`, and either root
has no `npm` on `PATH` or that user can write to the directory. It stays root
for a system-wide prefix (an unset `global_dir` whose prefix is outside the
user's home without mise, or a non-home `global_dir` that uses root's `npm`),
as plain root without `SUDO_USER`, and with `scope: system`, which use root's
home. Packages an earlier `sudo devex` run left in `/root` are not moved or
removed.

Before it installs or upgrades a package at a dist-tag or exact version, the
plugin reads the package's
`engines.node` from the registry and compares it with the `node` first on
`PATH`, which runs the package's commands. When that Node.js is too old, it
stops with an error that names both versions, instead of installing a package
that fails when it runs. Put a Node.js that satisfies the range first on
`PATH` (for example by activating mise) and retry.

For version checks, omit `version` to accept any installed version. Set an exact
version or range such as `^5` for a local check, or a dist-tag such as `latest`
to resolve against the configured registry.

[Usage and commands](USAGE.md)
