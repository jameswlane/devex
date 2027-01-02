# DevEx CLI Testing Guide

Run tests from `apps/cli`. mise provides Go, Task, the Ginkgo CLI and the other tools at the versions in `.mise.toml` at the repository root:

```bash
mise install
```

`git` and `unzip` must also be on your `PATH`. DevEx checks for them before a command that needs them, so without them the specs that run the CLI fail with `missing dependency`. A minimal Debian install has no `unzip`:

```bash
sudo apt-get install git unzip
```

## Unit tests

```bash
task test
```

This runs the Ginkgo unit test suites recursively. Use `task test:short` to skip tests labeled `slow`, or `task test:coverage` to generate `coverage.out` and `coverage.html`.

## End-to-end tests

The Ginkgo v2 end-to-end suite lives in `test/e2e`. It exercises the real CLI in a disposable Ubuntu, Debian, Fedora, CentOS Stream, openSUSE or Arch Linux container with an empty home directory, including setup, plugin downloads and registry checksums, desktop-specific plugin selection, and optional package installation and removal. The suite refuses to run outside its sandbox because it changes `$HOME` and destructive specs use sudo.

### Run with Docker

```bash
task e2e:docker DISTRO=ubuntu-24.04
task e2e:docker DISTRO=ubuntu-26.04
task e2e:docker DISTRO=debian-12
task e2e:docker DISTRO=debian-13
task e2e:docker DISTRO=fedora-44
task e2e:docker DISTRO=fedora-45
task e2e:docker DISTRO=centos-stream-9
task e2e:docker DISTRO=centos-stream-10
task e2e:docker DISTRO=opensuse-tumbleweed
task e2e:docker DISTRO=opensuse-leap-16.0
task e2e:docker DISTRO=opensuse-leap-16.1
task e2e:docker DISTRO=arch
```

The runner builds the CLI and test binary, creates the sandbox, and executes the suite with verbose Ginkgo output and a JUnit report. CI enables destructive specs because every container is throwaway; local runs skip them unless explicitly enabled.

### Run with Podman

Podman is supported for local runs. Install Podman and, on macOS or Windows, start its virtual machine. The runner prefers Docker when both are installed, so select Podman explicitly:

```bash
CONTAINER_ENGINE=podman task e2e:docker DISTRO=ubuntu-24.04
```

CI uses Docker on `ubuntu-latest`.

### Test a released CLI

Set `E2E_DEVEX_BINARY` to the absolute path of a Linux `devex` binary from a GitHub release (same architecture as the host):

```bash
E2E_DEVEX_BINARY=/absolute/path/to/devex task e2e:docker DISTRO=ubuntu-24.04
```

The runner copies that binary into the container instead of using a source build. The reusable CI workflow automates this path when given `cli_version`: it downloads `devex_<version>_linux_amd64.tar.gz` and `devex_checksums.txt` from that tag's GitHub release, verifies the archive checksum, and tests the extracted binary.

### Configuration

`scripts/e2e-docker.sh` reads `DISTRO`, `CONTAINER_ENGINE` (`docker` or `podman`), `E2E_DEVEX_BINARY` and `E2E_DRY_RUN=1` (print the engine commands without running them), and passes the `DEVEX_E2E_DESKTOP`, `DEVEX_E2E_DESTRUCTIVE`, `DEVEX_E2E_DOCKER` and `DEVEX_E2E_REGISTRY_URL` settings through to the suite.

The suite itself reads:

| Variable | Default | Purpose |
| --- | --- | --- |
| `DEVEX_E2E_SANDBOX` | none | Must be `1` inside the sandbox; the suite fails fast without it. |
| `DEVEX_E2E_BINARY` | `devex` on `PATH` | Path to the CLI binary under test inside the sandbox. The container images install it at `/usr/local/bin/devex`. |
| `DEVEX_E2E_REGISTRY_URL` | `https://registry.devex.sh` | Registry used for plugin downloads and expected latest-version checksums. |
| `DEVEX_E2E_DESKTOP` | `none` | `gnome`, `kde`, or `none`; controls `XDG_CURRENT_DESKTOP` and expected desktop plugins. The CLI also detects running `gnome-session`/`kded` processes, so the suite stops early if a different desktop session is running. |
| `DEVEX_E2E_DESTRUCTIVE` | disabled | Set to `1` to allow specs that install and uninstall packages with sudo. |
| `DEVEX_E2E_DOCKER` | disabled | Set to `1` with destructive specs to enable the privileged Debian Docker lifecycle. |
| `DEVEX_E2E_TESTDATA` | `/opt/devex-e2e/testdata` | Root directory for configuration fixtures staged into the container image. |
| `DEVEX_E2E_ARTIFACTS` | `/artifacts` if writable, otherwise a temporary directory | Destination for test logs and copies of DevEx config, data, and state directories. |

