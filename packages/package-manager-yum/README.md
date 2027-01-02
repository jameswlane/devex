# DevEx YUM Package Manager Plugin

YUM package manager plugin for DevEx. It serves apps whose install `provider` is
`yum`, and is the required package manager plugin on CentOS.

## Supported systems

| System | Backend used |
| --- | --- |
| RHEL / CentOS 7 | native YUM 3 (`yum`) |
| RHEL 8+, CentOS Stream, Rocky Linux, AlmaLinux, Oracle Linux | the `yum` alias that DNF ships (`/usr/bin/yum -> dnf`) |
| Any of the above without a `yum` executable but with `dnf` | `dnf`, which accepts the same commands |

The backend is resolved on every run: `yum` if it is on `PATH`, otherwise
`dnf`. If neither exists the plugin stops with an error naming the supported
systems and runs nothing. Other distributions are not supported; use
`package-manager-dnf` on Fedora.

## Commands

| Command | Native command | Elevated |
| --- | --- | --- |
| `install <pkg>...` | `<backend> install --assumeyes <pkg>...` | yes |
| `uninstall <pkg>...` | per package: a glob is matched against installed names, `name.arch` and NEVRAs from `rpm -qa`; otherwise `rpm -q`, then `rpm -q --whatprovides`, then `<backend> remove --assumeyes <pkg>...` | removal only |
| `update` | `<backend> makecache --assumeyes` (fails with `--offline`; dry runs still plan) | yes |
| `upgrade [pkg]...` | `<backend> upgrade --assumeyes [pkg]...` | yes |
| `search <keyword>...` | `<backend> search <keyword>...` | no |
| `list` | `<backend> list installed` on YUM 3, `<backend> list --installed` on DNF | no |
| `is-installed <pkg>...` | `rpm -q -- <pkg>` per package, and `rpm --eval` to compare a version relation | no |
| `add-repository <https://...repo>` | `yum-config-manager --add-repo <url>` | yes |

- `--assumeyes` keeps every transaction noninteractive. With
  `--non-interactive` (or `CI=true`), elevation uses `sudo -n` through the
  plugin SDK, so a missing sudo credential fails instead of prompting.
- Native stderr is passed through and the native exit status is returned
  unchanged.
- `uninstall` fails before starting a transaction when a package matches
  nothing installed, because YUM can exit 0 in that case.
- A package can carry a version relation, such as `git>=2.40`. `install` passes
  it on as `git >= 2.40`, and `is-installed` compares the installed version by
  YUM's rules: a missing epoch is 0 and a missing release matches any.
  `uninstall` removes the package by name when the installed version matches.
