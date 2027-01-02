# Download verification

Direct downloads (`curlpipe`, `deb`, `appimage`, `rpm`, `dnf`, `yum`, and `vendor`) accept `url` and
integrity metadata (`verification`) directly in each install option's provider
section:

```yaml
install:
  - provider: curlpipe
    platforms: [linux]
    curlpipe:
      url: https://vendor.example/install.sh
      verification:
        policy: required
        sha256: <64 hexadecimal characters>
        signature_url: https://vendor.example/install.sh.asc
        public_key: /home/user/.config/devex/trusted/vendor.asc
        fingerprint: <expected signing key fingerprint>
```

`policy` accepts `optional` (the default) or `required`. Required needs at least
a SHA256 digest, a checksum file (`checksum_url`) or a detached signature URL.
Every supplied digest, checksum file and signature must verify, even with
optional policy. Missing required metadata, malformed
metadata, a mismatched digest, an untrusted signer, and an unavailable signature
fail installation. SHA256 accepts a bare hex digest or a `sha256:` prefix.
A signature requires an explicitly configured **local** public key; the verifier
does not fetch trust keys from the artifact's origin. The optional fingerprint
pins a signer within that trust key. Set both digest and signature to require both.
A signature may be ASCII armored or binary OpenPGP, either a detached signature
or a signed message (`gpg --sign`). A signed message verifies only when its signed
content is byte-for-byte the downloaded artifact.

## Checksum files

`checksum_url` is the address of a checksum the vendor publishes with the
download. DevEx fetches it at install time, so a URL that always serves the
latest release can be checked without a new `sha256` for every release:

```yaml
install:
  - provider: curlpipe
    platforms: [linux/amd64]
    curlpipe:
      url: https://github.com/jesseduffield/lazygit/releases/download/v0.66.3/lazygit_0.66.3_linux_x86_64.tar.gz
      destination: /usr/local/bin
      installed_binary: lazygit
      verification:
        policy: required
        checksum_url: https://github.com/jesseduffield/lazygit/releases/download/v0.66.3/checksums.txt
```

A checksum from the same server shows that the download is complete and is the
file the vendor lists. It does not show who made it: whoever can replace the
download can replace its checksum too. Use `signature_url` with a key you got
another way to check who made it, or `sha256` to accept only one file you have
checked before. `policy: required` accepts a checksum file, so an organization
that needs to know the maker has to ask for a signature.

DevEx reads three kinds of file:

| File | Content |
| --- | --- |
| Next to the download, such as `<url>.sha256` | One SHA256 digest, alone or followed by the file name |
| A list, such as `SHA256SUMS` or `checksums.txt` | `sha256sum` lines: a digest, then the file name (`*name` and `./name` are read too) |
| `latest-linux.yml` of electron-builder (any address whose path ends in `.yml` or `.yaml`) | The base64 SHA-512 of each file |

The entry must have exactly the name of the file in `url`: the last part of its
path, without the query. A redirect does not change that name. A digest without a
name is accepted only when it is all the file holds.

The install stops before anything is changed when:

- the file has no entry for the name, or has more than one
- the checksum is not a SHA256 digest (SHA-512 for electron-builder), or does not
  match the download
- the address, or any redirect, is not HTTPS or points to this machine or a
  private network
- the file is larger than 1 MiB, or can't be fetched
- `sha256` is also set and either one doesn't match

The checksum file is fetched before the download on every install. When it
lists a SHA256 digest and that file is already in the cache, DevEx reuses the
cached copy and checks it again instead of downloading it, unless `--no-cache`
is set (which downloads again). A SHA-512 checksum file (such as
`latest-linux.yml`) does not use the cache on its own. The checksum file can't
be fetched with `--offline`, so an item with `checksum_url` needs a connection
even when the artifact is in the cache.

`devex upgrade` fetches the checksum file again and compares it with the
checksum recorded at install. When they match, it downloads and changes nothing.
When the file lists another checksum, it installs the new release. An item that
also has a `sha256` is fixed to that file, so its upgrade follows the catalog
only.

### Vendors with and without a checksum file

The address in `url` must end in the file name that the checksum file lists.

JetBrains publishes `<url>.sha256` for each release of the Toolbox App. The
address without a version has no file name, so the configuration names a version:

```yaml
install:
  - provider: curlpipe
    platforms: [linux/amd64]
    curlpipe:
      url: https://download.jetbrains.com/toolbox/jetbrains-toolbox-3.10.2.90612.tar.gz
      destination: /opt/jetbrains-toolbox
      extract_path: jetbrains-toolbox-3.10.2.90612
      installed_binary: /opt/jetbrains-toolbox/bin/jetbrains-toolbox
      verification:
        policy: required
        checksum_url: https://download.jetbrains.com/toolbox/jetbrains-toolbox-3.10.2.90612.tar.gz.sha256
```