For example, to enable destructive specs locally:

```bash
DEVEX_E2E_DESTRUCTIVE=1 task e2e:docker DISTRO=debian-12
```

The Docker catalog lifecycle also needs a nested daemon. Enable it explicitly in
a disposable Debian sandbox; the runner adds `--privileged` when both flags are set:

```bash
DEVEX_E2E_DESTRUCTIVE=1 DEVEX_E2E_DOCKER=1 task e2e:docker DISTRO=debian-12 -- --ginkgo.focus='Docker catalog'
```

This stages the real Docker catalog YAML, installs the official engine packages,
checks `docker version` in a fresh docker-group session, and verifies uninstall
preserves `/var/lib/docker`. It uses a vfs daemon because the sandbox has no systemd.

### Configuration round trip

The base round-trip spec (`test/e2e/roundtrip_test.go`) proves that DevEx applies a real configuration to the system by checking native packages, files, permissions, shell initialization, Git settings, and cleanup directly. It runs four passes: `devex install` and `devex setup`, each as the unprivileged test user and under `sudo`.

The `roundtrip` label covers this spec, the two described below, and the uninstall and sudo round trips (`roundtrip_uninstall_test.go`, `roundtrip_sudo_test.go`). Run them all in a disposable container:

```bash
DEVEX_E2E_DESTRUCTIVE=1 task e2e:docker DISTRO=ubuntu-24.04 -- --ginkgo.label-filter=roundtrip
```

A passing run can include `[known]` lines. Each one names a check that failed because of an open bug, with the issue number. The check must fail in exactly the way that bug makes it fail; any other failure fails the suite. If a known bug stops the real run, the steps after it are skipped.

When you fix one of these bugs, its check passes and the suite fails until you remove the bug's entry from `knownIssue` in `test/e2e/roundtrip_test.go`.

#### Changed configuration round trip

`test/e2e/roundtrip_change_test.go` (`Changed configuration round trip`) runs four passes (`install` and `setup`, each as the test user and under `sudo`) using the fixtures in `test/e2e/testdata/configs/roundtrip-change/{v1,v2}`. It installs version 1, edits config files and `.bashrc` as the user, switches to version 2, and checks every dry run against what the machine and `devex status` show afterwards. On `setup`, it also verifies that switching an app's channel is refused without changing anything until the app is uninstalled. Each pass finishes with a repeat run, `devex upgrade` (keeping pinned versions and matching the dry run), uninstall (preserving user-edited files and restoring backups), and `devex undo`.

It skips unless `DEVEX_E2E_DESTRUCTIVE=1` and runs in every distro supported by the container runner:

```bash
DEVEX_E2E_DESTRUCTIVE=1 task e2e:docker DISTRO=ubuntu-24.04 -- --ginkgo.focus='Changed configuration round trip'
```

#### Multi-provider round trip

`test/e2e/roundtrip_providers_test.go` (`Multi-provider round trip`) runs two passes (with and without `sudo`) against `test/e2e/testdata/configs/roundtrip-providers/`, where apps come from several installers that depend on each other: native packages (`apt` or `dnf`), `.deb` on Ubuntu, `mise` (bootstrapped via `curlpipe`), `npm`, `pip`, `curlpipe`, and AppImage. It checks the dry run, installed binary paths and versions in a login shell, dependency order, `devex status`, and a repeat run that changes no packages or provider files. Without `sudo`, it also checks failure handling with `fail.yaml` (a wrong AppImage checksum, a missing `npm` version, and a blocked dependent while independent apps still finish) and removal, including refusing to remove `Node.js` while another app still needs it.

It skips unless `DEVEX_E2E_DESTRUCTIVE=1` and runs only on `ubuntu-24.04` and `fedora-44` on `linux/amd64` because package versions and release artifacts are pinned; it skips on other distros and architectures:

```bash
DEVEX_E2E_DESTRUCTIVE=1 task e2e:docker DISTRO=ubuntu-24.04 -- --ginkgo.focus='Multi-provider round trip'
```

### Add a package-manager suite

