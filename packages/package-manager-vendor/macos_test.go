package main

import (
	"context"
	"crypto/sha256"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	sdk "github.com/jameswlane/devex/packages/plugin-sdk"
	"github.com/jameswlane/devex/packages/plugin-sdk/sdktest"
	"github.com/jameswlane/devex/packages/plugin-sdk/sdktest/testhost"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

// fakeMac stands in for the macOS tools. A disk image is a text file with one
// "<application> <version> <team> <notarized>" line, and an application is a
// folder that holds the same words in files.
const fakeMac = `#!/bin/sh
echo "$(basename "$0") $*" >> "$MAC/log"
for last; do :; done
case "$(basename "$0")" in
sudo)
  [ ! -e "$MAC/no-sudo" ] || { echo "sudo: a password is required" >&2; exit 1; }
  while [ "$1" != "--" ]; do [ $# -gt 0 ] || exit 0; shift; done
  shift
  exec "$@" ;;
hdiutil)
  case "$1" in
  attach)
    [ ! -e "$MAC/slow" ] || { mkdir -p "$(dirname "$last")/image"; touch "$MAC/attached"; exec sleep 20; }
    [ ! -e "$MAC/license" ] || { echo "hdiutil: attach canceled" >&2; exit 1; }
    read -r app version team notarized < "$last"
    image="$(dirname "$last")/image"
    mkdir -p "$image/$app/Contents"
    echo "$version" > "$image/$app/Contents/Info.plist"
    echo "$team" > "$image/$app/team"
    echo "$notarized" > "$image/$app/notarized" ;;
  detach) rm -rf "$last" ;;
  esac ;;
mv)
  case "$1" in *.devex.*/Tool.app) [ ! -e "$MAC/unmovable" ] || exit 1; [ ! -e "$MAC/nests" ] || mkdir "$2" ;; esac
  exec /bin/mv "$@" ;;
plutil) cat "$last" ;;
ps) cat "$MAC/processes" 2>/dev/null || : ;;
ditto) [ ! -e "$MAC/full" ] || exit 1; [ ! -e "$MAC/slowcopy" ] || { mkdir "$2"; touch "$MAC/copying"; exec sleep 20; }; [ ! -e "$MAC/appears" ] || cp -R "$1" "$(dirname "$(dirname "$2")")/"; [ ! -e "$MAC/updates" ] || echo 2.5 > "$(dirname "$(dirname "$2")")/Tool.app/Contents/Info.plist"; cp -R "$1" "$2"; [ ! -e "$MAC/tamper" ] || echo ZZZZZ99999 > "$2/team" ;;
codesign)
  case "$1" in
  --display) echo "TeamIdentifier=$(cat "$last/team")" >&2 ;;
  *) case "$*" in *"\"$(cat "$last/team")\" and notarized"*) [ "$(cat "$last/notarized")" = yes ] ;; *) exit 3 ;; esac ;;
  esac ;;
pkgutil)
  case "$1" in
  --check-signature) [ ! -e "$MAC/offline" ] || { rm "$MAC/offline"; grep -v Notarization: "$MAC/signature"; exit 0; }; case "$2" in /var/tmp/*) cat "$MAC/signature-of-copy" 2>/dev/null && exit 0 ;; esac; cat "$MAC/signature" ;;
  --pkg-info) [ -e "$MAC/receipt" ] || exit 1; echo "version: $(cat "$MAC/receipt")" ;;
  esac ;;
xar) printf '<pkg-info identifier="com.tool.pkg" version="%s"/>' "$(cat "$3")" > "$5/PackageInfo" ;;
shasum)
  [ ! -e "$MAC/swapped" ] || { cat > /dev/null; exit 1; }
  while read -r sum file; do [ "$(sha256sum < "$file" 2>/dev/null || /usr/bin/shasum -a 256 < "$file")" = "$sum  -" ] || exit 1; done ;;
stat) [ ! -e "$MAC/races" ] || ln -s "$(cat "$MAC/races")" "$CHOSEN"; cat "$MAC/screen" ;;
launchctl)
  case "$1 $2" in
  "print gui/"*) [ -e "$MAC/gui" ] || exit 113; printf 'gui/501 = {\n\tasid = %s\n}\n' "$(cat "$MAC/gui")" ;;
  "print pid/"*) printf 'pid/1 = {\n\tasid = 100002\n}\n' ;;
  *) cat "$MAC/session" 2>/dev/null || echo Aqua ;;
  esac ;;
installer)
  [ ! -e "$CHOSEN" ] || { cp -p "$CHOSEN" "$MAC/pinned"; ls -l "$CHOSEN" | awk '{print $2}' > "$MAC/names"; }
  [ ! -e "$MAC/managed" ] || echo managed > "$CHOSEN"
  cat "$2" > "$MAC/receipt" ;;
esac
`

var _ = Describe("Vendor downloads on macOS", func() {
	const (
		team  = "ABCDE12345"
		image = "https://vendor.test/app/Tool.dmg"
		pkg   = "https://vendor.test/app/Tool.pkg"
	)
	var (
		site     *vendorSite
		state    string
		apps     string
		readOnly bool
		host     macOS
		plugin   *vendorPlugin
		tool     VendorItem
	)

	BeforeEach(func() {
		if runtime.GOOS == "windows" {
			Skip("the fake macOS tools are a shell script")
		}
		site = newVendorSite()
		testhost.SetHome(GinkgoT(), GinkgoT().TempDir())
		sdktest.CloseStdin(GinkgoT())
		GinkgoT().Setenv("DEVEX_UNATTENDED", "1")
		state, apps = GinkgoT().TempDir(), filepath.Join(GinkgoT().TempDir(), "Applications")
		Expect(os.Mkdir(apps, 0o755)).To(Succeed())
		bin := GinkgoT().TempDir()
		for _, name := range []string{"sudo", "hdiutil", "plutil", "ps", "ditto", "codesign", "pkgutil", "xar", "installer", "shasum", "mv", "stat", "launchctl"} {
			Expect(os.WriteFile(filepath.Join(bin, name), []byte(fakeMac), 0o755)).To(Succeed())
		}
		GinkgoT().Setenv("PATH", bin+":/usr/bin:/bin")
		GinkgoT().Setenv("MAC", state)
		adapter := sdk.DefaultPrivilegeAdapter
		sdk.DefaultPrivilegeAdapter = sdk.UnixSudoAdapter{}
		DeferCleanup(func() { sdk.DefaultPrivilegeAdapter = adapter })
		wait := notarizationWait
		notarizationWait = 0
		DeferCleanup(func() { notarizationWait = wait })
		readOnly = false
		host = macOS{applications: apps, caskrooms: []string{filepath.Join(state, "Caskroom")}, path: bin + ":/usr/bin:/bin", writable: func(string) bool { return !readOnly }}
		plugin = newPlugin("darwin", host)
		tool = VendorItem{ItemBase: sdk.ItemBase{ID: "tool"}, URL: image, Publisher: team, App: "Tool.app",
			Verification: sdk.ArtifactVerification{Policy: "required", ChecksumURL: sums}}
		site.publish(image, "Tool.app 2.0 "+team+" yes\n")
	})

	log := func() string {
		data, _ := os.ReadFile(filepath.Join(state, "log"))
		return string(data)
	}
	flag := func(name, content string) {
		GinkgoHelper()
		Expect(os.WriteFile(filepath.Join(state, name), []byte(content), 0o600)).To(Succeed())
	}
	installed := func() string { return bundleVersion(context.Background(), filepath.Join(apps, "Tool.app")) }
	// onlyApp checks that no staging folder stays behind.
	onlyApp := func(names ...string) {
		GinkgoHelper()
		entries, err := os.ReadDir(apps)
		Expect(err).NotTo(HaveOccurred())
		found := make([]string, 0, len(entries))
		for _, entry := range entries {
			found = append(found, entry.Name())
		}
		Expect(found).To(ConsistOf(names))
	}
	install := func() {
		GinkgoHelper()
		_, err := send(plugin, sdk.CommandInstall, "", tool)
		Expect(err).NotTo(HaveOccurred())
	}

	It("leaves an application alone that arrives while the new one is copied", func() {
		flag("appears", "")
		_, err := send(plugin, sdk.CommandInstall, "", tool)
		Expect(err).To(MatchError(ContainSubstring("appeared during the install")))
		onlyApp("Tool.app")
	})

	It("notices a folder that appears right before the last step", func() {
		flag("nests", "")
		_, err := send(plugin, sdk.CommandInstall, "", tool)
		Expect(err).To(HaveOccurred())
		onlyApp("Tool.app")
		Expect(filepath.Join(apps, "Tool.app", "Tool.app")).NotTo(BeADirectory())
	})

	It("can change a folder this account owns, but not a read-only one", func() {
		folder := GinkgoT().TempDir()
		Expect(writable(folder)).To(BeTrue())
		Expect(os.Chmod(folder, 0o500)).To(Succeed())
		Expect(writable(folder)).To(Equal(os.Geteuid() == 0))
		Expect(writable(filepath.Join(folder, "missing"))).To(BeFalse())
	})

	It("checks the download and copies the application, without an administrator", func() {
		resp, err := send(plugin, sdk.CommandInstall, "", tool)
		Expect(err).NotTo(HaveOccurred())
		Expect(resp.Results[0].Status).To(Equal(sdk.StatusInstalled))
		Expect(resp.Results[0].Version).To(Equal("2.0"))
		Expect(sdk.InstalledChecksum(resp.Results[0])).To(HavePrefix("sha256:"))
		onlyApp("Tool.app")
		Expect(log()).To(ContainSubstring("hdiutil detach"))
		Expect(log()).NotTo(ContainSubstring("sudo"))

		By("leaving an installed application alone")
		resp, err = send(plugin, sdk.CommandInstall, "", tool)
		Expect(err).NotTo(HaveOccurred())
		Expect(resp.Results[0].Status).To(Equal(sdk.StatusAlreadyInstalled))
		resp, err = send(plugin, sdk.CommandIsInstalled, "", tool)
		Expect(err).NotTo(HaveOccurred())
		Expect(resp.Results[0].Version).To(Equal("2.0"))
	})

	It("reports unattended authorization errors during removal", func() {
		readOnly = true
		install()
		GinkgoT().Setenv("DEVEX_UNATTENDED", "1")
		flag("no-sudo", "")
		_, err := send(plugin, sdk.CommandUninstall, "", tool)
		Expect(err).To(MatchError(ContainSubstring("this operation needs an administrator")))
		onlyApp("Tool.app")
	})

	It("asks for an administrator once when the account can't write to Applications", func() {
		readOnly = true
		install()
		Expect(strings.Count(log(), "sudo ")).To(Equal(1))
		onlyApp("Tool.app")
	})

	It("does not cache an image without notarization", func() {
		site.publish(image, "Tool.app 2.0 "+team+" no\n")
		for range 2 {
			_, err := send(plugin, sdk.CommandInstall, "", tool)
			Expect(err).To(MatchError(ContainSubstring("notarized")))
		}
		Expect(site.requested).To(Equal([]string{sums, image, sums, image}))
		onlyApp()
	})

	DescribeTable("installs nothing that the vendor didn't publish", func(message string, prepare func()) {
		prepare()
		resp, err := send(plugin, sdk.CommandInstall, "", tool)
		Expect(err).To(MatchError(ContainSubstring(message)))
		Expect(resp.Results[0].Status).To(Equal(sdk.StatusFailed))
		onlyApp()
		Expect(strings.Count(log(), "hdiutil detach")).To(Equal(strings.Count(log(), "hdiutil attach") - strings.Count(log(), "attach canceled")))
	},
		Entry("another checksum", "checksum mismatch", func() { site.files[image] = "Tool.app 2.0 " + team + " yes \n" }),
		Entry("another team", "not signed by Apple team", func() { site.publish(image, "Tool.app 2.0 ZZZZZ99999 yes\n") }),
		Entry("not notarized", "notarized", func() { site.publish(image, "Tool.app 2.0 "+team+" no\n") }),
		Entry("another application", "has no Tool.app", func() { site.publish(image, "Other.app 2.0 "+team+" yes\n") }),
		Entry("a copy that changed", "exit status 3", func() { flag("tamper", "") }),
	)

	It("leaves an application alone that arrives during the download", func() {
		site.onRequest = func(address string) {
			if address == image {
				Expect(os.MkdirAll(filepath.Join(apps, "Tool.app", "Contents"), 0o755)).To(Succeed())
				Expect(os.WriteFile(filepath.Join(apps, "Tool.app", "Contents", "Info.plist"), []byte("1.9\n"), 0o600)).To(Succeed())
			}
		}
		resp, err := send(plugin, sdk.CommandInstall, "", tool)
		Expect(err).NotTo(HaveOccurred())
		Expect(resp.Results[0].Status).To(Equal(sdk.StatusAlreadyInstalled))
		Expect(installed()).To(Equal("1.9"))
	})

	It("closes an image that opened while the run was canceled", func() {
		flag("slow", "")
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		go func() {
			defer GinkgoRecover()
			Eventually(filepath.Join(state, "attached"), 10*time.Second).Should(BeAnExistingFile())
			cancel()
		}()
		_, err := sdktest.RunProvider(ctx, plugin, sdktest.NewRequest(sdk.CommandInstall).Item(tool).Build())
		Expect(err).To(HaveOccurred())
		Expect(log()).To(ContainSubstring("hdiutil detach"))
	})

	It("stops copying and cleans up when the run is canceled", func() {
		flag("slowcopy", "")
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		go func() {
			defer GinkgoRecover()
			defer cancel()
			Eventually(filepath.Join(state, "copying")).WithTimeout(10 * time.Second).Should(BeAnExistingFile())
		}()
		started := time.Now()
		_, err := sdktest.RunProvider(ctx, plugin, sdktest.NewRequest(sdk.CommandInstall).Item(tool).Build())
		Expect(err).To(HaveOccurred())
		Expect(time.Since(started)).To(BeNumerically("<", 10*time.Second))
		onlyApp()
	})

	It("refuses a download that changed after its checksum passed", func() {
		file := filepath.Join(GinkgoT().TempDir(), "Tool.dmg")
		Expect(os.WriteFile(file, []byte("checked"), 0o600)).To(Succeed())
		checksum, err := checksumOf(file, "")
		Expect(err).NotTo(HaveOccurred())
		Expect(os.WriteFile(file, []byte("another release"), 0o600)).To(Succeed())
		_, err = host.open(context.Background(), tool, file, checksum)
		Expect(err).To(MatchError(ContainSubstring("another program changed the download")))
		Expect(log()).To(BeEmpty())
	})

	It("does not accept a license in a disk image", func() {
		flag("license", "")
		_, err := send(plugin, sdk.CommandInstall, "", tool)
		Expect(err).To(MatchError(ContainSubstring("never accepts a license")))
		onlyApp()
	})

	Context("with an installed version", func() {
		BeforeEach(func() { install() })

		It("upgrades it when the vendor publishes a newer one", func() {
			site.requested = nil
			resp, err := send(plugin, sdk.CommandUpgrade, "", tool)
			Expect(err).NotTo(HaveOccurred())
			Expect(resp.Results[0].Status).To(Equal(sdk.StatusAlreadyInstalled))
			Expect(site.requested).To(Equal([]string{sums}), "the checksum file alone shows that nothing changed")

			site.publish(image, "Tool.app 2.1 "+team+" yes\n")
			resp, err = send(plugin, sdk.CommandUpgrade, "", tool)
			Expect(err).NotTo(HaveOccurred())
			Expect(resp.Results[0].Status).To(Equal(sdk.StatusUpgraded))
			Expect(installed()).To(Equal("2.1"))
			onlyApp("Tool.app")
		})

		It("never takes back an application that updated itself", func() {
			Expect(os.WriteFile(filepath.Join(apps, "Tool.app", "Contents", "Info.plist"), []byte("2.5\n"), 0o600)).To(Succeed())
			site.publish(image, "Tool.app 2.1 "+team+" yes\n")
			resp, err := send(plugin, sdk.CommandUpgrade, "", tool)
			Expect(err).NotTo(HaveOccurred())
			Expect(resp.Results[0].Status).To(Equal(sdk.StatusAlreadyInstalled))
			Expect(installed()).To(Equal("2.5"))
		})

		It("does not replace one that starts or updates itself during the download", func() {
			site.publish(image, "Tool.app 2.1 "+team+" yes\n")
			site.onRequest = func(address string) {
				if address == image {
					Expect(os.WriteFile(filepath.Join(apps, "Tool.app", "Contents", "Info.plist"), []byte("2.5\n"), 0o600)).To(Succeed())
				}
			}
			resp, err := send(plugin, sdk.CommandUpgrade, "", tool)
			Expect(err).NotTo(HaveOccurred())
			Expect(resp.Results[0].Status).To(Equal(sdk.StatusAlreadyInstalled))
			Expect(installed()).To(Equal("2.5"))

			site.publish(image, "Tool.app 2.6 "+team+" yes\n")
			site.onRequest = func(address string) {
				if address == image {
					flag("processes", filepath.Join(apps, "Tool.app", "Contents", "MacOS", "Tool")+"\n")
				}
			}
			_, err = send(plugin, sdk.CommandUpgrade, "", tool)
			Expect(err).To(MatchError(ContainSubstring("quit it")))
			Expect(installed()).To(Equal("2.5"))
		})

		It("does not replace one that updates itself while the new one is copied", func() {
			flag("updates", "")
			site.publish(image, "Tool.app 2.1 "+team+" yes\n")
			_, err := send(plugin, sdk.CommandUpgrade, "", tool)
			Expect(err).To(MatchError(ContainSubstring("changed during the install")))
			Expect(installed()).To(Equal("2.5"))
			onlyApp("Tool.app")
		})

		It("looks at the download again when only a signature is configured", func() {
			verification := sdk.ArtifactVerification{SignatureURL: image + ".sig"}
			Expect(sdk.RecordArtifactPin(pluginName, tool.record(), sdk.PinOf(image, verification))).To(Succeed())
			tool.Verification = verification
			site.requested = nil
			_, err := send(plugin, sdk.CommandUpgrade, "", tool)
			Expect(err).To(HaveOccurred(), "the site has no signature")
			Expect(site.requested).To(ContainElement(HavePrefix(image)))
		})

		It("replaces an older copy that somebody put in its place", func() {
			tool.Verification = sdk.ArtifactVerification{Policy: "required", SHA256: fmt.Sprintf("%x", sha256.Sum256([]byte("Tool.app 2.0 "+team+" yes\n")))}
			_, err := send(plugin, sdk.CommandUpgrade, "", tool)
			Expect(err).NotTo(HaveOccurred())
			site.requested = nil
			resp, err := send(plugin, sdk.CommandUpgrade, "", tool)
			Expect(err).NotTo(HaveOccurred())
			Expect(resp.Results[0].Status).To(Equal(sdk.StatusAlreadyInstalled))
			Expect(site.requested).To(BeEmpty())

			Expect(os.WriteFile(filepath.Join(apps, "Tool.app", "Contents", "Info.plist"), []byte("1.5\n"), 0o600)).To(Succeed())
			resp, err = send(plugin, sdk.CommandUpgrade, "", tool)
			Expect(err).NotTo(HaveOccurred())
			Expect(resp.Results[0].Status).To(Equal(sdk.StatusUpgraded))
			Expect(installed()).To(Equal("2.0"))
		})

		It("does not take over another application for the same entry", func() {
			Expect(os.Rename(filepath.Join(apps, "Tool.app"), filepath.Join(apps, "Tool Beta.app"))).To(Succeed())
			tool.App = "Tool Beta.app"
			site.publish(image, "Tool.app 2.1 "+team+" yes\n")
			site.requested = nil
			resp, err := send(plugin, sdk.CommandUpgrade, "", tool)
			Expect(err).NotTo(HaveOccurred())
			Expect(resp.Results[0].Status).To(Equal(sdk.StatusSkipped))
			Expect(site.requested).To(BeEmpty())
		})

		It("tries again later when it can't compare the versions", func() {
			site.publish(image, "Tool.app next "+team+" yes\n")
			site.requested = nil
			for range 2 {
				opened := strings.Count(log(), "hdiutil attach")
				resp, err := send(plugin, sdk.CommandUpgrade, "", tool)
				Expect(err).NotTo(HaveOccurred())
				Expect(resp.Results[0].Status).To(Equal(sdk.StatusSkipped))
				Expect(strings.Count(log(), "hdiutil attach")).To(Equal(opened + 1))
			}
			Expect(site.requested).To(ContainElements(sums, sums))
			Expect(strings.Count(strings.Join(site.requested, "\n"), image)).To(Equal(1))
			Expect(installed()).To(Equal("2.0"))
		})

		It("puts the old version back when the new one can't be moved into place", func() {
			flag("unmovable", "")
			site.publish(image, "Tool.app 2.1 "+team+" yes\n")
			_, err := send(plugin, sdk.CommandUpgrade, "", tool)
			Expect(err).To(HaveOccurred())
			Expect(installed()).To(Equal("2.0"))
			onlyApp("Tool.app")
		})

		It("keeps the old version when the new one can't be copied", func() {
			flag("full", "")
			site.publish(image, "Tool.app 2.1 "+team+" yes\n")
			_, err := send(plugin, sdk.CommandUpgrade, "", tool)
			Expect(err).To(HaveOccurred())
			Expect(installed()).To(Equal("2.0"))
			onlyApp("Tool.app")
		})

		DescribeTable("changes nothing while the application runs", func(command string) {
			flag("processes", "/sbin/launchd\n"+filepath.Join(apps, "Tool.app", "Contents", "MacOS", "Tool")+"\n")
			site.publish(image, "Tool.app 2.1 "+team+" yes\n")
			site.requested = nil
			_, err := send(plugin, command, "", tool)
			Expect(err).To(MatchError(ContainSubstring("quit it")))
			Expect(installed()).To(Equal("2.0"))
			Expect(site.requested).NotTo(ContainElement(image))
		},
			Entry("upgrade", sdk.CommandUpgrade),
			Entry("uninstall", sdk.CommandUninstall),
		)

		It("leaves an application with somebody else's signature alone", func() {
			Expect(os.WriteFile(filepath.Join(apps, "Tool.app", "team"), []byte("ZZZZZ99999\n"), 0o600)).To(Succeed())
			_, err := send(plugin, sdk.CommandUninstall, "", tool)
			Expect(err).To(MatchError(ContainSubstring("leaves it alone")))
			onlyApp("Tool.app")
		})

		It("removes it and forgets the download", func() {
			resp, err := send(plugin, sdk.CommandUninstall, "", tool)
			Expect(err).NotTo(HaveOccurred())
			Expect(resp.Results[0].Status).To(Equal(sdk.StatusRemoved))
			onlyApp()
			_, recorded, err := sdk.InstalledArtifactPin(pluginName, tool.record())
			Expect(err).NotTo(HaveOccurred())
			Expect(recorded).To(BeFalse())
			resp, err = send(plugin, sdk.CommandUninstall, "", tool)
			Expect(err).NotTo(HaveOccurred())
			Expect(resp.Results[0].Status).To(Equal(sdk.StatusNotInstalled))
		})
	})

	Context("with an application from elsewhere", func() {
		BeforeEach(func() {
			install()
			Expect(sdk.ForgetArtifactPin(pluginName, tool.record())).To(Succeed())
			site.publish(image, "Tool.app 3.0 "+team+" yes\n")
			site.requested = nil
		})

		It("does not upgrade it", func() {
			resp, err := send(plugin, sdk.CommandUpgrade, "", tool)
			Expect(err).NotTo(HaveOccurred())
			Expect(resp.Results[0].Status).To(Equal(sdk.StatusSkipped))
			Expect(site.requested).To(BeEmpty())
			plan, err := describe(plugin, sdk.CommandUpgrade, "", tool)
			Expect(err).NotTo(HaveOccurred())
			Expect(plan.AlreadySatisfied).To(BeTrue())
			Expect(plan.Notes).To(ConsistOf(ContainSubstring("did not install Tool")))
		})

		It("leaves it to Homebrew when Homebrew installed it", func() {
			cask := filepath.Join(state, "Caskroom", "tool-desktop", "2.0")
			Expect(os.MkdirAll(cask, 0o755)).To(Succeed())
			Expect(os.Symlink(filepath.Join(apps, "Tool.app"), filepath.Join(cask, "Tool.app"))).To(Succeed())
			_, err := send(plugin, sdk.CommandUninstall, "", tool)
			Expect(err).To(MatchError(ContainSubstring("brew uninstall --cask tool-desktop")))
			onlyApp("Tool.app")
			resp, err := send(plugin, sdk.CommandUpgrade, "", tool)
			Expect(err).NotTo(HaveOccurred())
			Expect(resp.Results[0].Status).To(Equal(sdk.StatusSkipped))

			By("also with characters that mean something in a pattern")
			Expect(os.Rename(filepath.Join(apps, "Tool.app"), filepath.Join(apps, "Tool[1].app"))).To(Succeed())
			Expect(os.Rename(filepath.Join(cask, "Tool.app"), filepath.Join(cask, "Tool[1].app"))).To(Succeed())
			tool.App = "Tool[1].app"
			_, err = send(plugin, sdk.CommandUninstall, "", tool)
			Expect(err).To(MatchError(ContainSubstring("brew uninstall --cask tool-desktop")))
		})
	})

	It("says where a download comes from, how it is checked and who must approve it", func() {
		plan, err := describe(plugin, sdk.CommandInstall, "", tool)
		Expect(err).NotTo(HaveOccurred())
		Expect(plan.Downloads).To(HaveLen(1))
		Expect(plan.Downloads[0].Verification.ChecksumURL).To(Equal(sums))
		Expect(plan.Actions).To(Equal([]sdk.PlannedAction{{Kind: sdk.ActionPackage, Target: "Tool", Scope: sdk.ScopeUser, Detail: "install from the vendor's download"}}))
		Expect(plan.Downloads[0].URL).To(Equal(image))
		Expect(plan.Downloads[0].Detail).To(ContainSubstring(team))
		Expect(plan.Notes).To(BeEmpty())

		readOnly = true
		plan, err = describe(plugin, sdk.CommandInstall, "", tool)
		Expect(err).NotTo(HaveOccurred())
		Expect(plan.Actions[0].Scope).To(Equal(sdk.ScopeSystem))
		Expect(plan.Notes).To(ContainElement(ContainSubstring("administrator rights: this account can't write to")))
		Expect(site.requested).To(BeEmpty())
		onlyApp()
	})

	It("changes nothing in a dry run", func() {
		resp, err := sdktest.RunProvider(context.Background(), plugin, sdktest.NewRequest(sdk.CommandInstall).Item(tool).DryRun(true).Build())
		Expect(err).NotTo(HaveOccurred())
		Expect(resp.Results[0].Status).To(Equal(sdk.StatusPlanned))
		Expect(site.requested).To(BeEmpty())
	})

	It("goes on with the next application when one fails", func() {
		broken := tool
		broken.ID, broken.App = "broken", "Broken.app"
		resp, err := send(plugin, sdk.CommandInstall, "", broken, tool)
		Expect(err).To(HaveOccurred())
		Expect(resp.Results).To(HaveLen(2))
		Expect(resp.Results[1].Status).To(Equal(sdk.StatusInstalled))
	})

	Context("with a .pkg file", func() {
		const signed = `Package "download.pkg":
   Status: signed by a developer certificate issued by Apple for distribution
   Notarization: trusted by the Apple notary service
   Signed with a trusted timestamp on: 2026-12-15 10:00:00 +0000
   Certificate Chain:
    1. Developer ID Installer: Tool Inc. (ABCDE12345)
       Expires: 2030-01-01 00:00:00 +0000
    2. Developer ID Certification Authority
`

		BeforeEach(func() {
			tool.URL, tool.App, tool.PkgID = pkg, "", "com.tool.pkg"
			site.publish(pkg, "1.0")
			flag("signature", signed)
		})

		It("rejects an unsigned package before requesting elevation", func() {
			flag("signature", "Status: no signature")
			_, err := send(plugin, sdk.CommandInstall, "", tool)
			Expect(err).To(MatchError(ContainSubstring("not signed")))
			Expect(log()).NotTo(ContainSubstring("sudo "))
		})

		It("runs Apple's installer as an administrator and reads its receipt", func() {
			resp, err := send(plugin, sdk.CommandInstall, "", tool)
			Expect(err).NotTo(HaveOccurred())
			Expect(resp.Results[0].Version).To(Equal("1.0"))
			Expect(log()).To(And(ContainSubstring("sudo -n -- /bin/sh -c"), MatchRegexp(`installer -pkg /var/tmp/devex\.\S+\.pkg -target /\n`)))

			site.publish(pkg, "1.1")
			resp, err = send(plugin, sdk.CommandUpgrade, "", tool)
			Expect(err).NotTo(HaveOccurred())
			Expect(resp.Results[0].Status).To(Equal(sdk.StatusUpgraded))
			Expect(resp.Results[0].Version).To(Equal("1.1"))

			_, err = send(plugin, sdk.CommandUninstall, "", tool)
			Expect(err).To(MatchError(ContainSubstring("no uninstaller")))
			_, err = describe(plugin, sdk.CommandUninstall, "", tool)
			Expect(err).To(MatchError(ContainSubstring("no uninstaller")))
		})

		It("installs nothing when the administrator's copy is another file", func() {
			flag("swapped", "")
			_, err := send(plugin, sdk.CommandInstall, "", tool)
			Expect(err).To(MatchError(ContainSubstring("another program changed the download")))
			Expect(log()).NotTo(ContainSubstring("installer -pkg /"))
		})

		It("installs nothing when the administrator's copy has another signer", func() {
			flag("signature-of-copy", strings.Replace(signed, "ABCDE12345", "ZZZZZ99999", 1))
			_, err := send(plugin, sdk.CommandInstall, "", tool)
			Expect(err).To(MatchError(ContainSubstring("the download is not signed by Apple team ABCDE12345")))
			Expect(log()).NotTo(ContainSubstring("installer -pkg /"))
		})

		It("installs a package that chooses an account only for the one that runs DevEx", func() {
			chosen, err := os.CreateTemp("/var/tmp", ".devex-test-*")
			Expect(err).NotTo(HaveOccurred())
			Expect(chosen.Close()).To(Succeed())
			DeferCleanup(os.RemoveAll, chosen.Name())
			tool.AccountFile, tool.AccountKey = chosen.Name(), "TOOL_USER"
			GinkgoT().Setenv("CHOSEN", tool.AccountFile)
			Expect(os.Remove(tool.AccountFile)).To(Succeed())
			install := func() error {
				_, err := send(plugin, sdk.CommandInstall, "", tool)
				return err
			}
			flag("screen", "somebody-else\n")
			Expect(install()).To(MatchError(ContainSubstring("set itself up for another account than " + accountName())))
			flag("screen", accountName()+"\n")
			Expect(os.WriteFile(tool.AccountFile, nil, 0o600)).To(Succeed())
			requested := len(site.requested)
			Expect(install()).To(MatchError(ContainSubstring(tool.AccountFile + " already chooses an account")))
			Expect(log()).NotTo(ContainSubstring("installer -pkg /"))
			_, err = describe(plugin, sdk.CommandInstall, "", tool)
			Expect(err).To(MatchError(ContainSubstring("already chooses an account")))
			Expect(site.requested).To(HaveLen(requested), "before the download")
			Expect(os.Remove(tool.AccountFile)).To(Succeed())
			for _, target := range []string{"/dev/null", state} {
				flag("races", target)
				Expect(install()).NotTo(Succeed(), "a link that another program made after the check")
				Expect(log()).NotTo(ContainSubstring("installer -pkg /"))
				Expect(os.Readlink(tool.AccountFile)).To(Equal(target))
				Expect(os.Remove(tool.AccountFile)).To(Succeed())
			}
			Expect(os.Remove(filepath.Join(state, "races"))).To(Succeed())
			Expect(install()).To(Succeed())
			Expect(log()).To(ContainSubstring("installer -pkg /"))
			pinned := filepath.Join(state, "pinned")
			Expect(os.ReadFile(pinned)).To(ContainSubstring("<key>TOOL_USER</key><string>" + accountName() + "</string>"))
			info, err := os.Stat(pinned)
			Expect(err).NotTo(HaveOccurred())
			Expect(info.Mode().Perm()).To(Equal(os.FileMode(0o600)))
			Expect(os.ReadFile(filepath.Join(state, "names"))).To(BeEquivalentTo("1\n"))
			Expect(tool.AccountFile).NotTo(BeAnExistingFile())
			flag("managed", "")
			Expect(os.Remove(filepath.Join(state, "receipt"))).To(Succeed())
			Expect(install()).To(Succeed())
			Expect(os.ReadFile(tool.AccountFile)).To(BeEquivalentTo("managed\n"))
		})

		DescribeTable("stops when nobody can be asked for an administrator", func(unattended, file, content, message string) {
			GinkgoT().Setenv("DEVEX_UNATTENDED", unattended)
			GinkgoT().Setenv("CI", "")
			flag(file, content)
			_, err := send(plugin, sdk.CommandInstall, "", tool)
			Expect(err).To(MatchError(ContainSubstring(message)))
			if unattended == "" {
				Expect(site.requested).To(BeEmpty())
			}
		},
			Entry("over ssh", "", "session", "Background\n", "can't ask for one in this session"),
			Entry("unattended, when sudo needs a password", "1", "no-sudo", "", "this run can't ask for one"),
		)

		It("asks in tmux started on the Mac's own screen, but not in another session", func() {
			GinkgoT().Setenv("DEVEX_UNATTENDED", "")
			GinkgoT().Setenv("CI", "")
			flag("session", "Background\n")
			flag("gui", "100035")
			_, err := send(plugin, sdk.CommandInstall, "", tool)
			Expect(err).To(MatchError(ContainSubstring("can't ask for one in this session")))
			flag("gui", "100002")
			_, err = send(plugin, sdk.CommandInstall, "", tool)
			Expect(err).NotTo(HaveOccurred())
		})

		It("asks again when macOS has no answer about notarization yet", func() {
			flag("offline", "")
			_, err := send(plugin, sdk.CommandInstall, "", tool)
			Expect(err).NotTo(HaveOccurred())
			Expect(log()).To(ContainSubstring("installer -pkg /"))
		})

		DescribeTable("refuses another signature", func(old, replacement, message string) {
			flag("signature", strings.Replace(signed, old, replacement, 1))
			_, err := send(plugin, sdk.CommandInstall, "", tool)
			Expect(err).To(MatchError(ContainSubstring(message)))
			Expect(log()).NotTo(ContainSubstring("installer -pkg /"))
		},
			Entry("another team", "ABCDE12345", "ZZZZZ99999", "not signed by Apple team"),
			Entry("no word about notarization", "   Notarization: trusted by the Apple notary service\n", "", "macOS did not confirm Apple's notarization"),
			Entry("another word about notarization", "trusted by the Apple notary service", "unknown", "not signed by Apple team"),
			Entry("a certificate of its own", "signed by a developer certificate issued by Apple for distribution", "signed by untrusted certificate", "not signed by Apple team"),
			Entry("an application certificate", "Developer ID Installer", "Developer ID Application", "not signed by Apple team"),
		)

		It("refuses a package that holds something else", func() {
			tool.PkgID = "com.other.pkg"
			_, err := send(plugin, sdk.CommandInstall, "", tool)
			Expect(err).To(MatchError(ContainSubstring("installs com.tool.pkg")))
		})
	})
})
