package main_test

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync"
	"time"

	"github.com/ProtonMail/go-crypto/openpgp"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	main "github.com/jameswlane/devex/packages/package-manager-apt"
	sdk "github.com/jameswlane/devex/packages/plugin-sdk"
	"github.com/jameswlane/devex/packages/plugin-sdk/sdktest"
	"github.com/jameswlane/devex/packages/plugin-sdk/sdktest/testhost"
)

var _ = Describe("APT plugin review fixes (validation, safety, ownership, cleanup, pins)", func() {
	var (
		keyA, keyB *openpgp.Entity
		server     *httptest.Server
		etcDir     string
		listsDir   string
		ownPath    string
		plugin     *main.APTInstaller
		recorder   *sdktest.Recorder
		now        time.Time
	)

	BeforeEach(func() {
		keyA, keyB = testGPGKey("vendorA"), testGPGKey("vendorB")
		server = httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch r.URL.Path {
			case "/key-a.asc":
				_, _ = w.Write(armoredKeyring(keyA))
			case "/pks/lookup":
				if r.URL.RawQuery != "op=get&search=0x6ADA59DE" {
					http.NotFound(w, r)
					return
				}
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

		tmp := GinkgoT().TempDir()
		etcDir = filepath.Join(tmp, "apt")
		listsDir = filepath.Join(tmp, "lists")
		ownPath = filepath.Join(tmp, "data", "ownership.json")
		Expect(os.MkdirAll(etcDir, 0o755)).To(Succeed())
		Expect(os.MkdirAll(listsDir, 0o755)).To(Succeed())

		now = time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)
		plugin = main.NewAPTPlugin()
		plugin.SetAPTEtcDir(etcDir)
		plugin.SetListsDir(listsDir)
		plugin.SetOwnershipPath(ownPath)
		plugin.SetHTTPClient(server.Client())
		plugin.SetNow(func() time.Time { return now })
	})

	Context("Item 2: deb822 components/flat-suite rules and duplicate DevEx URIs", func() {
		It("requires components for non-flat suites and forbids components for flat suites ending in /", func() {
			base := main.APTSource{
				Name:           "example",
				URI:            "https://example.test/apt",
				KeyURL:         server.URL + "/key-a.asc",
				KeyFingerprint: fingerprintOf(keyA),
			}

			nonFlatNoComp := base
			nonFlatNoComp.Suites = []string{"stable"}
			Expect(plugin.ValidateAPTSource(nonFlatNoComp)).To(MatchError(ContainSubstring("components cannot be empty")))

			flatWithComp := base
			flatWithComp.Suites = []string{"./"}
			flatWithComp.Components = []string{"main"}
			Expect(plugin.ValidateAPTSource(flatWithComp)).To(MatchError(ContainSubstring("components must be empty")))

			mixedSuites := base
			mixedSuites.Suites = []string{"stable", "./"}
			mixedSuites.Components = []string{"main"}
			Expect(plugin.ValidateAPTSource(mixedSuites)).To(MatchError(ContainSubstring("cannot mix flat suites")))

			flatNoComp := base
			flatNoComp.Suites = []string{"./"}
			Expect(plugin.ValidateAPTSource(flatNoComp)).To(Succeed())
		})

		It("fails an item whose source duplicates a DevEx-owned URI+suite under a different name (both in-batch and on-disk)", func() {
			recorder.Script("dpkg-query", []string{"-W", "-f=${Status}\t${Version}\n", "pkg-a"}, sdktest.Response{Stdout: "install ok installed\t1.0\n"})
			recorder.Script("dpkg-query", []string{"-W", "-f=${Status}\t${Version}\n", "pkg-b"}, sdktest.Response{Stdout: "install ok installed\t1.0\n"})

			srcA := main.APTSource{
				Name:           "vendor-a",
				URI:            "https://packages.vendor.example/apt/",
				Suites:         []string{"stable"},
				Components:     []string{"main"},
				KeyURL:         server.URL + "/key-a.asc",
				KeyFingerprint: fingerprintOf(keyA),
			}
			writeFakeReleaseIndex(listsDir, srcA.URI, "stable")
			srcB := main.APTSource{
				Name:           "vendor-b",
				URI:            "https://PACKAGES.VENDOR.EXAMPLE/apt",
				Suites:         []string{"stable", "testing"},
				Components:     []string{"main"},
				KeyURL:         server.URL + "/key-b.asc",
				KeyFingerprint: fingerprintOf(keyB),
			}

			// In-batch duplicate: AppA succeeds, AppB fails before writing vendor-b files.
			resp, err := sdktest.RunProvider(context.Background(), plugin, sdktest.NewRequest(sdk.CommandInstall).
				Items(
					main.APTItem{PackagesItem: sdk.PackagesItem{ID: "AppA", Packages: []string{"pkg-a"}}, Sources: []main.APTSource{srcA}},
					main.APTItem{PackagesItem: sdk.PackagesItem{ID: "AppB", Packages: []string{"pkg-b"}}, Sources: []main.APTSource{srcB}},
				).
				Unattended(true).
				Build())
			Expect(err).To(HaveOccurred())
			resA, _ := resp.ResultFor("AppA")
			Expect(resA.Status).To(Equal(sdk.StatusInstalled))
			resB, _ := resp.ResultFor("AppB")
			Expect(resB.Status).To(Equal(sdk.StatusFailed))
			Expect(resB.Error).To(ContainSubstring(`duplicates DevEx source "vendor-a"`))
			Expect(resB.Error).To(ContainSubstring("use the same name"))
			Expect(filepath.Join(etcDir, "sources.list.d", "vendor-b.sources")).NotTo(BeAnExistingFile())
			Expect(filepath.Join(etcDir, "keyrings", "vendor-b.gpg")).NotTo(BeAnExistingFile())

			// On-disk duplicate on a later call: vendor-c duplicates already-written DevEx-owned vendor-a.
			srcC := srcB
			srcC.Name = "vendor-c"
			resp2, err2 := sdktest.RunProvider(context.Background(), plugin, sdktest.NewRequest("add-repository").
				Item(main.APTItem{PackagesItem: sdk.PackagesItem{ID: "AppC"}, Sources: []main.APTSource{srcC}}).
				Settings(main.APTSettings{SkipUpdate: true}).
				Unattended(true).
				Build())
			Expect(err2).To(HaveOccurred())
			Expect(resp2.Results).To(HaveLen(1))
			Expect(resp2.Results[0].Status).To(Equal(sdk.StatusFailed))
			Expect(resp2.Results[0].Error).To(ContainSubstring(`duplicates DevEx source "vendor-a"`))
			Expect(filepath.Join(etcDir, "sources.list.d", "vendor-c.sources")).NotTo(BeAnExistingFile())
		})
	})

	Context("Item 3: pre-existing keyring fingerprint verification", func() {
		It("fails and writes no source when a pre-existing unowned keyring does not match the pinned fingerprint", func() {
			keyringsDir := filepath.Join(etcDir, "keyrings")
			Expect(os.MkdirAll(keyringsDir, 0o755)).To(Succeed())
			keyPath := filepath.Join(keyringsDir, "vendor.gpg")
			var wrongBuf bytes.Buffer
			Expect(keyB.Serialize(&wrongBuf)).To(Succeed())
			Expect(os.WriteFile(keyPath, wrongBuf.Bytes(), 0o644)).To(Succeed())

			src := main.APTSource{
				Name:           "vendor",
				URI:            "https://vendor.example/apt",
				Suites:         []string{"stable"},
				Components:     []string{"main"},
				KeyURL:         server.URL + "/key-a.asc",
				KeyFingerprint: fingerprintOf(keyA),
			}

			resp, err := sdktest.RunProvider(context.Background(), plugin, sdktest.NewRequest("add-repository").
				Item(main.APTItem{PackagesItem: sdk.PackagesItem{ID: "VendorApp"}, Sources: []main.APTSource{src}}).
				Settings(main.APTSettings{SkipUpdate: true}).
				Unattended(true).
				Build())
			Expect(err).To(HaveOccurred())
			Expect(resp.Results).To(HaveLen(1))
			Expect(resp.Results[0].Status).To(Equal(sdk.StatusFailed))
			Expect(resp.Results[0].Error).To(ContainSubstring(keyPath))
			Expect(resp.Results[0].Error).To(ContainSubstring(fingerprintOf(keyA)))

			// Keyring stayed untouched and no .sources file was written.
			Expect(os.ReadFile(keyPath)).To(Equal(wrongBuf.Bytes()))
			Expect(filepath.Join(etcDir, "sources.list.d", "vendor.sources")).NotTo(BeAnExistingFile())
		})
	})

	Context("Item 6: ownership overwrite protection and exclusive flock serialization", func() {
		It("skips replacing a user-modified DevEx-owned source with reason modified", func() {
			srcV1 := main.APTSource{
				Name:           "tool",
				URI:            "https://tool.example/apt",
				Suites:         []string{"stable"},
				Components:     []string{"main"},
				KeyURL:         server.URL + "/key-a.asc",
				KeyFingerprint: fingerprintOf(keyA),
			}
			writeFakeReleaseIndex(listsDir, srcV1.URI, "stable")
			_, err := sdktest.RunProvider(context.Background(), plugin, sdktest.NewRequest("add-repository").
				Item(main.APTItem{PackagesItem: sdk.PackagesItem{ID: "ToolApp"}, Sources: []main.APTSource{srcV1}}).
				Settings(main.APTSettings{SkipUpdate: true}).
				Unattended(true).
				Build())
			Expect(err).NotTo(HaveOccurred())

			sourcePath := filepath.Join(etcDir, "sources.list.d", "tool.sources")
			userEdited := []byte("Types: deb\nURIs: https://tool.example/apt\nSuites: stable\nComponents: main\n# user edit\n")
			Expect(os.WriteFile(sourcePath, userEdited, 0o644)).To(Succeed())

			srcV2 := srcV1
			srcV2.Suites = []string{"testing"}
			resp, err := sdktest.RunProvider(context.Background(), plugin, sdktest.NewRequest("add-repository").
				Item(main.APTItem{PackagesItem: sdk.PackagesItem{ID: "ToolApp"}, Sources: []main.APTSource{srcV2}}).
				Settings(main.APTSettings{SkipUpdate: true}).
				Unattended(true).
				Build())
			Expect(err).NotTo(HaveOccurred())
			Expect(resp.Results).To(HaveLen(1))
			Expect(resp.Results[0].Changes).To(ContainElement(sdk.Change{
				Kind:   "apt-source",
				Action: "skipped",
				Name:   sourcePath,
				Detail: map[string]any{"reason": "modified"},
			}))
			Expect(os.ReadFile(sourcePath)).To(Equal(userEdited))
		})

		It("fails an item whose rendered source conflicts with another owner's DevEx-owned file under the same name", func() {
			srcA := main.APTSource{
				Name:           "shared",
				URI:            "https://shared.example/apt",
				Suites:         []string{"stable"},
				Components:     []string{"main"},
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

			sourcePath := filepath.Join(etcDir, "sources.list.d", "shared.sources")
			originalBytes, err := os.ReadFile(sourcePath)
			Expect(err).NotTo(HaveOccurred())

			srcB := srcA
			srcB.Suites = []string{"unstable"}
			resp, err := sdktest.RunProvider(context.Background(), plugin, sdktest.NewRequest("add-repository").
				Item(main.APTItem{PackagesItem: sdk.PackagesItem{ID: "AppB"}, Sources: []main.APTSource{srcB}}).
				Settings(main.APTSettings{SkipUpdate: true}).
				Unattended(true).
				Build())
			Expect(err).To(HaveOccurred())
			Expect(resp.Results).To(HaveLen(1))
			Expect(resp.Results[0].Status).To(Equal(sdk.StatusFailed))
			Expect(resp.Results[0].Error).To(ContainSubstring("conflicts with existing DevEx-owned source"))
			Expect(os.ReadFile(sourcePath)).To(Equal(originalBytes))
		})

		It("serializes concurrent ownership updates via flock without losing owners", func() {
			testhost.SkipOnWindows(GinkgoT(), "this drives POSIX file locks and removal through apt paths")
			sharedSrc := main.APTSource{
				Name:           "concurrent",
				URI:            "https://concurrent.example/apt",
				Suites:         []string{"stable"},
				Components:     []string{"main"},
				KeyURL:         server.URL + "/key-a.asc",
				KeyFingerprint: fingerprintOf(keyA),
			}
			writeFakeReleaseIndex(listsDir, sharedSrc.URI, "stable")

			var wg sync.WaitGroup
			apps := []string{"App1", "App2", "App3", "App4"}
			errs := make([]error, len(apps))
			for i, appName := range apps {
				wg.Add(1)
				go func(idx int, name string) {
					defer wg.Done()
					p := main.NewAPTPlugin()
					p.SetAPTEtcDir(etcDir)
					p.SetListsDir(listsDir)
					p.SetOwnershipPath(ownPath)
					p.SetHTTPClient(server.Client())
					_, runErr := sdktest.RunProvider(context.Background(), p, sdktest.NewRequest("add-repository").
						Item(main.APTItem{PackagesItem: sdk.PackagesItem{ID: name}, Sources: []main.APTSource{sharedSrc}}).
						Settings(main.APTSettings{SkipUpdate: true}).
						Unattended(true).
						Build())
					errs[idx] = runErr
				}(i, appName)
			}
			wg.Wait()
			for _, runErr := range errs {
				Expect(runErr).NotTo(HaveOccurred())
			}

			Expect(ownPath + ".lock").To(BeAnExistingFile())
			raw, err := os.ReadFile(ownPath)
			Expect(err).NotTo(HaveOccurred())
			var state struct {
				Files map[string]struct {
					Owners []string `json:"owners"`
				} `json:"files"`
			}
			Expect(json.Unmarshal(raw, &state)).To(Succeed())
			sourcePath := filepath.Join(etcDir, "sources.list.d", "concurrent.sources")
			Expect(state.Files[sourcePath].Owners).To(ConsistOf("app1", "app2", "app3", "app4"))
		})
	})

	Context("Item 7 (plugin): shared apt-get update failure marks every item failed", func() {
		It("marks every item in add-repository failed when apt-get update fails", func() {
			recorder.Script("apt-get", []string{"update"}, sdktest.Response{ExitCode: 100, Stderr: "E: Failed to fetch\n"})
			srcA := main.APTSource{
				Name:           "app-a",
				URI:            "https://a.example/apt",
				Suites:         []string{"stable"},
				Components:     []string{"main"},
				KeyURL:         server.URL + "/key-a.asc",
				KeyFingerprint: fingerprintOf(keyA),
			}
			srcB := main.APTSource{
				Name:           "app-b",
				URI:            "https://b.example/apt",
				Suites:         []string{"stable"},
				Components:     []string{"main"},
				KeyURL:         server.URL + "/key-b.asc",
				KeyFingerprint: fingerprintOf(keyB),
			}

			resp, err := sdktest.RunProvider(context.Background(), plugin, sdktest.NewRequest("add-repository").
				Items(
					main.APTItem{PackagesItem: sdk.PackagesItem{ID: "AppA"}, Sources: []main.APTSource{srcA}},
					main.APTItem{PackagesItem: sdk.PackagesItem{ID: "AppB"}, Sources: []main.APTSource{srcB}},
				).
				Unattended(true).
				Build())
			Expect(err).To(HaveOccurred())
			Expect(resp.Results).To(HaveLen(2))
			for _, res := range resp.Results {
				Expect(res.Status).To(Equal(sdk.StatusFailed))
				Expect(res.Error).To(ContainSubstring("failed to update package lists"))
			}
		})
	})

	Context("Item 8: Ulauncher key URL and per-item source/debconf validation", func() {
		It("accepts HTTPS keyserver query URLs with & and fails only the invalid item in a batch", func() {
			recorder.Script("dpkg-query", []string{"-W", "-f=${Status}\t${Version}\n", "ulauncher"}, sdktest.Response{Stdout: "install ok installed\t5.15\n"})
			recorder.Script("dpkg-query", []string{"-W", "-f=${Status}\t${Version}\n", "jq"}, sdktest.Response{Stdout: "install ok installed\t1.7\n"})

			ulauncherSrc := main.APTSource{
				Name:           "ulauncher",
				URI:            "https://ppa.launchpadcontent.net/agornostal/ulauncher/ubuntu",
				Suites:         []string{"noble"},
				Components:     []string{"main"},
				KeyURL:         server.URL + "/pks/lookup?op=get&search=0x6ADA59DE",
				KeyFingerprint: fingerprintOf(keyA),
			}
			writeFakeReleaseIndex(listsDir, ulauncherSrc.URI, "noble")
			badSrc := main.APTSource{
				Name:           "broken",
				URI:            "ftp://bad.example/apt",
				Suites:         []string{"stable"},
				Components:     []string{"main"},
				KeyURL:         server.URL + "/key-a.asc",
				KeyFingerprint: fingerprintOf(keyA),
			}

			resp, err := sdktest.RunProvider(context.Background(), plugin, sdktest.NewRequest(sdk.CommandInstall).
				Items(
					main.APTItem{PackagesItem: sdk.PackagesItem{ID: "Ulauncher", Packages: []string{"ulauncher"}}, Sources: []main.APTSource{ulauncherSrc}},
					main.APTItem{PackagesItem: sdk.PackagesItem{ID: "BrokenApp", Packages: []string{"broken"}}, Sources: []main.APTSource{badSrc}},
					main.APTItem{PackagesItem: sdk.PackagesItem{ID: "jq", Packages: []string{"jq"}}},
				).
				Unattended(true).
				Build())
			Expect(err).To(HaveOccurred())
			Expect(resp.Results).To(HaveLen(3))

			ulRes, _ := resp.ResultFor("Ulauncher")
			Expect(ulRes.Status).To(Equal(sdk.StatusInstalled))
			jqRes, _ := resp.ResultFor("jq")
			Expect(jqRes.Status).To(Equal(sdk.StatusInstalled))
			badRes, _ := resp.ResultFor("BrokenApp")
			Expect(badRes.Status).To(Equal(sdk.StatusFailed))
			Expect(badRes.Error).To(ContainSubstring("must use http or https"))

			// Settings source validation errors stay request-wide.
			_, settingsErr := sdktest.RunProvider(context.Background(), plugin, sdktest.NewRequest(sdk.CommandInstall).
				Item(main.APTItem{PackagesItem: sdk.PackagesItem{ID: "jq", Packages: []string{"jq"}}}).
				Settings(main.APTSettings{Sources: []main.APTSource{badSrc}}).
				Unattended(true).
				Build())
			Expect(settingsErr).To(HaveOccurred())
			Expect(settingsErr.Error()).To(ContainSubstring("invalid settings source"))
		})

		It("reports per-item source validation errors in uninstall without blocking valid sibling items", func() {
			recorder.Script("dpkg-query", []string{"-W", "-f=${Status}\t${Version}\n", "jq"}, sdktest.Response{Stdout: "install ok installed\t1.7\n"})
			resp, err := sdktest.RunProvider(context.Background(), plugin, sdktest.NewRequest(sdk.CommandUninstall).
				Items(
					main.APTItem{PackagesItem: sdk.PackagesItem{ID: "BadApp", Packages: []string{"bad"}}, Sources: []main.APTSource{{Name: "../evil"}}},
					main.APTItem{PackagesItem: sdk.PackagesItem{ID: "jq", Packages: []string{"jq"}}},
				).
				Unattended(true).
				Build())
			Expect(err).To(HaveOccurred())
			badRes, _ := resp.ResultFor("BadApp")
			Expect(badRes.Status).To(Equal(sdk.StatusFailed))
			jqRes, _ := resp.ResultFor("jq")
			Expect(jqRes.Status).To(Equal(sdk.StatusRemoved))
		})
	})

	Context("Item 10: source cleanup retains owner on removal error and parses key references accurately", func() {
		It("retains ownership when file removal fails so a retry can finish", func() {
			testhost.SkipOnWindows(GinkgoT(), "this drives POSIX file locks and removal through apt paths")
			src := main.APTSource{
				Name:           "retry-app",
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

			sourcePath := filepath.Join(etcDir, "sources.list.d", "retry-app.sources")
			// Fail rm on the first attempt.
			recorder.Script("rm", []string{"-f", "--", sourcePath}, sdktest.Response{ExitCode: 1, Stderr: "permission denied"})

			// Replace simulateInstallAndRm temporarily? simulateInstallAndRm runs before prev,
			// so make sourcePath unreadable instead to trigger the read failure path cleanly.
			Expect(os.Chmod(sourcePath, 0o000)).To(Succeed())
			DeferCleanup(func() { _ = os.Chmod(sourcePath, 0o644) })

			failResp, err := sdktest.RunProvider(context.Background(), plugin, sdktest.NewRequest("remove-repository").
				Item(main.APTItem{PackagesItem: sdk.PackagesItem{ID: "RetryApp"}, Sources: []main.APTSource{{Name: "retry-app"}}}).
				Settings(main.APTSettings{SkipUpdate: true}).
				Unattended(true).
				Build())
			Expect(err).To(HaveOccurred())
			Expect(failResp.Results[0].Status).To(Equal(sdk.StatusFailed))

			// Restore readability and clear failed rm script: owner must still be present so retry removes it.
			Expect(os.Chmod(sourcePath, 0o644)).To(Succeed())
			recorder.Script("rm", []string{"-f", "--", sourcePath}, sdktest.Response{ExitCode: 0})

			retryResp, err := sdktest.RunProvider(context.Background(), plugin, sdktest.NewRequest("remove-repository").
				Item(main.APTItem{PackagesItem: sdk.PackagesItem{ID: "RetryApp"}, Sources: []main.APTSource{{Name: "retry-app"}}}).
				Settings(main.APTSettings{SkipUpdate: true}).
				Unattended(true).
				Build())
			Expect(err).NotTo(HaveOccurred())
			Expect(retryResp.Results[0].Status).To(Equal(sdk.StatusRemoved))
			Expect(sourcePath).NotTo(BeAnExistingFile())
		})

		It("matches cleaned Signed-By paths in .list and .sources and ignores inline PGP blocks and substring collisions", func() {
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
			uncleanKeyPath := filepath.Join(etcDir, "keyrings") + "/./vendor.gpg"

			// Another .list file references the unclean equivalent path -> keyring must be kept.
			otherList := filepath.Join(etcDir, "sources.list.d", "other.list")
			Expect(os.WriteFile(otherList, []byte("deb [arch=amd64 signed-by="+uncleanKeyPath+"] https://other.example/apt stable main\n"), 0o644)).To(Succeed())

			rmResp, err := sdktest.RunProvider(context.Background(), plugin, sdktest.NewRequest("remove-repository").
				Item(main.APTItem{PackagesItem: sdk.PackagesItem{ID: "VendorApp"}, Sources: []main.APTSource{{Name: "vendor"}}}).
				Settings(main.APTSettings{SkipUpdate: true}).
				Unattended(true).
				Build())
			Expect(err).NotTo(HaveOccurred())
			Expect(keyPath).To(BeAnExistingFile())
			Expect(rmResp.Results[0].Changes).To(ContainElement(sdk.Change{
				Kind:   "apt-keyring",
				Action: "skipped",
				Name:   keyPath,
				Detail: map[string]any{"reason": "referenced"},
			}))

			// Now replace other.list with a .sources file containing a substring collision + inline PGP key block.
			Expect(os.Remove(otherList)).To(Succeed())
			otherSources := filepath.Join(etcDir, "sources.list.d", "inline.sources")
			Expect(os.WriteFile(otherSources, []byte(
				"Types: deb\nURIs: https://inline.example/apt\nSuites: stable\nComponents: main\n"+
					"# "+keyPath+"\n"+
					"Signed-By:\n -----BEGIN PGP PUBLIC KEY BLOCK-----\n .\n "+keyPath+"\n -----END PGP PUBLIC KEY BLOCK-----\n\n"+
					"Types: deb\nURIs: https://other2.example/apt\nSuites: stable\nComponents: main\n"+
					"Signed-By: "+keyPath+".bak\n",
			), 0o644)).To(Succeed())

			// Re-add and remove a fresh source so keyring is owned again; neither the inline block nor .bak may keep it.
			src2 := src
			src2.Name = "vendor2"
			src2.URI = "https://vendor2.example/apt"
			writeFakeReleaseIndex(listsDir, src2.URI, "stable")
			_, err = sdktest.RunProvider(context.Background(), plugin, sdktest.NewRequest("add-repository").
				Item(main.APTItem{PackagesItem: sdk.PackagesItem{ID: "Vendor2"}, Sources: []main.APTSource{src2}}).
				Settings(main.APTSettings{SkipUpdate: true}).
				Unattended(true).
				Build())
			Expect(err).NotTo(HaveOccurred())

			key2Path := filepath.Join(etcDir, "keyrings", "vendor2.gpg")
			Expect(os.WriteFile(otherSources, []byte(
				"Types: deb\nURIs: https://inline.example/apt\nSuites: stable\nComponents: main\n"+
					"Signed-By:\n -----BEGIN PGP PUBLIC KEY BLOCK-----\n .\n "+key2Path+"\n -----END PGP PUBLIC KEY BLOCK-----\n\n"+
					"Types: deb\nURIs: https://other2.example/apt\nSuites: stable\nComponents: main\n"+
					"Signed-By: "+key2Path+".bak\n",
			), 0o644)).To(Succeed())

			rm2Resp, err := sdktest.RunProvider(context.Background(), plugin, sdktest.NewRequest("remove-repository").
				Item(main.APTItem{PackagesItem: sdk.PackagesItem{ID: "Vendor2"}, Sources: []main.APTSource{{Name: "vendor2"}}}).
				Settings(main.APTSettings{SkipUpdate: true}).
				Unattended(true).
				Build())
			Expect(err).NotTo(HaveOccurred())
			Expect(rm2Resp.Results[0].Changes).To(ContainElement(sdk.Change{
				Kind:   "apt-keyring",
				Action: "removed",
				Name:   key2Path,
			}))
			Expect(key2Path).NotTo(BeAnExistingFile())
		})
	})

	Context("Item 12: dotted source names write .pref pin files", func() {
		It("writes and removes /etc/apt/preferences.d/<name>.pref for dotted source names", func() {
			src := main.APTSource{
				Name:           "vendor.app",
				URI:            "https://vendor.example/apt",
				Suites:         []string{"stable"},
				Components:     []string{"main"},
				KeyURL:         server.URL + "/key-a.asc",
				KeyFingerprint: fingerprintOf(keyA),
				Pin:            &main.APTPin{Origin: "vendor.example", Priority: 1000},
			}
			writeFakeReleaseIndex(listsDir, src.URI, "stable")
			addResp, err := sdktest.RunProvider(context.Background(), plugin, sdktest.NewRequest("add-repository").
				Item(main.APTItem{PackagesItem: sdk.PackagesItem{ID: "VendorApp"}, Sources: []main.APTSource{src}}).
				Settings(main.APTSettings{SkipUpdate: true}).
				Unattended(true).
				Build())
			Expect(err).NotTo(HaveOccurred())

			pinPath := filepath.Join(etcDir, "preferences.d", "vendor.app.pref")
			Expect(pinPath).To(BeAnExistingFile())
			Expect(addResp.Results[0].Changes).To(ContainElement(sdk.Change{
				Kind:   "apt-pin",
				Action: "created",
				Name:   pinPath,
			}))

			rmResp, err := sdktest.RunProvider(context.Background(), plugin, sdktest.NewRequest("remove-repository").
				Item(main.APTItem{PackagesItem: sdk.PackagesItem{ID: "VendorApp"}, Sources: []main.APTSource{{Name: "vendor.app"}}}).
				Settings(main.APTSettings{SkipUpdate: true}).
				Unattended(true).
				Build())
			Expect(err).NotTo(HaveOccurred())
			Expect(rmResp.Results[0].Changes).To(ContainElement(sdk.Change{
				Kind:   "apt-pin",
				Action: "removed",
				Name:   pinPath,
			}))
			Expect(pinPath).NotTo(BeAnExistingFile())
		})
	})
})