Add one entry to the package-manager table with `method`, `distros`, `fixture`, `package`, `verifyInstalled`, and `verifyRemoved` fields. Put its configuration in `test/e2e/testdata/configs/`; the runner stages that directory in the image at `/opt/devex-e2e/testdata/configs/`, and specs can locate it through `DEVEX_E2E_TESTDATA`.

Label destructive lifecycle specs with `destructive` and `pm:<method>`, and skip them unless `DEVEX_E2E_DESTRUCTIVE=1`. Each lifecycle should use a fresh isolated home, install and remove the real package through the CLI, verify the package-manager plugin and its registry checksum, confirm `devex list installed` records the app, and check that a repeated install does not download the plugin again. Keep distro images minimal: dependencies required by the CLI belong in the Dockerfile, but the package under test must not be pre-installed.

### Artifacts

Local runs write JUnit XML, logs, and captured CLI state under `artifacts/e2e/` in `apps/cli`. CI runs the full suite in all distribution/desktop matrix jobs with destructive specs enabled, uploads that directory even after failures, and includes each job's JUnit test, failure, error, skip, and pending counts in the job summary.

## Trial container suite (`devex try`)

`test/e2e-try` runs on real engines. It uses every local Docker and Podman engine that works, and skips when there is none. The `e2e` build tag keeps it out of `task test`.

```bash
cd apps/cli
go build -o /tmp/devex ./cmd
DEVEX_E2E_BINARY=/tmp/devex go test -tags e2e -timeout 20m ./test/e2e-try
```

| Label | What it checks |
| --- | --- |
| `engine` | `internal/trybox` alone: isolation against planted keys, proxy passwords and hostile engine settings, `--keep`, leftovers, and a kill or cancel at every stage. |
| `command` | The `devex` binary: no container stays after Ctrl+C, a stop signal, a closed terminal or `kill -9`. |
| `command` and `system` | `testdata/trial.yaml`, with one step of every kind. Each step must end up as worked, failed or not tried, and a hook in the container looks for anything of the host. |
| `command` and `vendor` | The real Tailscale script, which skips its service and still exits `0`, is never counted as worked. |

The `command` specs skip without `DEVEX_E2E_BINARY`. Set `DEVEX_E2E_ENGINES="docker podman"` to fail instead of skip when one of them is missing, and `DEVEX_E2E_IMAGE=debian:12` to fail when `devex try` picks another image.

By default the container downloads released plugins, as it does on daily and manual CI runs. Pull requests and pushes to `main` build the plugins once and share them with all jobs. To run that way locally from `apps/cli`:

```bash
plugins=$(mktemp -d)
for plugin in package-manager-{apt,curlpipe,dnf,pacman,zypper} tool-git; do
  CGO_ENABLED=0 go build -C "../../packages/$plugin" -trimpath -o "$plugins/devex-plugin-$plugin" .
done
DEVEX_E2E_PLUGINS="$plugins" DEVEX_E2E_BINARY=/tmp/devex go test -tags e2e -timeout 20m ./test/e2e-try
```

With `DEVEX_E2E_PLUGINS` set, the suite seeds the provider index from `packages/*/metadata.yaml` and makes the binaries available in the temporary profile. `devex try` copies only the plugins the plan uses. The registry is unreachable in this mode so a missing plugin fails the trial.

In CI, `.github/workflows/try-e2e.yml` (`Container trial`) runs the `system` spec once for every image in `internal/trybox/images.go`, with Docker and with Podman, and the other specs in one more job. `devex try` picks the image that matches the computer, so each job first replaces the runner's `/etc/os-release` with the one of the image. `test/e2e-native` checks the message and the exit code on macOS and Windows.

## Native macOS and Windows suite

`test/e2e-native/native_test.go` applies one configuration (`test/e2e-native/testdata/native/config.yaml`) to a real macOS (Homebrew) or Windows (winget) account, running `devex install` and then `devex setup`. It checks that `--dry-run` makes no changes and matches the real run, installs `hexyl` and `pastel` in dependency order, verifies config files and backups, checks the startup line and `PATH` in a new interactive shell, checks `devex status`, confirms a repeat run changes nothing, and verifies `devex uninstall` restores the original files. On macOS, a pre-install hook runs as part of that pass; on Windows, a separate `Windows hooks` spec checks that a machine package with a user hook is refused and that a system hook shows up in the preview and runs, and another spec installs, upgrades and removes `which` with Chocolatey.