Zoom publishes no checksum file and no detached signature for its `.deb`. Its
latest release can be installed, but not checked:

```yaml
install:
  - provider: deb
    platforms: [debian/amd64, ubuntu/amd64]
    deb:
      packages: [zoom]
      url: https://zoom.us/client/latest/zoom_amd64.deb
```

To check it, use the address of one version with a `sha256` you made yourself.

## Built-in keys

DevEx also compiles in a few vendor release keys. When `public_key` is omitted
and `fingerprint` exactly matches a built-in key, that key is used; a configured
`public_key` always takes precedence, and any other fingerprint still needs a
local key:

| Vendor | Fingerprint | Source |
| --- | --- | --- |
| mise | `24853EC9F655CE80B48E6C3A8B81C9D17413A06D` | https://mise.jdx.dev/gpg-key.pub |

On Linux and macOS, the mise bootstrap (`devex setup` and the mise plugin's
`ensure-installed`) uses this key with `required` policy: it downloads
`https://github.com/jdx/mise/releases/latest/download/install.sh`, verifies it
against `https://github.com/jdx/mise/releases/latest/download/install.sh.sig`
from mise's latest GitHub release, and only then runs it. The verified script checks
the mise binary against the checksums it embeds, or against the release's
`SHASUMS256.txt` when it installs another version than its own.

On Windows, the shipped `mise` catalog entry (`curlpipe`) uses the same built-in
key with `required` policy: it downloads
`https://github.com/jdx/mise/releases/latest/download/install.ps1`, verifies it
against `https://github.com/jdx/mise/releases/latest/download/install.ps1.sig`
from mise's latest GitHub release, and only then runs PowerShell. The verified script
then checks the mise zip against `SHASUMS256.txt` fetched from GitHub Releases.

Each download looks up mise's latest release on its own. If a new release is published
between the two downloads, `sdk.FetchArtifact` downloads both files once more
and verifies again; if verification still fails, nothing runs.

## How plugins receive the metadata

Verification metadata travels in a request item's structured `verification`
field or as underscore keys (`verification_policy`, `sha256`, `checksum_url`,
`signature_url`, `public_key`, `signer_fingerprint`) in its `options` map.
`ArtifactVerification.Arguments()` encodes the metadata as six inline
`--key=value` flags (`--verification-policy=`, `--sha256=`, `--checksum-url=`,
`--signature-url=`, `--public-key=`, and `--signer-fingerprint=`) for callers
that build plugin args, and `sdk.VerificationFromOptions` merges the `options` keys over the
structured `verification` field. Catalog installs pass the structured
`verification` block directly; AppImage rejects these flags on
`devex plugin run` and in template args because its settings are only `cli`,
`gui`, `url`, and `enabled`. For a verified AppImage install, set the catalog
`appimage:` entry's `verification` block:

```yaml
install:
  - provider: appimage
    platforms: [linux/amd64]
    appimage:
      url: https://vendor.example/App.AppImage
      installed_binary: App.AppImage
      verification:
        policy: required
        sha256: <64 hexadecimal characters>
```

For direct unverified AppImage installs from the CLI, run
`devex plugin run package-manager-appimage install <name> --url=<url>` with
optional `--gui` or `--cli`. No shell interpolation is performed for metadata
values.

Verification happens on downloaded bytes before bash, PowerShell on Windows
(where `curlpipe` holds a read-only share lock on the temp `.ps1` file from
before verification until `powershell.exe` exits), DEB inspection/dependency
installation, or publication of an AppImage executable. Failed AppImage updates
preserve the existing binary. Optional absent metadata leaves the checks skipped,
not verified; diagnostics explicitly distinguish checksum and signature outcomes
and are written to stderr. Digest/signature checks do not replace or grant script
execution consent: the setup and unattended consent rules from #271 still apply.
APT repository downloads retain APT's own repository signature policy; these
per-artifact pins apply to direct download methods, not repository package names.

Both CLI plugin validators now use SDK registry payload verification and compare
the extracted executable with the installed bytes, without executing the plugin
to establish integrity. Archive hashes describe the archive, not the extracted
executable, so verification downloads a temporary reference payload. This needs
registry/network access and checks the current registry release; an older
installed release must be updated to match. `plugin.public-key` configures the
trusted key for plugin payload signatures (Viper flag/environment/config hierarchy
applies). The default checksum verification path remains enabled. Explicit
`--allow-insecure-plugins` retains its existing bypass behavior, but failed or
bypassed checks are never marked verified. Signature-enabled SDK downloads
reverify the payload even when an executable and matching install record exist.

## Signed RPMs and vendor installers

For a direct RPM, set `url` to an HTTPS address or put a local `.rpm` path in
`packages`. Use one file or URL per item when setting `verification`. An item
with `url` accepts at most one package name in `packages`; listing more than
one fails validation. For example:

