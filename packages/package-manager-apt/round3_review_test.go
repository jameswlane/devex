package main_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"time"

	"github.com/ProtonMail/go-crypto/openpgp"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	main "github.com/jameswlane/devex/packages/package-manager-apt"
	sdk "github.com/jameswlane/devex/packages/plugin-sdk"
	"github.com/jameswlane/devex/packages/plugin-sdk/sdktest"
	"github.com/jameswlane/devex/packages/plugin-sdk/sdktest/testhost"
)

var _ = Describe("APT plugin round-3 review fixes (A, B, D, E, H)", func() {
	var (
		keyA, keyB *openpgp.Entity
		server     *httptest.Server
		etcDir     string
		listsDir   string
		plugin     *main.APTInstaller
		recorder   *sdktest.Recorder
		now        time.Time
	)

	BeforeEach(func() {
		keyA, keyB = testGPGKey("r3VendorA"), testGPGKey("r3VendorB")
		server = httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch r.URL.Path {
			case "/key-a.asc":
				_, _ = w.Write(armoredKeyring(keyA))
			case "/key-b.asc":
				_, _ = w.Write(armoredKeyring(keyB))
			default:
				http.NotFound(w, r)
			}
		}))
		DeferCleanup(server.Close)

		recorder = sdktest.NewRecorder(GinkgoT(), "apt", "apt-get", "dpkg-query", "install", "rm", "debconf-set-selections")
		simulateInstallAndRm()

		etcDir = filepath.Join(GinkgoT().TempDir(), "apt")
		listsDir = filepath.Join(GinkgoT().TempDir(), "lists")
		Expect(os.MkdirAll(etcDir, 0o755)).To(Succeed())
		Expect(os.MkdirAll(listsDir, 0o755)).To(Succeed())

		now = time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)
		plugin = main.NewAPTPlugin()
		plugin.SetAPTEtcDir(etcDir)
		plugin.SetListsDir(listsDir)
		plugin.SetHTTPClient(server.Client())
		plugin.SetNow(func() time.Time { return now })
	})

	Context("Item A (plugin): add-repository without sources, explicit lists payload, and install skip_update safety rule", func() {
		It("accepts add-repository with no sources, reports lists refreshed or fresh, and reports lists failed on update failure", func() {
			// Stale/unpopulated lists -> runs apt-get update once and reports lists=refreshed.
			resp, err := sdktest.RunProvider(context.Background(), plugin, sdktest.NewRequest("add-repository").
				Items(
					main.APTItem{PackagesItem: sdk.PackagesItem{ID: "jq", Packages: []string{"jq"}}},
					main.APTItem{PackagesItem: sdk.PackagesItem{ID: "ripgrep", Packages: []string{"ripgrep"}}},
				).
				Unattended(true).
				Build())
			Expect(err).NotTo(HaveOccurred())
			Expect(resp.Results).To(HaveLen(2))
			for _, res := range resp.Results {
				Expect(res.Status).To(Equal(sdk.StatusInstalled))
				Expect(string(res.Data)).To(Equal(`{"lists":"refreshed"}`))
			}
			Expect(recorder.Calls("apt-get")).To(Equal([]sdktest.Call{
				{Args: []string{"update"}, ElevationRequested: true},
			}))

			// Fresh populated lists -> skips apt-get update and reports lists=fresh.
			pkgIndex := filepath.Join(listsDir, "archive.ubuntu.com_ubuntu_dists_noble_main_binary-amd64_Packages")
			Expect(os.WriteFile(pkgIndex, []byte("Package: jq\n"), 0o644)).To(Succeed())
			freshTime := now.Add(-2 * time.Minute)
			Expect(os.Chtimes(listsDir, freshTime, freshTime)).To(Succeed())

			respFresh, err := sdktest.RunProvider(context.Background(), plugin, sdktest.NewRequest("add-repository").
				Item(main.APTItem{PackagesItem: sdk.PackagesItem{ID: "jq", Packages: []string{"jq"}}}).
				Settings(main.APTSettings{ListsMaxAge: "15m"}).
				Unattended(true).
				Build())
			Expect(err).NotTo(HaveOccurred())
			Expect(respFresh.Results).To(HaveLen(1))
			Expect(string(respFresh.Results[0].Data)).To(Equal(`{"lists":"fresh"}`))
			Expect(recorder.Calls("apt-get")).To(HaveLen(1))

			// Failed update -> fails all items and reports lists=failed.
			recorder.Script("apt-get", []string{"update"}, sdktest.Response{ExitCode: 100, Stderr: "E: network down\n"})
			respFail, err := sdktest.RunProvider(context.Background(), plugin, sdktest.NewRequest("add-repository").
				Item(main.APTItem{PackagesItem: sdk.PackagesItem{ID: "jq", Packages: []string{"jq"}}}).
				Settings(main.APTSettings{Update: true}).
				Unattended(true).
				Build())
			Expect(err).To(HaveOccurred())
			Expect(respFail.Results).To(HaveLen(1))
			Expect(respFail.Results[0].Status).To(Equal(sdk.StatusFailed))
			Expect(string(respFail.Results[0].Data)).To(Equal(`{"lists":"failed"}`))
		})

		It("ignores skip_update on install when that install call creates or updates a source file", func() {
			src := main.APTSource{
				Name:           "github-cli",
				URI:            "https://cli.github.com/packages",
				Suites:         []string{"stable"},
				Components:     []string{"main"},
				KeyURL:         server.URL + "/key-a.asc",
				KeyFingerprint: fingerprintOf(keyA),
			}
			writeFakeReleaseIndex(listsDir, src.URI, "stable")
			recorder.Script("dpkg-query", []string{"-W", "-f=${Status}\t${Version}\n", "gh"}, sdktest.Response{Stdout: "install ok installed\t2.65.0\n"})

			resp, err := sdktest.RunProvider(context.Background(), plugin, sdktest.NewRequest(sdk.CommandInstall).
				Item(main.APTItem{
					PackagesItem: sdk.PackagesItem{ID: "GitHub CLI", Packages: []string{"gh"}},
					Sources:      []main.APTSource{src},
				}).
				Settings(main.APTSettings{SkipUpdate: true}).
				Unattended(true).
				Build())
			Expect(err).NotTo(HaveOccurred())
			Expect(resp.Results).To(HaveLen(1))
			Expect(resp.Results[0].Status).To(Equal(sdk.StatusInstalled))
			Expect(recorder.Calls("apt-get")).To(Equal([]sdktest.Call{
				{Args: []string{"update"}, ElevationRequested: true},
				{Args: []string{"install", "-y", "gh"}, ElevationRequested: true},
			}))

			// Second install when source is already present and unchanged honors skip_update.
			recorder.Script("dpkg-query", []string{"-W", "-f=${Status}\t${Version}\n", "gh-extra"}, sdktest.Response{Stdout: "install ok installed\t1.0\n"})
			resp2, err := sdktest.RunProvider(context.Background(), plugin, sdktest.NewRequest(sdk.CommandInstall).
				Item(main.APTItem{
					PackagesItem: sdk.PackagesItem{ID: "GitHub CLI", Packages: []string{"gh-extra"}},
					Sources:      []main.APTSource{src},
				}).
				Settings(main.APTSettings{SkipUpdate: true}).
				Unattended(true).
				Build())
			Expect(err).NotTo(HaveOccurred())
			Expect(resp2.Results[0].Status).To(Equal(sdk.StatusInstalled))
			Expect(recorder.Calls("apt-get")).To(Equal([]sdktest.Call{
				{Args: []string{"update"}, ElevationRequested: true},
				{Args: []string{"install", "-y", "gh"}, ElevationRequested: true},
				{Args: []string{"install", "-y", "gh-extra"}, ElevationRequested: true},
			}))
		})
	})

	Context("Item B: post-refresh release index verification for DevEx-owned sources", func() {
		It("parses apt-get indextargets output (captured from apt 3.3.3)", func() {
			output := "stable\tmain\tmain/binary-amd64/Packages\t/var/lib/apt/lists/deb.gierens.de_dists_stable_main_binary-amd64_Packages\n" +
				"./\t$(COMPONENT)\tPackages\t/var/lib/apt/lists/typora.io_linux_._Packages\n" +
				"\n" +
				"garbage line\n"
			Expect(main.ParseAPTIndexTargets(output)).To(Equal([]main.APTIndexTarget{
				{Release: "stable", Component: "main", MetaKey: "main/binary-amd64/Packages", Filename: "/var/lib/apt/lists/deb.gierens.de_dists_stable_main_binary-amd64_Packages"},
				{Release: "./", Component: "", MetaKey: "Packages", Filename: "/var/lib/apt/lists/typora.io_linux_._Packages"},
			}))
		})

		It("fails only the item whose release index is missing after apt-get update exits 0 and never installs its package", func() {
			goodSrc := main.APTSource{
				Name:           "good-repo",
				URI:            "https://good.example/apt",
				Suites:         []string{"stable"},
				Components:     []string{"main"},
				KeyURL:         server.URL + "/key-a.asc",
				KeyFingerprint: fingerprintOf(keyA),
			}
			missingSrc := main.APTSource{
				Name:           "broken-repo",
				URI:            "https://broken.example/apt",
				Suites:         []string{"stable"},
				Components:     []string{"main"},
				KeyURL:         server.URL + "/key-b.asc",
				KeyFingerprint: fingerprintOf(keyB),
			}
			// Only good-repo has a Release file in the fake lists dir; broken-repo is missing.
			writeFakeReleaseIndex(listsDir, goodSrc.URI, "stable")
			recorder.Script("dpkg-query", []string{"-W", "-f=${Status}\t${Version}\n", "good-pkg"}, sdktest.Response{Stdout: "install ok installed\t1.0\n"})

			resp, err := sdktest.RunProvider(context.Background(), plugin, sdktest.NewRequest(sdk.CommandInstall).
				Items(
					main.APTItem{PackagesItem: sdk.PackagesItem{ID: "GoodApp", Packages: []string{"good-pkg"}}, Sources: []main.APTSource{goodSrc}},
					main.APTItem{PackagesItem: sdk.PackagesItem{ID: "BrokenApp", Packages: []string{"broken-pkg"}}, Sources: []main.APTSource{missingSrc}},
				).
				Unattended(true).
				Build())
			Expect(err).To(HaveOccurred())
			Expect(resp.Results).To(HaveLen(2))

			goodRes, _ := resp.ResultFor("GoodApp")
			Expect(goodRes.Status).To(Equal(sdk.StatusInstalled))

			brokenRes, _ := resp.ResultFor("BrokenApp")
			Expect(brokenRes.Status).To(Equal(sdk.StatusFailed))
			Expect(brokenRes.Error).To(ContainSubstring("APT has no package index for https://broken.example/apt stable; check the repository or your network"))

			// broken-pkg was NEVER passed to apt-get install.
			Expect(recorder.Calls("apt-get")).To(Equal([]sdktest.Call{
				{Args: []string{"update"}, ElevationRequested: true},
				{Args: []string{"install", "-y", "good-pkg"}, ElevationRequested: true},
			}))
		})

		It("verifies flat suite ./ release files in add-repository and fails when absent", func() {
			typoraSrc := main.APTSource{
				Name:           "typora",
				URI:            "https://typora.io/linux",
				Suites:         []string{"./"},
				KeyURL:         server.URL + "/key-a.asc",
				KeyFingerprint: fingerprintOf(keyA),
			}

			// Missing flat release file fails the item in add-repository.
			respFail, err := sdktest.RunProvider(context.Background(), plugin, sdktest.NewRequest("add-repository").
				Item(main.APTItem{PackagesItem: sdk.PackagesItem{ID: "Typora"}, Sources: []main.APTSource{typoraSrc}}).
				Unattended(true).
				Build())
			Expect(err).To(HaveOccurred())
			Expect(respFail.Results[0].Status).To(Equal(sdk.StatusFailed))
			Expect(respFail.Results[0].Error).To(ContainSubstring("APT has no package index for https://typora.io/linux ./; check the repository or your network"))

			// Once typora.io_linux_._InRelease exists, re-running succeeds (even when source is already DevEx-owned).
			writeFakeReleaseIndex(listsDir, typoraSrc.URI, "./")
			respOK, err := sdktest.RunProvider(context.Background(), plugin, sdktest.NewRequest("add-repository").
				Item(main.APTItem{PackagesItem: sdk.PackagesItem{ID: "Typora"}, Sources: []main.APTSource{typoraSrc}}).
				Unattended(true).
				Build())
			Expect(err).NotTo(HaveOccurred())
			Expect(respOK.Results[0].Status).To(Equal(sdk.StatusInstalled))
		})
	})

	Context("Item D: quoted signed-by parsing and keyring retention on source removal failure", func() {
		It("keeps a DevEx-owned keyring when a user .list references it with quoted or comma-separated signed-by, or deb822 has multiple space-separated paths", func() {
			src := main.APTSource{
				Name:           "vendor",
				URI:            "https://vendor.example/apt",
				Suites:         []string{"stable"},
				Components:     []string{"main"},
				KeyURL:         server.URL + "/key-a.asc",
				KeyFingerprint: fingerprintOf(keyA),
			}
			writeFakeReleaseIndex(listsDir, src.URI, "stable")
			_, err := sdktest.RunProvider(context.Background(), plugin, sdktest.NewRequest("add-repository").
				Item(main.APTItem{PackagesItem: sdk.PackagesItem{ID: "VendorApp"}, Sources: []main.APTSource{src}}).
				Settings(main.APTSettings{SkipUpdate: true}).
				Unattended(true).
				Build())
			Expect(err).NotTo(HaveOccurred())

			keyPath := filepath.Join(etcDir, "keyrings", "vendor.gpg")
			sourcePath := filepath.Join(etcDir, "sources.list.d", "vendor.sources")

			// User .list with double-quoted comma-separated signed-by referencing our keyring.
			userList := filepath.Join(etcDir, "sources.list.d", "user-quoted.list")
			Expect(os.WriteFile(userList, []byte(`deb [arch=amd64 signed-by="/etc/apt/keyrings/other.gpg,`+keyPath+`"] https://other.example/apt stable main`+"\n"), 0o644)).To(Succeed())

			rmResp, err := sdktest.RunProvider(context.Background(), plugin, sdktest.NewRequest(sdk.CommandUninstall).
				Item(main.APTItem{PackagesItem: sdk.PackagesItem{ID: "VendorApp", Packages: []string{"vendor-pkg"}}, Sources: []main.APTSource{src}}).
				Unattended(true).
				Build())
			Expect(err).NotTo(HaveOccurred())
			Expect(rmResp.Results[0].Changes).To(ContainElement(sdk.Change{
				Kind:   "apt-keyring",
				Action: "skipped",
				Name:   keyPath,
				Detail: map[string]any{"reason": "referenced"},
			}))
			Expect(sourcePath).NotTo(BeAnExistingFile())
			Expect(keyPath).To(BeAnExistingFile())

			// Also verify individually double-quoted `"a","b"` and single-quoted `'a','b'` forms.
			for _, form := range []struct {
				appID string
				line  string
			}{
				{
					appID: "VendorDoubleQuotedComma",
					line:  `deb [arch=amd64 signed-by="` + keyPath + `","/etc/apt/keyrings/other.gpg"] https://other.example/apt stable main` + "\n",
				},
				{
					appID: "VendorSingleQuotedComma",
					line:  `deb [arch=amd64 signed-by='/etc/apt/keyrings/other.gpg','` + keyPath + `'] https://other.example/apt stable main` + "\n",
				},
			} {
				Expect(os.Remove(userList)).To(Succeed())
				Expect(os.Remove(keyPath)).To(Succeed())
				_, err = sdktest.RunProvider(context.Background(), plugin, sdktest.NewRequest("add-repository").
					Item(main.APTItem{PackagesItem: sdk.PackagesItem{ID: form.appID}, Sources: []main.APTSource{src}}).
					Settings(main.APTSettings{SkipUpdate: true}).
					Unattended(true).
					Build())
				Expect(err).NotTo(HaveOccurred())
				Expect(os.WriteFile(userList, []byte(form.line), 0o644)).To(Succeed())

				rmFormResp, rmErr := sdktest.RunProvider(context.Background(), plugin, sdktest.NewRequest(sdk.CommandUninstall).
					Item(main.APTItem{PackagesItem: sdk.PackagesItem{ID: form.appID, Packages: []string{"vendor-pkg"}}, Sources: []main.APTSource{src}}).
					Unattended(true).
					Build())
				Expect(rmErr).NotTo(HaveOccurred())
				Expect(rmFormResp.Results[0].Changes).To(ContainElement(sdk.Change{
					Kind:   "apt-keyring",
					Action: "skipped",
					Name:   keyPath,
					Detail: map[string]any{"reason": "referenced"},
				}))
				Expect(sourcePath).NotTo(BeAnExistingFile())
				Expect(keyPath).To(BeAnExistingFile())
			}

			// Also verify multi-path deb822 Signed-By.
			Expect(os.Remove(userList)).To(Succeed())
			Expect(os.Remove(keyPath)).To(Succeed())
			_, err = sdktest.RunProvider(context.Background(), plugin, sdktest.NewRequest("add-repository").
				Item(main.APTItem{PackagesItem: sdk.PackagesItem{ID: "VendorApp2"}, Sources: []main.APTSource{src}}).
				Settings(main.APTSettings{SkipUpdate: true}).
				Unattended(true).
				Build())
			Expect(err).NotTo(HaveOccurred())

			deb822Multi := filepath.Join(etcDir, "sources.list.d", "user-multi.sources")
			Expect(os.WriteFile(deb822Multi, []byte("Types: deb\nURIs: https://other2.example/apt\nSuites: stable\nComponents: main\nSigned-By: /etc/apt/keyrings/first.gpg "+keyPath+"\n"), 0o644)).To(Succeed())

			rmResp2, err := sdktest.RunProvider(context.Background(), plugin, sdktest.NewRequest("remove-repository").
				Item(main.APTItem{PackagesItem: sdk.PackagesItem{ID: "VendorApp2"}, Sources: []main.APTSource{src}}).
				Settings(main.APTSettings{SkipUpdate: true}).
				Unattended(true).
				Build())
			Expect(err).NotTo(HaveOccurred())
			Expect(rmResp2.Results[0].Changes).To(ContainElement(sdk.Change{
				Kind:   "apt-keyring",
				Action: "skipped",
				Name:   keyPath,
				Detail: map[string]any{"reason": "referenced"},
			}))
			Expect(keyPath).To(BeAnExistingFile())
		})

		It("keeps the keyring and its owner when removing the .sources file fails so a retry removes both", func() {
			testhost.SkipOnWindows(GinkgoT(), "this drives POSIX file locks and removal through apt paths")
			src := main.APTSource{
				Name:           "retry-repo",
				URI:            "https://retry.example/apt",
				Suites:         []string{"stable"},
				Components:     []string{"main"},
				KeyURL:         server.URL + "/key-a.asc",
				KeyFingerprint: fingerprintOf(keyA),
			}
			writeFakeReleaseIndex(listsDir, src.URI, "stable")
			_, err := sdktest.RunProvider(context.Background(), plugin, sdktest.NewRequest("add-repository").
				Item(main.APTItem{PackagesItem: sdk.PackagesItem{ID: "RetryApp"}, Sources: []main.APTSource{src}}).
				Settings(main.APTSettings{SkipUpdate: true}).
				Unattended(true).
				Build())
			Expect(err).NotTo(HaveOccurred())

			sourcePath := filepath.Join(etcDir, "sources.list.d", "retry-repo.sources")
			keyPath := filepath.Join(etcDir, "keyrings", "retry-repo.gpg")

			// Make the .sources file unreadable so removing it fails before rm runs.
			Expect(os.Chmod(sourcePath, 0o000)).To(Succeed())
			DeferCleanup(func() { _ = os.Chmod(sourcePath, 0o644) })

			failResp, failErr := sdktest.RunProvider(context.Background(), plugin, sdktest.NewRequest("remove-repository").
				Item(main.APTItem{PackagesItem: sdk.PackagesItem{ID: "RetryApp"}, Sources: []main.APTSource{src}}).
				Settings(main.APTSettings{SkipUpdate: true}).
				Unattended(true).
				Build())
			Expect(failErr).To(HaveOccurred())
			Expect(failResp.Results[0].Status).To(Equal(sdk.StatusFailed))
			// Keyring was NOT touched or dropped.
			Expect(keyPath).To(BeAnExistingFile())
			Expect(failResp.Results[0].Changes).To(BeEmpty())

			// Restore permissions and retry: both .sources and .gpg are removed cleanly.
			Expect(os.Chmod(sourcePath, 0o644)).To(Succeed())
			retryResp, retryErr := sdktest.RunProvider(context.Background(), plugin, sdktest.NewRequest("remove-repository").
				Item(main.APTItem{PackagesItem: sdk.PackagesItem{ID: "RetryApp"}, Sources: []main.APTSource{src}}).
				Settings(main.APTSettings{SkipUpdate: true}).
				Unattended(true).
				Build())
			Expect(retryErr).NotTo(HaveOccurred())
			Expect(retryResp.Results[0].Status).To(Equal(sdk.StatusRemoved))
			Expect(sourcePath).NotTo(BeAnExistingFile())
			Expect(keyPath).NotTo(BeAnExistingFile())
		})
	})

	Context("Item E: ownership definition integrity and shared-definition enforcement", func() {
		It("skips with reason modified instead of adopting a new hash when a user edited the file to match the newly rendered content", func() {
			srcV1 := main.APTSource{
				Name:           "adopt-check",
				URI:            "https://adopt.example/apt",
				Suites:         []string{"stable"},
				Components:     []string{"main"},
				Arch:           []string{"amd64"},
				KeyURL:         server.URL + "/key-a.asc",
				KeyFingerprint: fingerprintOf(keyA),
			}
			writeFakeReleaseIndex(listsDir, srcV1.URI, "stable")
			_, err := sdktest.RunProvider(context.Background(), plugin, sdktest.NewRequest("add-repository").
				Item(main.APTItem{PackagesItem: sdk.PackagesItem{ID: "AdoptApp"}, Sources: []main.APTSource{srcV1}}).
				Settings(main.APTSettings{SkipUpdate: true}).
				Unattended(true).
				Build())
			Expect(err).NotTo(HaveOccurred())

			sourcePath := filepath.Join(etcDir, "sources.list.d", "adopt-check.sources")
			keyPath := filepath.Join(etcDir, "keyrings", "adopt-check.gpg")

			// User edits the file on disk to match v2's rendered output (Suites: testing).
			v2Rendered := "Types: deb\nURIs: https://adopt.example/apt\nSuites: testing\nComponents: main\nArchitectures: amd64\nSigned-By: " + keyPath + "\n"
			Expect(os.WriteFile(sourcePath, []byte(v2Rendered), 0o644)).To(Succeed())

			srcV2 := srcV1
			srcV2.Suites = []string{"testing"}
			resp, err := sdktest.RunProvider(context.Background(), plugin, sdktest.NewRequest("add-repository").
				Item(main.APTItem{PackagesItem: sdk.PackagesItem{ID: "AdoptApp"}, Sources: []main.APTSource{srcV2}}).
				Settings(main.APTSettings{SkipUpdate: true}).
				Unattended(true).
				Build())
			Expect(err).NotTo(HaveOccurred())
			Expect(resp.Results[0].Changes).To(ContainElement(sdk.Change{
				Kind:   "apt-source",
				Action: "skipped",
				Name:   sourcePath,
				Detail: map[string]any{"reason": "modified"},
			}))

			// Removing the repo still preserves the user-edited file because DevEx did NOT adopt its hash.
			rmResp, err := sdktest.RunProvider(context.Background(), plugin, sdktest.NewRequest("remove-repository").
				Item(main.APTItem{PackagesItem: sdk.PackagesItem{ID: "AdoptApp"}, Sources: []main.APTSource{srcV2}}).
				Settings(main.APTSettings{SkipUpdate: true}).
				Unattended(true).
				Build())
			Expect(err).NotTo(HaveOccurred())
			Expect(rmResp.Results[0].Changes).To(ContainElement(sdk.Change{
				Kind:   "apt-source",
				Action: "skipped",
				Name:   sourcePath,
				Detail: map[string]any{"reason": "modified"},
			}))
			Expect(sourcePath).To(BeAnExistingFile())
		})

		It("enforces shared source and keyring definitions even when files are modified or deleted from disk", func() {
			srcA := main.APTSource{
				Name:           "shared-def",
				URI:            "https://shared.example/apt",
				Suites:         []string{"stable"},
				Components:     []string{"main"},
				Arch:           []string{"amd64"},
				KeyURL:         server.URL + "/key-a.asc",
				KeyFingerprint: fingerprintOf(keyA),
			}
			writeFakeReleaseIndex(listsDir, srcA.URI, "stable")
			_, err := sdktest.RunProvider(context.Background(), plugin, sdktest.NewRequest("add-repository").
				Item(main.APTItem{PackagesItem: sdk.PackagesItem{ID: "AppA"}, Sources: []main.APTSource{srcA}}).
				Settings(main.APTSettings{SkipUpdate: true}).
				Unattended(true).
				Build())
			Expect(err).NotTo(HaveOccurred())

			sourcePath := filepath.Join(etcDir, "sources.list.d", "shared-def.sources")
			keyPath := filepath.Join(etcDir, "keyrings", "shared-def.gpg")

			// Case 1: User edits shared-def.sources; AppB with a different suite must still fail.
			Expect(os.WriteFile(sourcePath, []byte("# user custom edit\n"), 0o644)).To(Succeed())
			srcDifferentSuite := srcA
			srcDifferentSuite.Suites = []string{"unstable"}
			respMod, err := sdktest.RunProvider(context.Background(), plugin, sdktest.NewRequest("add-repository").
				Item(main.APTItem{PackagesItem: sdk.PackagesItem{ID: "AppB"}, Sources: []main.APTSource{srcDifferentSuite}}).
				Settings(main.APTSettings{SkipUpdate: true}).
				Unattended(true).
				Build())
			Expect(err).To(HaveOccurred())
			Expect(respMod.Results[0].Status).To(Equal(sdk.StatusFailed))
			Expect(respMod.Results[0].Error).To(ContainSubstring("conflicts with existing DevEx-owned source"))

			// Case 2: Delete shared-def.gpg from disk; AppB with a DIFFERENT fingerprint must fail and not recreate it.
			Expect(os.Remove(keyPath)).To(Succeed())
			srcDifferentKey := srcA
			srcDifferentKey.KeyURL = server.URL + "/key-b.asc"
			srcDifferentKey.KeyFingerprint = fingerprintOf(keyB)
			respBadKey, err := sdktest.RunProvider(context.Background(), plugin, sdktest.NewRequest("add-repository").
				Item(main.APTItem{PackagesItem: sdk.PackagesItem{ID: "AppB"}, Sources: []main.APTSource{srcDifferentKey}}).
				Settings(main.APTSettings{SkipUpdate: true}).
				Unattended(true).
				Build())
			Expect(err).To(HaveOccurred())
			Expect(respBadKey.Results[0].Status).To(Equal(sdk.StatusFailed))
			Expect(respBadKey.Results[0].Error).To(ContainSubstring("conflicts with existing DevEx-owned"))
			Expect(keyPath).NotTo(BeAnExistingFile())

			// Case 3: AppC with the SAME recorded fingerprint recreates the missing shared keyring.
			respSameKey, err := sdktest.RunProvider(context.Background(), plugin, sdktest.NewRequest("add-repository").
				Item(main.APTItem{PackagesItem: sdk.PackagesItem{ID: "AppC"}, Sources: []main.APTSource{srcA}}).
				Settings(main.APTSettings{SkipUpdate: true}).
				Unattended(true).
				Build())
			Expect(err).NotTo(HaveOccurred())
			Expect(respSameKey.Results[0].Status).To(Equal(sdk.StatusInstalled))
			Expect(keyPath).To(BeAnExistingFile())
		})
	})

	Context("Item H: add-repository validates debconf before writing any file", func() {
		It("writes no source or keyring for an item with an invalid or unknown-type debconf line while valid items succeed", func() {
			badItemSrc := main.APTSource{
				Name:           "bad-debconf",
				URI:            "https://bad-debconf.example/apt",
				Suites:         []string{"stable"},
				Components:     []string{"main"},
				KeyURL:         server.URL + "/key-a.asc",
				KeyFingerprint: fingerprintOf(keyA),
			}
			unknownTypeSrc := main.APTSource{
				Name:           "unknown-type-debconf",
				URI:            "https://unknown-type.example/apt",
				Suites:         []string{"stable"},
				Components:     []string{"main"},
				KeyURL:         server.URL + "/key-a.asc",
				KeyFingerprint: fingerprintOf(keyA),
			}
			badBoolSrc := main.APTSource{
				Name:           "bad-bool-debconf",
				URI:            "https://bad-bool.example/apt",
				Suites:         []string{"stable"},
				Components:     []string{"main"},
				KeyURL:         server.URL + "/key-a.asc",
				KeyFingerprint: fingerprintOf(keyA),
			}
			goodItemSrc := main.APTSource{
				Name:           "good-debconf",
				URI:            "https://good-debconf.example/apt",
				Suites:         []string{"stable"},
				Components:     []string{"main"},
				KeyURL:         server.URL + "/key-b.asc",
				KeyFingerprint: fingerprintOf(keyB),
			}
			writeFakeReleaseIndex(listsDir, goodItemSrc.URI, "stable")

			resp, err := sdktest.RunProvider(context.Background(), plugin, sdktest.NewRequest("add-repository").
				Items(
					main.APTItem{
						PackagesItem: sdk.PackagesItem{ID: "BadDebconfApp", Packages: []string{"bad"}},
						Sources:      []main.APTSource{badItemSrc},
						Debconf:      []string{"incomplete-line"},
					},
					main.APTItem{
						PackagesItem: sdk.PackagesItem{ID: "UnknownTypeApp", Packages: []string{"unk"}},
						Sources:      []main.APTSource{unknownTypeSrc},
						Debconf:      []string{"pkg pkg/question invalid value"},
					},
					main.APTItem{
						PackagesItem: sdk.PackagesItem{ID: "BadBoolApp", Packages: []string{"badbool"}},
						Sources:      []main.APTSource{badBoolSrc},
						Debconf:      []string{"pkg pkg/flag boolean yes"},
					},
					main.APTItem{
						PackagesItem: sdk.PackagesItem{ID: "GoodDebconfApp", Packages: []string{"good"}},
						Sources:      []main.APTSource{goodItemSrc},
						Debconf:      []string{"good good/opt boolean false"},
					},
				).
				Unattended(true).
				Build())
			Expect(err).To(HaveOccurred())
			Expect(resp.Results).To(HaveLen(4))

			badRes, _ := resp.ResultFor("BadDebconfApp")
			Expect(badRes.Status).To(Equal(sdk.StatusFailed))
			Expect(badRes.Error).To(ContainSubstring("invalid debconf preseed"))
			Expect(filepath.Join(etcDir, "sources.list.d", "bad-debconf.sources")).NotTo(BeAnExistingFile())
			Expect(filepath.Join(etcDir, "keyrings", "bad-debconf.gpg")).NotTo(BeAnExistingFile())

			unkRes, _ := resp.ResultFor("UnknownTypeApp")
			Expect(unkRes.Status).To(Equal(sdk.StatusFailed))
			Expect(unkRes.Error).To(ContainSubstring(`unsupported type "invalid"`))
			Expect(filepath.Join(etcDir, "sources.list.d", "unknown-type-debconf.sources")).NotTo(BeAnExistingFile())
			Expect(filepath.Join(etcDir, "keyrings", "unknown-type-debconf.gpg")).NotTo(BeAnExistingFile())

			boolRes, _ := resp.ResultFor("BadBoolApp")
			Expect(boolRes.Status).To(Equal(sdk.StatusFailed))
			Expect(boolRes.Error).To(ContainSubstring(`requires value "true" or "false"`))
			Expect(filepath.Join(etcDir, "sources.list.d", "bad-bool-debconf.sources")).NotTo(BeAnExistingFile())
			Expect(filepath.Join(etcDir, "keyrings", "bad-bool-debconf.gpg")).NotTo(BeAnExistingFile())

			goodRes, _ := resp.ResultFor("GoodDebconfApp")
			Expect(goodRes.Status).To(Equal(sdk.StatusInstalled))
			Expect(filepath.Join(etcDir, "sources.list.d", "good-debconf.sources")).To(BeAnExistingFile())
		})
	})
})