The elevated Windows run also checks that DevEx directs Scoop installs to a regular terminal. A separate step runs the same test binary with the `scoop` label under a temporary standard account. It installs Scoop, checks that the JSON preview lists the `games` bucket and `games/mcrcon` without adding either, then installs the package and runs `mcrcon -v`. It compares `scoop export` before and after a second install, checks that uninstall removes the package and shim, and verifies that DevEx refuses a system install.

The suite installs real packages and modifies the real user profile. It refuses to start unless `DEVEX_E2E_NATIVE_SANDBOX=1`, the host is macOS or Windows, and the account has no existing DevEx directories. Never set `DEVEX_E2E_NATIVE_SANDBOX=1` on a machine you use.

| Variable | Purpose |
| --- | --- |
| `DEVEX_E2E_NATIVE_SANDBOX` | Must be `1` on a throwaway runner; the suite fails fast without it. |
| `DEVEX_E2E_BINARY` | Path to the built `devex` binary under test. |
| `DEVEX_E2E_PLUGINS` | Directory of locally built plugins (Homebrew on macOS, winget, Chocolatey and Scoop on Windows, plus `tool-shell` and `tool-git`). The local registry reads their manifests from `../metadata/<plugin>/metadata.yaml` relative to this directory. |

Run this suite in CI through `.github/workflows/native-e2e.yml` (`Native end-to-end`), which runs on `macos-latest` and `windows-latest`. It triggers on pull requests and pushes to `main` touching `apps/cli/**`, `packages/**`, `.mise.toml`, `scripts/ci/native-scoop.ps1`, or the workflow itself. To start a manual run, use:

```bash
gh workflow run native-e2e.yml --ref <branch>
```

It does not run on Linux (covered by `test/e2e`), and the `Windows hooks` spec skips on macOS.

## Desktop virtual machine suite

Containers cannot run a real desktop session, so `scripts/e2e-vm.sh` checks desktop setup in a disposable QEMU/KVM virtual machine. Each run:

1. Downloads the distribution's cloud image once into `~/.cache/devex-vm` and verifies its published checksum on every run.
2. Boots it on a throwaway qcow2 overlay, installs the desktop (`ubuntu-desktop-minimal` or `gnome-core` for GNOME, `kde-plasma-desktop` with SDDM for KDE), and reboots into an automatic login for the `tester` user.
3. Joins that graphical session by taking its D-Bus, display and desktop variables from the running `gnome-shell` or `plasmashell` process, then runs the desktop plugin through `devex plugin run`: `describe`, `configure --expected-plan=<hash>` (the same confirmed-plan path setup uses), `install-fonts jetbrainsmono`, `configure-fonts`, `apply-theme`, and on GNOME `install-extensions` with the Caffeine extension from extensions.gnome.org.
4. Reads every value back through the session (`gsettings get`, `kreadconfig5`, `fc-list`, `gnome-extensions`), reboots, and checks the values again in a fresh login, including that the extension is running.
5. Saves screenshots of the VM display before setup, after setup and after the new login, plus the serial console, journal, provisioning and check logs, loginctl state, and the user's DevEx, dconf and KDE configuration, then destroys the VM and its disk.

Supported targets are Ubuntu 24.04 and Debian 12, each with GNOME and KDE Plasma:

```bash
task e2e:vm DISTRO=ubuntu-24.04 DESKTOP=gnome
task e2e:vm DISTRO=debian-12 DESKTOP=kde
task e2e:vm:all
```

The host needs `qemu-system-x86_64`, `qemu-img`, `python3`, `curl`, OpenSSH and read/write access to `/dev/kvm` (on Debian and Ubuntu, `sudo apt-get install qemu-system-x86 qemu-utils` and add yourself to the `kvm` group). A run downloads about 2 GB of packages in the guest and takes 15–40 minutes. Artifacts land in `artifacts/vm/<distro>-<desktop>/`.

| Variable | Default | Purpose |
| --- | --- | --- |
| `DISTRO` | `ubuntu-24.04` | `ubuntu-24.04` or `debian-12`. |
| `DESKTOP` | `gnome` | `gnome` or `kde`. |
| `VM_CACHE_DIR` | `${XDG_CACHE_HOME:-~/.cache}/devex-vm` | Where base images are cached. |
| `VM_MEMORY`, `VM_CPUS`, `VM_DISK_SIZE` | `6144`, `4`, `24G` | Guest resources. |
| `VM_KEEP` | disabled | Set to `1` to keep the VM running after the checks; the runner prints an SSH command and destroys the VM on Ctrl-C. |
| `E2E_DEVEX_BINARY` | built from source | Prebuilt Linux amd64 `devex` binary to test. |
| `DEVEX_PLUGIN_REGISTRY_URL` | the CLI default | Plugin registry the guest downloads desktop plugins from. |