- A package can also be a local `.rpm` path or an HTTPS URL (in `packages` or in
  the item's `url` field, up to 4 GiB). An item with `url` accepts at most one
  package name in `packages`; listing more than one fails validation. For
  `install`, `ensure-installed`, and `upgrade`, DevEx copies local files or
  downloads HTTPS URLs into a private temporary directory before elevating.
  Non-HTTPS URLs are refused. DevEx checks the RPM header, runs any configured
  `verification` checks (one file or URL per item), and runs
  `rpmkeys --checksig -v` against the system RPM keyring only (ignoring user
  `~/.rpmmacros`, XDG RPM settings, and `RPM_*` variables). Digests alone do not
  pass, and DevEx never imports signing keys automatically: a missing key
  (`NOKEY`) names the key and tells you to check the vendor key's fingerprint
  before importing it with `sudo rpmkeys --import <file>`, a bad or untrusted
  signature warns not to install the file, and an unsigned file asks for a
  signed copy from the vendor. Verified HTTPS downloads with a `sha256` pin or
  SHA-256 `checksum_url` are cached only after all checks pass, and cache hits
  are re-checked before use. Repository packages installed by name keep
  YUM/DNF's repository signature policy. See
  [DOWNLOAD_VERIFICATION.md](../plugin-sdk/DOWNLOAD_VERIFICATION.md) for the
  full contract.
- When an item sets both a package name in `packages` and a `url`,
  `ensure-installed` checks that package name in the RPM database first without
  downloading `url`. Otherwise, for `is-installed`, `ensure-installed`, and
  `uninstall`, a direct RPM path or URL looks for the package its file name
  gives, such as `git-1.8.3.1-25.el7_9.x86_64.rpm`. A URL with another name
  counts as not installed, because rpm would have to download it, so DevEx
  installs it again. `uninstall` refuses such a file and asks for the package's
  name.
- `add-repository` needs `yum-config-manager` from `yum-utils` (RHEL/CentOS 7)
  or `dnf-plugins-core` (RHEL 8+); the plugin says so when it is missing.
- The item and settings schemas annotate `url` with `x-devex-source: url`, and
  the item schema declares `x-devex-operand-sources` (`url`) for `install`,
  `ensure-installed`, `upgrade`, and `add-repository`. Organization `sources`
  policy checks those URLs and skips package names or local paths without `://`.

## Disposable smoke procedure

Run these in throwaway containers; nothing touches the host. Protocol v2 plugins
take `--request <file> --response <file>` (or run through `devex plugin run`).

```bash
# Build the plugin for Linux from the repository root
(cd packages/package-manager-yum && GOOS=linux CGO_ENABLED=0 go build -o /tmp/yum-plugin .)

# RHEL 8+ family: the yum alias backed by DNF
docker run --rm -v /tmp/yum-plugin:/usr/local/bin/devex-plugin-package-manager-yum:ro \
  rockylinux:9 sh -c '
    run_v2() {
      d=$(mktemp -d)
      printf "%s" "$1" > "$d/request.json"
      : > "$d/events.ndjson"
      devex-plugin-package-manager-yum --request "$d/request.json" --response "$d/events.ndjson"
      rc=$?
      cat "$d/events.ndjson"
      rm -rf "$d"
      return "$rc"
    }
    run_v2 "{\"api_version\":2,\"command\":\"update\"}" &&
    run_v2 "{\"api_version\":2,\"command\":\"install\",\"items\":[{\"id\":\"tree\",\"packages\":[\"tree\"]}]}" &&
    run_v2 "{\"api_version\":2,\"command\":\"is-installed\",\"items\":[{\"id\":\"tree\",\"packages\":[\"tree\"]}]}" | grep -q "\"status\":\"installed\"" &&
    run_v2 "{\"api_version\":2,\"command\":\"list\"}" | grep -q "^tree" &&
    run_v2 "{\"api_version\":2,\"command\":\"uninstall\",\"items\":[{\"id\":\"tree\",\"packages\":[\"tree\"]}]}" &&
    run_v2 "{\"api_version\":2,\"command\":\"is-installed\",\"items\":[{\"id\":\"tree\",\"packages\":[\"tree\"]}]}" | grep -q "\"status\":\"not_installed\""'

# Legacy YUM 3: CentOS 7 is end of life, so point it at the vault mirror first
docker run --rm -v /tmp/yum-plugin:/usr/local/bin/devex-plugin-package-manager-yum:ro \
  centos:7 sh -c '
    sed -i -e "s/^mirrorlist/#mirrorlist/" \
      -e "s|^#baseurl=http://mirror.centos.org|baseurl=http://vault.centos.org|" \
      /etc/yum.repos.d/CentOS-*.repo &&
    run_v2() {
      d=$(mktemp -d)
      printf "%s" "$1" > "$d/request.json"
      : > "$d/events.ndjson"
      devex-plugin-package-manager-yum --request "$d/request.json" --response "$d/events.ndjson"
      rc=$?
      rm -rf "$d"
      return "$rc"
    }
    run_v2 "{\"api_version\":2,\"command\":\"install\",\"items\":[{\"id\":\"tree\",\"packages\":[\"tree\"]}]}" &&
    run_v2 "{\"api_version\":2,\"command\":\"list\"}" | grep -q "^tree" &&
    run_v2 "{\"api_version\":2,\"command\":\"uninstall\",\"items\":[{\"id\":\"tree\",\"packages\":[\"tree\"]}]}"'
```

The containers run as root, so no `sudo` is involved.

## DevEx package queries

Read-only package queries include `repository-status`. `repository-status` runs `yum --cacheonly info` (`dnf --cacheonly info` on a system without `yum`) so `devex status` reads cached metadata without refreshing it. It reads the repository each installed package came from (`From repo`, or `From repository` on DNF 5) and accepts official repositories for CentOS, RHEL and its rebuilds, Oracle Linux and Amazon Linux, as well as an exact `repo_id` declared on the catalog item. It reports any other repository, such as an undeclared EPEL, COPR or vendor repository. The query fails, with the tool's own message, when `yum --cacheonly info` (or `dnf --cacheonly info`) fails, including when no metadata cache exists yet. A package that is in no enabled repository is an answer, not a failure.