```yaml
install:
  - provider: rpm
    platforms: [fedora]
    rpm:
      packages: [tool]
      url: https://vendor.example/tool.rpm
      verification:
        policy: required
        checksum_url: https://vendor.example/SHA256SUMS
      options:
        uninstall_command: tool
```

The `rpm`, `dnf`, and `yum` plugins copy local files or download HTTPS URLs
into a private temporary directory before elevation. HTTPS downloads are
limited to 4 GiB, enforced from `Content-Length` before reading and while
reading when `Content-Length` is unknown. Redirects must stay on HTTPS (up to
10 hops) and public addresses.

Before running `rpmkeys`, the plugins check the RPM file header magic so
manifests are never passed, and pass an absolute path so no filename is read as
an option. They run `rpmkeys --checksig -v` with `LC_ALL=C`, `HOME=/dev/null`,
`XDG_CONFIG_HOME=/dev/null`, and no `RPM_*` variables. User `~/.rpmmacros`, XDG
RPM settings, and `RPM_*` overrides are ignored; only the system RPM
configuration and system RPM keyring count.

Every direct RPM must have a signature trusted by the system RPM keyring, even
when no extra `verification` metadata is set. Digests alone do not pass, and
DevEx never imports signing keys automatically. Failed checks give three
distinct messages:

- **Missing key (`NOKEY`):** names the missing key ID or fingerprint and tells
  you to check the vendor key's fingerprint before importing it with
  `sudo rpmkeys --import <file>`.
- **Bad or untrusted signature or digest (`BAD`, `NOTTRUSTED`, missing check
  record, or nonzero `rpmkeys` exit):** warns not to install the file.
- **Unsigned file (digests only, no signature):** explains that DevEx requires
  a trusted RPM signature and tells you to obtain a signed copy from the vendor.

On `rpm`, set `options.uninstall_command` to the installed RPM package name (or
space-separated names) so `is-installed`, `uninstall`, `describe`, and
`ensure-installed` can query and remove the package even for HTTPS URLs or
after a local `.rpm` file is deleted. On `dnf` and `yum`, set `packages` to the
package name alongside `url`; `ensure-installed` checks that package name in
the RPM database first without downloading `url`.

Repository packages keep the distribution's signature policy. The `zypper`
plugin accepts repository selections only; use `rpm` for direct files on
openSUSE.

The `vendor` plugin requires an HTTPS `url` and a `publisher`. For a DMG it
checks the app inside the mounted image. For a PKG it checks the installer.
Both must be notarized by Apple and signed by the configured Apple Team ID.
For EXE and MSI installers, Windows must report a valid Authenticode signature
with the configured publisher organization.

These checks always run alongside all supplied `verification` checks. An
explicit `policy: required` still needs a checksum or OpenPGP signature.
`sdk.FetchCheckedArtifact` applies the platform check to fresh downloads
before caching and to private copies of cache hits before use.

## Artifact cache and upgrade pins

Plugins download artifacts with `sdk.FetchArtifact`, which verifies the exact
downloaded file and caches verified downloads that have a configured or
published SHA256 under `<cache>/artifacts`
(or `/var/cache/devex/artifacts` when running as root, which `sudo devex cache clear` clears without touching other files, folders, or `/var/lib/devex/artifacts`).
With `checksum_url`, `FetchArtifact` still fetches the vendor's checksum file
each time, reuses a cached file that matches its SHA256, and verifies that copy
again (including any signature). `FetchArtifact` honours
`--offline` (requires a cached artifact pinned by configured `sha256`; signature checks and
checksum files cannot be used offline, and `--offline` with `--no-cache` is an error) and `--no-cache`
(skips the cache and downloads again).

Plugins record the pin an item was installed from (`url`, `sha256`,
`signature_url` and the checksum that the file in `checksum_url` listed) with `sdk.RecordArtifactPin` under `<state>/artifacts` (or
`/var/lib/devex/artifacts` as root), read it with `sdk.InstalledArtifactPin`,
and decide upgrades with `sdk.DecideArtifactUpgrade`: an installed item whose
pin matches the catalog is skipped, one whose pin differs or was never recorded
is reinstalled, and an item that is not installed is reported as not installed.
`sdk.LatestPin` gives the pin to compare: it fetches the checksum file, not the
artifact. `sdk.InstalledPin` gives the one to record. A plugin that puts
`VerificationResult.Detail()` in its change reports the checksum to DevEx, which
keeps it in the install receipt.
How a plugin treats unpinned items and what counts as installed is up to the
plugin; see the `curlpipe`, `deb` and `appimage` READMEs. In `curlpipe`, a
`signature_url` is not a pin for an item that sets `latest: true`, because it
proves who made the newest file and not which release it is: every upgrade gets
and checks that file again.
