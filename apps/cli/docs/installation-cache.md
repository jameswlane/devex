# Installation cache

DevEx caches direct AppImage, deb, and curlpipe downloads when configuration
pins `verification.sha256`. Cache acquisition requires HTTPS and rejects
localhost and literal private IP targets, including redirects. The key includes the URL and expected SHA256.
An unpinned download is never served from the cache. Artifacts expire after 30
days.

The deb plugin also keeps the `.deb` an unpinned package was installed from,
under its own SHA256. It is used only to go back to that version when an
upgrade fails, and is dropped when the package is upgraded. After `devex cache clear`, after `devex cache cleanup` removes the download, or
when installed with `--no-cache`, a failed `dpkg` run can't be undone, and DevEx
says so.

Every hit is copied to an installation-owned temporary file and verified against
the configured checksum before use. Plugins verify that copy again. Corrupt or
missing entries are evicted and downloaded again online. Clearing the cache
during installation does not remove a copy already handed to an installer.

The TUI curlpipe content validator caches successful checks for one hour, keyed
by application, content version (URL and digest), and validator revision.
Checksum and signature verification always run; installed-state checks are not
cached because local state can change independently of an application version.

Use `devex --verbose install <app>` to see debug cache-hit logs.
`--no-cache` bypasses artifact and validation reads and writes.
`--offline` requires a warm cache and a pinned checksum for direct downloads,
and fails before downloading on a miss. The two flags cannot be combined.
Detached signature verification currently requires online access, even with a
cached payload; offline signed requests fail clearly. These flags do not make
external package managers or scripts network independent.

Flags follow the normal Viper precedence: command flags, environment
(`DEVEX_NO_CACHE`, `DEVEX_OFFLINE`), config keys `no-cache` and `offline`,
then defaults (both false).

Cache management commands cover verified downloads (`<cache>/artifacts/`, one
file per SHA256), indexed downloads, validation metadata, and performance
metrics:

```sh
devex cache stats
devex cache list --type download
devex cache list --type metadata
devex cache list --type performance
devex cache remove <key>
devex cache clear --force
devex cache cleanup --dry-run
devex cache cleanup --max-age 30d
devex cache metrics
devex cache config
```

`devex cache stats`, `list`, `remove <key>`, `cleanup`, and `clear` include
verified downloads in `<cache>/artifacts/` as type `download` with the SHA256 as
the key. `stats` and `list` also include performance metrics (type
`performance`). DevEx does not record uses of verified downloads or performance
metrics, so `list` shows `-` for `USAGE` and the time the file was stored for
`LAST USED`.

`devex cache cleanup` removes expired and least-used entries, including verified
downloads past `--max-age` (default 30 days; accepts days such as `30d` or
durations such as `720h`) or over `--max-size`. It keeps performance metrics
(`devex cache clear` removes them), and it leaves `.artifact-*` files less than
an hour old, because a download may still be writing them. Both still count
toward `--max-size`. `devex cache cleanup --dry-run` lists the exact entries a
cleanup would remove (`KEY`, `TYPE`, `SIZE`, `CREATED`, and `REASON`: `expired`,
`over max age`, or `over max size`). `devex cache metrics [application]` lists
recorded installations newest first up to `--limit` (default `20`) with columns
`APPLICATION`, `DURATION`, `SUCCESS`, and `TIMESTAMP`; without an application
name, it lists every application. `devex cache config` shows the cache
directories (including `<cache>/artifacts/` and, outside Windows,
`/var/cache/devex/artifacts`) and the size and age limits.

`devex cache clear` empties the cache and keeps the artifact pins under
`<state>/artifacts/`, which `devex upgrade` uses to decide what to reinstall.
Downloads that system-wide (root) installs keep in `/var/cache/devex/artifacts`
are included only with `sudo`: `sudo devex cache stats`, `sudo devex cache
list`, `sudo devex cache remove`, `sudo devex cache cleanup`, and `sudo devex
cache clear`. `sudo devex cache cleanup` and `sudo devex cache clear` delete
only DevEx's artifact files there (named by SHA256, plus `.artifact-*`
leftovers); other files, folders, and the pins in `/var/lib/devex/artifacts`
stay. Without `sudo`, `stats`, `list`, and `clear` leave that directory alone
and print the command to run if there may be downloads in it.

To reproduce reuse, configure a direct-download application with a fixed release
URL and its publisher-provided SHA256, then use already installed compatible
plugins:

```sh
devex cache clear --force
devex --verbose install <app>           # downloads and verifies
devex --verbose --offline install <app> # verified cache hit
devex --no-cache install <app>          # downloads without using the cache
devex cache clear --force
devex --offline install <app>           # explicit offline cache-miss error
```

An already-installed application can be skipped before acquisition; use an
application whose installation is actually needed when exercising this example.
Offline controls acquisition only; the installer may still execute a script or
package tool which itself needs network access.

The CLI-to-plugin artifact handoff requires updated AppImage, curlpipe, and deb
plugins. Release the SDK and those plugins before releasing this CLI.
