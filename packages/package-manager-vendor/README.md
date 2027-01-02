# Vendor Downloads for DevEx

Install macOS (`.dmg`, `.pkg`) and Windows (`.exe`, `.msi`) applications from
the vendor's own HTTPS download on `amd64` and `arm64`. DevEx uses this plugin
only for applications whose entry names `provider: vendor`. Setup never picks
it as a default. In the shipped catalog, Docker uses it for Docker Desktop on
macOS and Windows, and Google Chrome, Tailscale, LM Studio, Ollama, and Orca
default to it on Windows (with `--channel winget` kept as an opt-in channel;
existing winget installs keep the `winget` channel).

Before running anything, DevEx runs two checks:

1. The vendor's checksum or detached signature, when the entry sets
   `verification`.
2. Who signed the download. This check always runs: the Apple Team ID and
   Apple's notarization on macOS, or the Authenticode certificate organization
   on Windows.

If either check fails, DevEx installs nothing, removes the temporary download,
and writes nothing to the artifact cache. Only when both checks pass and a
configured `sha256` or a SHA256 `checksum_url` succeeded does DevEx cache that
verified copy; later runs still fetch `checksum_url`, check the private copy of
the cached file again (including the code signature and notarization), and
download again when `--no-cache` is set.

## Operations

| Command | What it does |
| --- | --- |
| `install`, `ensure-installed` | Download the file over HTTPS, check it, and install it. Leave an already-installed application alone. |
| `is-installed` | Check whether each application is installed and report its version. |
| `upgrade` | Upgrade only applications this plugin installed, and only when the download is newer. |
| `uninstall` | Remove a `.dmg` app on macOS or run the quiet uninstaller on Windows. |
| `update`, `list`, `search` | Not supported. There is no package index. |

## Application examples

### macOS

```yaml
name: Example App
description: Example desktop application
category: Utilities
role: desktop-apps
install:
  - provider: vendor
    platforms: [macos]
    vendor:
      url: https://downloads.example.com/mac/Example.dmg
      publisher: ABCDE12345
      app: Example.app
      verification:
        policy: required
        checksum_url: https://downloads.example.com/mac/SHA256SUMS
```

For a `.pkg` installer, set `pkg_id` instead of `app`.

### Windows

```yaml
name: Example App
description: Example desktop application
category: Utilities
role: desktop-apps
install:
  - provider: vendor
    platforms: [windows]
    scope: system
    vendor:
      url: https://downloads.example.com/win/ExampleSetup.exe
      publisher: Example Inc
      product: Example App
      install_args: [install, --quiet]
      uninstall_args: [uninstall, --quiet]
      verification:
        policy: required
        checksum_url: https://downloads.example.com/win/SHA256SUMS
```

For an `.msi` installer, DevEx runs `msiexec /i <file> /qn /norestart` plus any
`install_args`.

## Fields

Put `scope` and `self_updating` on the install option. Put all other fields
inside the `vendor:` section.

| Field | Required | What it sets |
| --- | --- | --- |
| `url` | Yes | HTTPS address of the vendor's `.dmg`, `.pkg`, `.exe`, or `.msi` file. Redirects must stay on HTTPS (up to 10 redirects). Private network addresses are refused. |
| `format` | No (Windows) | Installer type (`exe` or `msi`) for a Windows download URL whose path has no file extension (for example `https://lmstudio.ai/download/latest/win32/x64`). Refused when the URL already names a `.dmg`, `.pkg`, `.exe`, or `.msi` file. |
| `publisher` | Yes | Expected signer. On macOS, a 10-character Apple Team ID (uppercase letters and digits). On Windows, the exact organization (`O=`) in the Authenticode certificate. |
| `app` | macOS `.dmg` | Application bundle name in `/Applications`, such as `Example.app`. |
| `pkg_id` | macOS `.pkg` | Receipt ID the `.pkg` leaves, as `pkgutil --pkgs` lists it. |
| `account_file` | macOS `.pkg` | Set it for a `.pkg` that sets itself up for the account on the Mac's own screen, such as Homebrew's: the property list, directly in `/var/tmp`, in which an administrator can name another account. DevEx stops before the download if that file exists, and right before it runs the installer if that file exists or the account on the screen isn't the one that runs DevEx. It then names the account that runs DevEx in that file until the installer ends, so the package can't choose another one. |
| `account_key` | With `account_file` | Key in that property list that holds the account's name. |
| `product` | Windows | Application name (or Uninstall registry key name) in Windows **Installed apps**. |
| `install_args` | No (Windows) | Arguments passed to the vendor's `.exe` installer, or added to `msiexec /i <file> /qn /norestart` for an `.msi`. Quotation marks, line breaks, license-accepting arguments, and spaces for an `.msi` are refused. |
| `upgrade_args` | No (Windows) | Arguments used instead of `install_args` when the installer replaces an older version. Use it to leave out choices that only the first install makes. |
| `uninstall_args` | No (Windows) | Arguments that make an `.exe` uninstaller run without a window, replacing the arguments Windows recorded. For an `.msi`, added to `msiexec /x <key> /qn /norestart`. Quotation marks, line breaks, license-accepting arguments, and spaces for an `.msi` are refused. |
| `chromium_uninstaller` | No (Windows) | Set to `true` for Chromium `setup.exe` uninstallers so signed uninstaller exit codes `19` (removed) and `29` (restart required) succeed. Has no effect on installs or MSI packages. |
| `verification` | No | Checksum or detached signature settings (`policy`, `sha256`, `checksum_url`, `signature_url`, `public_key`, `fingerprint`) checked alongside the code signature. |
| `scope` | No | `user` (default) or `system`, set on the install option. Controls whether the install or removal asks for administrator rights. |
| `self_updating` | No | Set to `true` on the install option for applications that manage their own updates (such as Google Chrome, LM Studio, Ollama, and Orca on Windows) so `devex upgrade` skips them. |

