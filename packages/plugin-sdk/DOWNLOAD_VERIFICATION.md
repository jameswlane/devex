# Download verification

Direct downloads (`curlpipe`, `deb`, and `appimage`) accept `url` and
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
a SHA256 digest or a detached signature URL. Every supplied digest and signature
must verify, even with optional policy. Missing required metadata, malformed
metadata, a mismatched digest, an untrusted signer, and an unavailable signature
fail installation. SHA256 accepts a bare hex digest or a `sha256:` prefix.
A signature requires an explicitly configured **local** public key; the verifier
does not fetch trust keys from the artifact's origin. The optional fingerprint
pins a signer within that trust key. Set both digest and signature to require both.
A signature may be ASCII armored or binary OpenPGP, either a detached signature
or a signed message (`gpg --sign`). A signed message verifies only when its signed
content is byte-for-byte the downloaded artifact.

DevEx also compiles in a few vendor release keys. When `public_key` is omitted
and `fingerprint` exactly matches a built-in key, that key is used; a configured
`public_key` always takes precedence, and any other fingerprint still needs a
local key. Built-in keys:

| Vendor | Fingerprint | Source |
| --- | --- | --- |
| mise | `24853EC9F655CE80B48E6C3A8B81C9D17413A06D` | https://mise.jdx.dev/gpg-key.pub |

The mise bootstrap (`devex setup` and the mise plugin's `ensure-installed`) uses
this key with `required` policy: it downloads `https://mise.run`, verifies it
against the release's `install.sh.sig`, and only then runs it. The verified
script checks the mise binary against the checksums it embeds. If mise.run and
the latest GitHub release briefly disagree during a mise release, the bootstrap
fails closed; retry a few minutes later.

Verification metadata travels in a request item's structured `verification`
field or as underscore keys (`verification_policy`, `sha256`, `signature_url`,
`public_key`, `signer_fingerprint`) in its `options` map.
`ArtifactVerification.Arguments()` encodes the metadata as five inline
`--key=value` flags (`--verification-policy=`, `--sha256=`, `--signature-url=`,
`--public-key=`, and `--signer-fingerprint=`) for callers that build plugin
args, and `sdk.VerificationFromOptions` merges the `options` keys over the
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

Verification happens on downloaded bytes before bash, DEB inspection/dependency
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

Other platform-specific direct download managers (RPM, DMG, PKG, Windows
installers) are deferred; this change does not introduce their metadata contracts.

## Artifact cache and upgrade pins

Plugins download artifacts with `sdk.FetchArtifact`, which verifies the exact
downloaded file and caches SHA256-pinned artifacts under `<cache>/artifacts`
(or `/var/cache/devex/artifacts` when running as root). `FetchArtifact` honours
`--offline` (requires a cached SHA256-pinned artifact; signature checks cannot
run offline, and `--offline` with `--no-cache` is an error) and `--no-cache`
(skips the cache).

Plugins record the pin an item was installed from (`url`, `sha256`, and
`signature_url`) with `sdk.RecordArtifactPin` under `<state>/artifacts` (or
`/var/lib/devex/artifacts` as root), read it with `sdk.InstalledArtifactPin`,
remove it with `sdk.ForgetArtifactPin`, and decide upgrades with
`sdk.DecideArtifactUpgrade`.

On `devex upgrade`, a pinned item (with `sha256` or `signature_url`) reinstalls
when the catalog's `url`, `sha256`, or `signature_url` differs from the recorded
pin, skips when they match, and reinstalls once when an installed item has no
recorded pin (installed before pins existed or by hand). Unpinned items
reinstall on every upgrade (for `curlpipe`, re-running the vendor install
script). Organization `sources` policy is checked against the new URL.
