# Package identifiers and native options

Each install option's provider section separates package identifiers from native options:

```yaml
install:
  - provider: snap
    platforms: [linux]
    snap:
      packages: [nvim]
      options:
        flags: [--classic, --channel=latest/edge]
```

`packages` is an array of literal identifiers, including versions, URLs, or local
archives. `options.flags` is an array of native argument tokens. Values may use either
`--channel=latest/edge` or two tokens `[--channel, latest/edge]`. Spaces, quotes,
backslashes and shell characters inside structured values remain literal. No
shell expansion occurs on the plugin path.

Flags are checked against manager-specific allowlists. Snap accepts `--classic`,
`--devmode`, `--jailmode`, `--stable`, `--candidate`, `--beta`, `--edge`, `--channel`
and `--revision`; the last two require nonempty values. Homebrew accepts `--cask`
and `--formula`, Zypper accepts `--type` / `-t` (`package` or `pattern`), and Cargo
accepts `--locked`. Unknown options, missing values, option-shaped package identifiers,
and empty identifiers fail before plugin execution. Add options to the allowlist with
regression coverage when adding support for other native options. Docker container
configuration lives under the `docker:` provider section.

The plugin wire protocol uses `install [native-options...] [identifiers...]` with
separate argv elements. Discovery and removal use identifiers only, retaining
Homebrew's cask selector and Zypper's type selector.
