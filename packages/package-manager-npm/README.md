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
by the current user (for example, a distro-packaged Node.js in `/usr`), DevEx
fails with an error directing you to set `plugins.package-manager-npm.global_dir`
or switch to a user-level Node.js runtime such as `mise`.

[Usage and commands](USAGE.md)