## Finding `publisher`

On macOS for a `.dmg` app, mount the image or check an installed copy:

```sh
codesign -dv --verbose=2 App.app
```

Copy the 10-character `TeamIdentifier=` value.

On macOS for a `.pkg` file:

```sh
pkgutil --check-signature file.pkg
```

Copy the 10-character ID in parentheses on the `1. Developer ID Installer:` line.

On Windows for an `.exe` or `.msi` file, run in PowerShell:

```powershell
(Get-AuthenticodeSignature .\Setup.exe).SignerCertificate.Subject
```

Copy the `O=` (organization) value from the subject line.

## Administrator rights and licenses

- **No administrator rights when not needed.**
  - On macOS, a `.dmg` installs without administrator rights when your account
    can write to `/Applications` (and owns any existing copy of `app`). When
    your account cannot write there, or when `scope: system` is set, DevEx asks
    for administrator rights once. A `.pkg` always runs Apple's `installer` for
    all users with administrator rights. Under `sudo`, DevEx runs as the
    invoking user, unless `scope: system` is set, so you own the app and can
    update it; only steps that need an administrator ask. macOS can't ask over
    ssh, so DevEx stops there before the download: run the command in Terminal
    on the Mac itself, or use `sudo` with `scope: system`. An unattended run
    downloads and verifies the installer first without probing `sudo`, then
    needs passwordless `sudo` when elevation runs and fails without changing
    anything if `sudo` requires a password. With `sudo` and `scope: system`, an app that DevEx installed without `sudo`
    counts as installed by hand, so an upgrade skips it. An app that an administrator puts in place belongs to
    `root:admin`, or to the owner of the copy it replaces. If macOS reports
    `Operation not permitted`, allow your terminal in **System Settings >
    Privacy & Security > App Management** and run the command again.
  - On Windows, the default `scope: user` installs for your account without a
    prompt, and refuses to run from an administrator terminal. With
    `scope: system`, an administrator terminal runs without a prompt, an
    interactive regular terminal opens one Windows UAC prompt for that
    installer only (showing the program and its signer, which for an `.msi` is
    Windows Installer itself), and an unattended
    regular terminal stops before downloading and asks you to run in a terminal
    opened with **Run as administrator**. In dry runs (`devex install --dry-run`,
    `devex upgrade --dry-run`, and `devex uninstall --dry-run`), Windows
    previews also show the installer or uninstaller switches (redacting values
    that are not plain switches) and whether Windows will prompt for
    administrator rights. If an app is installed in the other
    scope, match `scope` to it. If it is installed for both your account and
    all users, remove one in **Settings > Apps > Installed apps**.
- **License terms are never accepted.** DevEx refuses arguments such as
  `--accept-license`, `/AcceptEula`, or `ACCEPT_EULA=1` in `install_args`,
  `upgrade_args` and `uninstall_args`. On macOS, `hdiutil` runs with no input, so a `.dmg` that
  asks you to accept a license stops instead of being accepted. DevEx can't see
  what an installer does with other arguments. Before you add an entry, check in
  the vendor's documentation that its quiet install accepts no terms and doesn't
  start the app.