The CLI is built from source, and the desktop plugins come from the plugin registry, so the suite checks the plugins users receive. Because a run is slow, the `CLI desktop VM` workflow runs every job weekly, on manual dispatch (with optional distro and desktop filters), and on pull requests that change the harness. GitHub-hosted Ubuntu runners provide KVM.

## Template virtual machine suite

`scripts/e2e-template-vm.sh` installs one built-in template on a clean Ubuntu 24.04 or Debian 12 cloud image, the way a new user would. Each run boots a new VM, installs only the prerequisites from the installation guide, runs `devex install --template <id> --non-interactive`, then checks from a new login that `devex status --template` works and that the template's packages, commands, services and containers are there. Commands run through a real interactive shell, so a missing PATH or mise activation fails the run.

```bash
task e2e:vm:template TEMPLATE=backend DISTRO=debian-12
task e2e:vm:templates
```

The host needs the same tools as the desktop suite, and the `VM_*`, `DISTRO` and `E2E_DEVEX_BINARY` settings above apply. Set `TMPDIR` to a directory on disk if `/tmp` is a small tmpfs, because VM disks grow to several GB. Logs land in `artifacts/vm-templates/<distro>-<template>/`.

A passing run can still contain `[known]` lines. They mark a step that failed with the error of an open bug, and a known install failure also skips the checks that step blocks, so read them before treating a pass as full coverage. The run fails on any other error, and once the listed step succeeds, so the entry is removed with the fix.

The template list comes from `devex template list`, so a new template gets a job automatically. Its job fails until you add a case with its answers and expected results to `test/vm/guest/template-check.sh`. The `CLI template VM` workflow runs every template on both distributions weekly, on manual dispatch (with optional distro and template filters), and on pull requests that change a template or the harness.

## Roadmap

Later end-to-end testing phases will add Arch and Fedora desktop virtual machines.

### Arch Linux lifecycle coverage

