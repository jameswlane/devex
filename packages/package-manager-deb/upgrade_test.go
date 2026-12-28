package main_test

import (
	"bytes"
	"context"
	"crypto/sha256"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"strings"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	main "github.com/jameswlane/devex/packages/package-manager-deb"
	sdk "github.com/jameswlane/devex/packages/plugin-sdk"
	"github.com/jameswlane/devex/packages/plugin-sdk/sdktest"
	"github.com/jameswlane/devex/packages/plugin-sdk/sdktest/testhost"
)

// fakeDpkg stands in for dpkg and apt with the behaviour an upgrade depends
// on: dpkg -i unpacks before it checks dependencies, a failing postinst leaves
// the new version half-configured, and apt-get install -f removes a package
// whose dependencies it cannot install. A fake .deb is one line: name, version,
// behaviour (ok, postinst-fails, refused, needs-lib).
const fakeDpkg = `#!/bin/sh
state="$DPKG_STATE"
echo "$(basename "$0") $*" >> "$state/log"
field() { cut -f"$1" "$2"; }
case "$(basename "$0")" in
sudo)
  while [ "$1" != "--" ]; do shift; done
  shift
  exec "$@" ;;
dpkg-deb)
  case "$1" in
  -W) printf '%s\t%s\n' "$(field 1 "$3")" "$(field 2 "$3")" ;;
  -f) [ "$(field 3 "$2")" != needs-lib ] || echo "libmissing (>= 2)" ;;
  esac ;;
dpkg-query)
  for name; do :; done
  [ -f "$state/$name" ] || exit 1
  cat "$state/$name" ;;
apt-get)
  case "$*" in
  "install -f -y") rm -f "$state/tool" ;;
  *libmissing*) exit 100 ;;
  esac ;;
dpkg)
  [ "$1" = -i ] || exit 0
  name="$(field 1 "$2")"; version="$(field 2 "$2")"
  case "$(field 3 "$2")" in
  ok) printf 'install ok installed\t%s\n' "$version" > "$state/$name" ;;
  postinst-fails) printf 'install ok half-configured\t%s\n' "$version" > "$state/$name"; exit 1 ;;
  needs-lib) printf 'install ok unpacked\t%s\n' "$version" > "$state/$name"; exit 1 ;;
  refused) exit 1 ;;
  esac ;;
esac
`