- **File protection during checks.** DevEx stops when the download changed after
  its checksum passed. On macOS, it verifies the signature again on the staged
  copy before moving it into `/Applications`, keeping the old app until the new
  one is ready, and installs a `.pkg` from a copy that only an administrator can
  change. If you stop DevEx while it copies an app with administrator rights,
  macOS can still finish that copy. Stopping DevEx doesn't stop Apple's
  `installer` either, so a `.pkg` can still be installed after Ctrl-C. On Windows, DevEx locks the downloaded file from before the signature
  check until the installer exits so another program cannot change it. If you
  stop DevEx while an installer with administrator rights runs, the installer can
  stop halfway (Ctrl-C reaches some installers, Docker Desktop's among them) or go
  on without DevEx. The lock ends, and DevEx leaves the download in place and
  names its folder. When a half-done app isn't in **Installed apps** yet,
  run the install again. When it is, repair or remove it there first. An
  uninstaller that gets administrator rights is locked from its signature check
  until it starts.

## Upgrade and uninstall

### Upgrade

- Applications whose catalog option sets `self_updating: true` (such as Google
  Chrome, LM Studio, Ollama, and Orca on Windows) manage their own updates and
  are skipped by `devex upgrade` before this plugin runs.
- DevEx upgrades only applications that this plugin installed. An application
  installed through Homebrew, winget, or by hand is left alone and reported as
  `skipped`, with the reason.
- When `verification` has `sha256` or `checksum_url`, DevEx checks whether the
  checksum changed before downloading the installer. Otherwise it downloads the
  installer and compares the versions. Dry runs plan the upgrade and list the
  required checks without fetching `checksum_url` or downloading the installer.
- When the installed app is older than the version DevEx put there (for example,
  somebody copied an old one over it), DevEx installs the download again and
  names the version that it replaces.
- An entry whose `app`, `pkg_id` or `product` now names another application
  doesn't own that one, so DevEx leaves it alone.
- An installer that reports success but leaves the old version fails.
- Upgrades never go to an older version. DevEx compares dotted numeric versions
  and skips the install when the download is the same or older (for example,
  after the app updated itself). If it can't tell which version is newer, such
  as `2.5.0` and `2.5.0-beta.2`, DevEx changes nothing and reports `skipped`.
- DevEx looks at the installed app again after the download. It changes nothing
  when the app was updated, removed or installed in the meantime, or started on
  macOS. It can't look again while Windows asks for administrator rights. When an
  app updates itself during that prompt, its installer decides what happens to
  the newer version.
- On macOS, DevEx does not replace a running `.app` (quit it and run again) or
  an `.app` signed by another Apple Team ID.

### Uninstall

- DevEx removes the application you name, also when it was installed by hand.
  The plan then says that DevEx did not install it.
- On macOS, DevEx removes `.dmg` bundles from `/Applications`. It does not
  remove a running `.app` or one signed by another Apple Team ID.
- On macOS, DevEx never removes an application installed by Homebrew. It stops
  and prints `brew uninstall --cask <cask>`.
- On macOS, a `.pkg` cannot be uninstalled. macOS has no uninstaller for `.pkg`
  receipts, so DevEx stops and asks you to remove it the way its vendor
  describes.
- On Windows, DevEx removes `.msi` applications with
  `msiexec /x <key> /qn /norestart` (plus any `uninstall_args`).
- On Windows, DevEx removes `.exe` applications using the registry's quiet
  uninstall command, or the regular uninstall command with `uninstall_args`
  replacing its arguments. It refuses a recorded command that accepts license
  terms, and waits up to 30 seconds for an uninstaller that goes on in a copy of
  itself. The uninstaller must be signed by `publisher`. If it
  isn't, or if it can't run without a window, DevEx stops and asks you to remove
  the app in **Settings > Apps > Installed apps**.

## Windows exit codes and restarts

| Code | Result |
| --- | --- |
| `0` | Success. DevEx checks that the application appeared in **Installed apps** (on install) or disappeared (on uninstall). |
| `19` | Chromium `UNINSTALL_SUCCESSFUL` (only when `chromium_uninstaller: true` on a signed `.exe` uninstaller). Counts as `removed`. |
| `29` | Chromium `UNINSTALL_REQUIRES_REBOOT` (only when `chromium_uninstaller: true` on a signed `.exe` uninstaller). Counts as `removed`, prints the restart notice, and sets `{"restart_required":true}`. |
| `1641`, `3010` | Restart initiated or required. Counts as success (`installed`, `upgraded`, or `removed`), prints `Notice: Restart Windows to finish with <app>. DevEx does not restart it for you.`, and sets `{"restart_required":true}` in result data. DevEx does not restart Windows. |
| `1602` | Installer canceled. Failure. |
| `1603` | Failure. With `scope: user`, DevEx adds that the installer may only install for every user, which needs `scope: system`. |
| `1223` | Windows UAC prompt declined. Authorization denied failure; nothing changed. |
| Other nonzero codes | Failure. DevEx reports the exit code. |