Arch Linux is a rolling release with no version numbers, so the maintained
target is current Arch: `test/e2e/docker/Dockerfile.arch` starts from the
official [`archlinux:base`](https://hub.docker.com/_/archlinux) image, which
upstream rebuilds weekly, and runs a full `pacman -Syu` while installing the
sandbox tools, so every run tests the current repositories. Its distro key is
`arch`: the image's `VERSION_ID` is a build snapshot, not a release. Manjaro, EndeavourOS
and other Arch derivatives are not tested, and neither is the AUR (`yay`). The
older `docker/Dockerfile.{arch,manjaro}` fixtures are separate from this
runner.

Source CLI runs rebuild `package-manager-pacman` from this checkout. The
lifecycle installs jq with `pacman -S --needed`, verifies `pacman -Q jq` and
`jq --version`, checks CLI status, repeats the install and asserts
`skipped jq (already installed)` without new plugin downloads, then uninstalls
and verifies that `pacman -Q jq` reports the package as not found.

```bash
DEVEX_E2E_DESTRUCTIVE=1 task e2e:docker DISTRO=arch
# Narrow to the pacman lifecycle while debugging:
DEVEX_E2E_DESTRUCTIVE=1 task e2e:docker DISTRO=arch -- --ginkgo.label-filter=pm:pacman
```

The CI `distro` input accepts `arch`, and `all` includes it. Logs, command
transcripts and `junit.xml` are uploaded as the `cli-e2e-arch-<desktop>`
artifact.

### Fedora and EL lifecycle coverage

The active fixtures in `test/e2e/docker/` use `fedora:44`, `fedora:45`,
`quay.io/centos/centos:stream9` and `quay.io/centos/centos:stream10` alongside
`ubuntu:24.04`, `ubuntu:26.04`, `debian:12` and `debian:13`.
Fedora is maintained under the [Fedora release lifecycle](https://docs.fedoraproject.org/en-US/releases/lifecycle/).
[CentOS Stream 9](https://www.centos.org/stream9/) tracks the RHEL 9 family
and is supported until May 2027; CentOS Stream 10 tracks RHEL 10. Add a new
major version when it is released, and drop an old one only as a support
decision; floating package updates intentionally test current
repositories. The older `docker/Dockerfile.{fedora,redhat,centos-stream}`
fixtures are separate from this runner.

Source CLI runs also rebuild the target's native package-manager plugin
(APT on Ubuntu/Debian, DNF and RPM on Fedora/CentOS, Zypper on openSUSE) from this checkout, including
plugin-sdk changes. The suite exposes that binary and its SHA256 through a
loopback registry overlay, forwarding other plugin requests to the selected
registry. CLI download verification remains active. This always-build policy
ensures PR plugin edits are tested without depending on a plugin release.
When `E2E_DEVEX_BINARY` (or reusable workflow `cli_version`) selects a released
CLI, plugins come from the registry instead. Internet access is still required.

Reproduce the complete native lifecycle locally from `apps/cli`:

```bash
DEVEX_E2E_DESTRUCTIVE=1 task e2e:docker DISTRO=fedora-44
DEVEX_E2E_DESTRUCTIVE=1 task e2e:docker DISTRO=centos-stream-9
# Narrow to the DNF lifecycle while debugging:
DEVEX_E2E_DESTRUCTIVE=1 task e2e:docker DISTRO=fedora-44 -- --ginkgo.label-filter=pm:dnf
```

Both DNF fixtures start without jq. Specs install it, verify `rpm -q jq` and
`jq --version`, run CLI status, repeat installation and assert the explicit
`skipped jq (already installed)` result, then uninstall and verify `rpm -q`
fails because the package is absent. Tracked native applications are skipped
only after querying the package manager; stale tracking triggers installation
and query failures fail the command. Existing non-native install flows retain
their normal behavior.

The CI manual `distro` input and reusable workflow accept every target
name, or `all`. Destructive specs default to enabled in CI. `runner.log`
captures build and suite output, including failures before JUnit can be
created; command transcripts, failure state and `junit.xml` are uploaded by
the existing always-run artifact step. To lint these build-tagged specs, run
`task --force lint` (on Linux and macOS it passes `--build-tags=e2e`; on Windows
it runs native `golangci-lint run`, native
`golangci-lint run --build-tags=e2e ./test/e2e-native ./test/e2e-try`, and
`GOOS=linux golangci-lint run --build-tags=e2e`); normal `task test` excludes the sandbox
suite. A quick registry-overlay regression check can run without Docker using
a fresh temporary HOME, `DEVEX_E2E_SANDBOX=1`, and Ginkgo's `registry` label;
never enable destructive specs on the host.

### openSUSE lifecycle coverage

`test/e2e/docker/` also holds `opensuse/tumbleweed:latest` (rolling) and
`opensuse/leap:16.0` and `opensuse/leap:16.1`, the Leap 16 releases under the
[openSUSE Leap lifecycle](https://en.opensuse.org/Lifetime). Leap 15.x is
not a maintained target; the older `docker/Dockerfile.suse` is a legacy
fixture outside this runner and CI. Add new Leap versions the same way.
Tumbleweed reports a snapshot `VERSION_ID`, so
the suite names it `opensuse-tumbleweed` without a version.

All openSUSE images try the default mirrors first. If a repository refresh or package
install fails, the build retries up to three times using openSUSE's content
server (`downloadcontent.opensuse.org`) to bypass cached mirror redirects.

Reproduce the complete Zypper lifecycle locally from `apps/cli`:

```bash
DEVEX_E2E_DESTRUCTIVE=1 task e2e:docker DISTRO=opensuse-tumbleweed
DEVEX_E2E_DESTRUCTIVE=1 task e2e:docker DISTRO=opensuse-leap-16.0
# Narrow to the Zypper lifecycle while debugging:
DEVEX_E2E_DESTRUCTIVE=1 task e2e:docker DISTRO=opensuse-leap-16.0 -- --ginkgo.label-filter=pm:zypper
```

Both fixtures start without jq. Source runs build `package-manager-zypper`
from this checkout. Like APT and DNF, a repeat install asks Zypper whether a
tracked application is still installed before skipping it. Specs install jq with Zypper, verify `rpm -q jq` and
`jq --version`, check `devex status`, repeat the installation and assert the
`skipped jq (already installed)` result without new plugin downloads, then
uninstall and verify `rpm -q jq` reports the package as not installed. CI runs
both targets in the `CLI end-to-end` matrix and uploads `runner.log`, command
transcripts and `junit.xml` for each.
