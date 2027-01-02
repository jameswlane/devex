# DevEx APT Package Manager Plugin

[![License](https://img.shields.io/github/license/jameswlane/devex)](../../LICENSE)
[![APT](https://img.shields.io/badge/APT-Package%20Manager-e95420?logo=ubuntu)](https://wiki.debian.org/Apt)

Advanced Package Tool (APT) plugin for DevEx. Owns APT package installation, deb822 repository configuration, fingerprint-pinned GPG keyrings, APT preferences pins, debconf preseeds, ownership tracking, and single-update batching for Debian, Ubuntu, and derivative distributions.

## Features

- **Batched package installation**: Declares the `batch-install` capability in `--plugin-info` and installs multiple items in one `apt-get update` (when needed) and one `apt-get install -y`, falling back to per-item retries without re-updating if the combined transaction fails.
- **Deb822 sources and pinned keyrings**: Writes `/etc/apt/sources.list.d/<name>.sources` (`Types: deb`, `URIs`, `Suites`, `Components`, `Architectures`, `Signed-By`), resolving `{codename}` in `suites` from `/etc/os-release` (`UBUNTU_CODENAME` first, falling back to `VERSION_CODENAME`), binary keyrings to `/etc/apt/keyrings/<name>.gpg` (`0644`) verified against a required 40-hex-char primary OpenPGP fingerprint, and optional `/etc/apt/preferences.d/<name>.pref` pins.
- **Pre-existing source and keyring protection**: Scans `/etc/apt/sources.list` and `/etc/apt/sources.list.d/*.{list,sources}` before writing, skips unmanaged repositories for the same URI, verifies pre-existing unmanaged keyrings against `key_fingerprint` before trusting them, and rejects duplicate DevEx-owned URI+suite entries under different `name`s.
- **Expired key renewal**: When `install`, `add-repository`, or `upgrade` encounters an unmodified DevEx-owned keyring matching `key_fingerprint` whose primary key or all signing subkeys have expired, it downloads `key_url` again, verifies `key_fingerprint`, and replaces the file only if the check passes. A failed download or fingerprint mismatch returns an error and leaves the old file in place. If the downloaded key is expired too, it warns and keeps the old file. Unowned or modified keyrings are never replaced this way, and `--offline` skips renewal.
- **Keys without an address**: A source takes its key from `key_url`, or from the configuration itself: inline as `key_data`, or from a file as `key_file`. `key_fingerprint` is required and checked for all three, and a private key is refused. When such a key changes, `install`, `add-repository` or `upgrade` replaces an unmodified DevEx-owned keyring, also with `--offline`. See [Keys in the configuration](USAGE.md#keys-in-the-configuration).
- **Accurate dry run**: A dry run and `describe` decide like the real command and list only the keyrings, sources and pins it would create, update, remove or skip. They download and write nothing.
- **Debconf preseeding**: Applies item `debconf` lines through `debconf-set-selections` before installing packages.
- **Ownership-aware cleanup**: Tracks files created by DevEx (per item ID and SHA-256 content hash, serialized with an exclusive `flock` on `ownership.json.lock`) under the user data directory; preserves user-modified files (`skipped`/`modified`), rejects conflicting multi-owner definitions under the same `name`, and on `uninstall`/`remove-repository` deletes only unchanged DevEx-owned files once no other tracked item owns them (and for keyrings, once no remaining source file references them).

## Supported Operations

- `install` — Apply sources, keys, pins, and debconf preseeds; refresh package lists at most once (ignoring `skip_update` if that call created or updated a source/key/pin, or forcing a refresh when a DevEx source has no package index yet); verify through `apt-get indextargets` that every DevEx-configured source has its Release file and every package index it publishes for each suite and component; batch-install missing packages with per-item retry fallback. In a dry run, when local package lists are populated, neither the item nor plugin settings add APT sources, and no pre-install hooks run, it also checks with `apt-get --simulate install` that the packages exist in the lists.
- `uninstall` — Remove packages and clean up unshared, unchanged DevEx-owned source, pin, and keyring files (retaining keyrings if `.sources` removal fails or another source references them).
- `is-installed` — Check installed status of items via `dpkg-query`.
- `add-repository` — Validate item sources and debconf lines, apply structured deb822 `sources` from items and plugin settings (or accept zero sources), apply the list freshness rule once (ignoring `skip_update` when it wrote a source/key/pin), verify package indexes for configured DevEx sources through `apt-get indextargets`, and report explicit list status (`{"lists":"refreshed"|"fresh"|"skipped"|"failed"}`) in result data.
- `remove-repository` — Remove unshared, unchanged DevEx-owned sources, pins, and unreferenced keyrings for items.
- `validate-repository` — Validate structured `sources` definitions and APT configuration.
- `upgrade` — Receives the full catalog item (including `sources`) from `devex upgrade`, renews expired DevEx-owned keys, applies changed `key_data` and `key_file` keys, refreshes package lists, and upgrades packages; if one item's key cannot be renewed, that item fails and the others still upgrade.
- `info` — Runs `apt show` and returns `installed` or `not_installed` for each item. APT also shows a package that is only available, which counts as `not_installed`. A package it cannot show is `not_installed` or, when it is installed, `failed`, and the command exits non-zero after showing the rest.
- `update`, `search`, `list`, `clean`, `autoremove`, `describe`, `schema`.

With `--offline`, `install`, `add-repository`, `upgrade`, and `remove-repository` skip `apt-get update` and key renewal. `install` then fails an item whose configured source has no local package index, so the package never comes from another repository. `update` and `validate-repository` fail with `<command> needs the network; run it without --offline`; a dry run of `update` still plans.

Stopping the plugin with `Ctrl+C` or a stop signal ends `apt-get` in both interactive and unattended runs, and the package is reported as failed. If `dpkg` was already running a package script, the package can be left half-configured; run `sudo dpkg --configure -a` to finish it.

## Configuration

This plugin owns both its `item` schema (used under `apt:` in catalog YAML) and its `settings` schema (used under `plugins.package-manager-apt` in `~/.config/devex/config/plugins.yaml`). Read the JSON Schema with:

```bash
devex plugin schema package-manager-apt
# or directly from the binary:
./devex-plugin-package-manager-apt --schema
```

### Catalog `apt:` section (`item` schema)

```yaml
install:
  - provider: apt
    platforms: [debian, ubuntu]
    official: true
    apt:
      packages: [docker-ce, docker-ce-cli, containerd.io, docker-buildx-plugin, docker-compose-plugin]
      sources:
        - name: docker
          uri: https://download.docker.com/linux/ubuntu
          suites: ["{codename}"] # resolved from /etc/os-release (UBUNTU_CODENAME, else VERSION_CODENAME)
          components: [stable]
          # arch: [amd64, arm64] # optional; defaults to host dpkg architecture
          key_url: https://download.docker.com/linux/ubuntu/gpg
          key_fingerprint: 9DC858229FC7DD38854AE2D88D81803C0EBFCD88
          # pin: { origin: download.docker.com, priority: 1000 } # optional /etc/apt/preferences.d/<name>.pref
      debconf:
        - "cursor cursor/add-cursor-repo boolean false"
```

### Plugin settings (`settings` schema)

Settings live under `plugins.package-manager-apt` in `~/.config/devex/config/plugins.yaml`:

```yaml
plugins:
  package-manager-apt:
    lists_max_age: 15m # duration string ("0" always refreshes)
    get_options:
      - "-o"
      - "Acquire::ForceIPv4=true"
    sources:
      - name: internal-mirror
        uri: https://apt.example.com/debian
        suites: [bookworm]
        components: [main]
        key_url: https://apt.example.com/key.gpg
        key_fingerprint: 0123456789ABCDEF0123456789ABCDEF01234567
    fix_broken: true
    autoremove: true
```

`sources[*].uri` is annotated `x-devex-source: repository` and `sources[*].key_url` is annotated `x-devex-source: key` in both the `item` and `settings` schemas, so DevEx lists a configuration's trusted repositories and signing keys, and checks them against organization `sources` policy, without knowing APT fields. `key_data` is annotated `x-devex-secret`, so DevEx never shows it, in case someone pastes a private key. Under a policy with source rules, a blocked repository or key refuses the install.

## Testing

```bash
ginkgo run ./...
golangci-lint run ./...
```

## Platform Support

- **Debian**: 12+
- **Ubuntu**: 22.04+, 24.04+
- **Derivatives**: Linux Mint, Pop!_OS, Elementary OS

## License

Licensed under the [Apache-2.0 License](../../LICENSE).

## DevEx package queries

Read-only package queries include `repository-status`, `security-updates`, `package-info`, `dependents`. A query fails, with APT's own message, when one of its commands fails. If `repository-status` finds a problem with the source but can't check for updates, or the other way round, the failed result still holds what it found. The separate `autoremove` command runs system orphan cleanup only when requested. Inventory uses the version from a single-package `is-installed` result.

`repository-status` looks at the sources of the installed version and accepts official Debian/Ubuntu repositories as well as any `sources` declared on the item or in APT settings (matching host and path). A package from an undeclared PPA or third-party repository is reported even when Debian or Ubuntu also has a version of it.

Update checks match the whole package name, so `bc` does not match `libc6`. For a `name=version` request, `is-installed` looks up the name and requires that exact version, as `apt-get install` does; for `name/release` it checks the name only. APT does not accept `name>=version`.