var _ = Describe("DEB upgrade", func() {
	const url = "https://example.test/latest/tool.deb"
	var state string
	var served []byte
	var plugin *main.DebInstaller

	BeforeEach(func() {
		if runtime.GOOS == "windows" {
			Skip("the fake dpkg is a shell script")
		}
		testhost.SetHome(GinkgoT(), GinkgoT().TempDir())
		GinkgoT().Setenv("DEVEX_UNATTENDED", "1")
		sdktest.CloseStdin(GinkgoT())
		DeferCleanup(sdk.SetArtifactDirsForTesting(GinkgoT().TempDir(), GinkgoT().TempDir()))
		state = GinkgoT().TempDir()
		bin := GinkgoT().TempDir()
		for _, name := range []string{"sudo", "dpkg", "dpkg-deb", "dpkg-query", "apt-get"} {
			Expect(os.WriteFile(filepath.Join(bin, name), []byte(fakeDpkg), 0o755)).To(Succeed())
		}
		GinkgoT().Setenv("DPKG_STATE", state)
		GinkgoT().Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
		previous := http.DefaultTransport
		http.DefaultTransport = roundTripFunc(func(*http.Request) (*http.Response, error) {
			return &http.Response{StatusCode: http.StatusOK, Header: http.Header{"Content-Type": []string{"application/vnd.debian.binary-package"}}, Body: io.NopCloser(bytes.NewReader(served))}, nil
		})
		DeferCleanup(func() { http.DefaultTransport = previous })
		plugin = main.NewDebPlugin()
	})

	run := func(command string, pinned bool, version, behaviour string) (sdk.Response, error) {
		served = []byte("tool\t" + version + "\t" + behaviour + "\n")
		item := main.DebItem{DownloadItemBase: sdk.DownloadItemBase{ID: "tool", Packages: []string{"tool"}}, URL: url}
		if pinned {
			item.URL = "https://example.test/" + version + "/tool.deb"
			item.Verification = sdk.ArtifactVerification{SHA256: fmt.Sprintf("%x", sha256.Sum256(served))}
		}
		return sdktest.RunProvider(context.Background(), plugin, sdktest.NewRequest(command).Item(item).Build())
	}
	installed := func() string {
		data, err := os.ReadFile(filepath.Join(state, "tool"))
		Expect(err).NotTo(HaveOccurred(), "the package is gone")
		return strings.TrimSpace(string(data))
	}
	installs := func() int {
		data, err := os.ReadFile(filepath.Join(state, "log"))
		Expect(err).NotTo(HaveOccurred())
		return strings.Count("\n"+string(data), "\ndpkg -i ")
	}

	It("skips an unpinned package whose URL serves the installed file again (#914)", func() {
		_, err := run(sdk.CommandInstall, false, "1.0", "ok")
		Expect(err).NotTo(HaveOccurred())

		resp, err := run(sdk.CommandUpgrade, false, "1.0", "ok")
		Expect(err).NotTo(HaveOccurred())
		Expect(resp.Results[0].Status).To(Equal(sdk.StatusAlreadyInstalled))
		Expect(installs()).To(Equal(1))

		resp, err = run(sdk.CommandUpgrade, false, "1.1", "ok")
		Expect(err).NotTo(HaveOccurred())
		Expect(resp.Results[0].Status).To(Equal(sdk.StatusUpgraded))
		Expect(installed()).To(Equal("install ok installed\t1.1"))
	})

	It("reinstalls an identical file when the installed version was changed outside DevEx", func() {
		_, err := run(sdk.CommandInstall, false, "1.0", "ok")
		Expect(err).NotTo(HaveOccurred())
		Expect(os.WriteFile(filepath.Join(state, "tool"), []byte("install ok installed\t0.9\n"), 0o600)).To(Succeed())

		resp, err := run(sdk.CommandUpgrade, false, "1.0", "ok")
		Expect(err).NotTo(HaveOccurred())
		Expect(resp.Results[0].Status).To(Equal(sdk.StatusUpgraded))
		Expect(installed()).To(Equal("install ok installed\t1.0"))
	})

	DescribeTable("keeps the old version installed when the upgrade fails",
		func(pinned bool, behaviour, message string) {
			_, err := run(sdk.CommandInstall, pinned, "1.0", "ok")
			Expect(err).NotTo(HaveOccurred())

			_, err = run(sdk.CommandUpgrade, pinned, "2.0", behaviour)
			Expect(err).To(MatchError(ContainSubstring(message)))
			Expect(installed()).To(Equal("install ok installed\t1.0"))

			// Nothing recorded the failed version, so a fixed one still upgrades.
			resp, err := run(sdk.CommandUpgrade, pinned, "2.1", "ok")
			Expect(err).NotTo(HaveOccurred())
			Expect(resp.Results[0].Status).To(Equal(sdk.StatusUpgraded))
			Expect(installed()).To(Equal("install ok installed\t2.1"))
		},
		Entry("pinned, dependencies cannot be installed", true, "needs-lib", "tool 1.0 is still installed"),
		Entry("unpinned, dependencies cannot be installed", false, "needs-lib", "tool 1.0 is still installed"),
		Entry("pinned, dpkg refuses the package", true, "refused", "tool 1.0 is still installed"),
		Entry("pinned, its postinst fails", true, "postinst-fails", "tool 1.0 was put back"),
		Entry("unpinned, its postinst fails", false, "postinst-fails", "tool 1.0 was put back"),
	)

	It("says so when it has no copy of the old package to put back", func() {
		Expect(os.WriteFile(filepath.Join(state, "tool"), []byte("install ok installed\t1.0\n"), 0o600)).To(Succeed())
		_, err := run(sdk.CommandUpgrade, false, "2.0", "postinst-fails")
		Expect(err).To(MatchError(And(ContainSubstring("tool 1.0 could not be put back"), ContainSubstring("dpkg --configure -a"))))
	})
})
