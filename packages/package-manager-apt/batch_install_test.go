package main_test

import (
	"context"
	"encoding/json"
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
)

var _ = Describe("APT batch install, freshness, debconf, get_options, and ownership uninstall", func() {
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
		keyA, keyB = testGPGKey("vendorA"), testGPGKey("vendorB")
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

	It("installs 2 items with sources and debconf using one apt-get update and one apt-get install", func() {
		recorder.CaptureStdin("debconf-set-selections", nil)
		recorder.Script("dpkg-query", []string{"-W", "-f=${Status}\t${Version}\n", "gh"}, sdktest.Response{Stdout: "install ok installed\t2.65.0\n"})
		recorder.Script("dpkg-query", []string{"-W", "-f=${Status}\t${Version}\n", "cursor"}, sdktest.Response{Stdout: "install ok installed\t0.49.0\n"})

		ghSrc := main.APTSource{
			Name:           "github-cli",
			URI:            "https://cli.github.com/packages",
			Suites:         []string{"stable"},
			Components:     []string{"main"},
			KeyURL:         server.URL + "/key-a.asc",
			KeyFingerprint: fingerprintOf(keyA),
		}
		cursorSrc := main.APTSource{
			Name:           "cursor",
			URI:            "https://downloads.cursor.com/aptrepo",
			Suites:         []string{"stable"},
			Components:     []string{"main"},
			Arch:           []string{"amd64", "arm64"},
			KeyURL:         server.URL + "/key-b.asc",
			KeyFingerprint: fingerprintOf(keyB),
		}
		writeFakeReleaseIndex(listsDir, ghSrc.URI, "stable")
		writeFakeReleaseIndex(listsDir, cursorSrc.URI, "stable")

		req := sdktest.NewRequest(sdk.CommandInstall).
			Items(
				main.APTItem{
					PackagesItem: sdk.PackagesItem{ID: "GitHub CLI", Packages: []string{"gh"}},
					Sources:      []main.APTSource{ghSrc},
				},
				main.APTItem{
					PackagesItem: sdk.PackagesItem{ID: "Cursor", Packages: []string{"cursor"}},
					Sources:      []main.APTSource{cursorSrc},
					Debconf:      []string{"cursor cursor/add-cursor-repo boolean false"},
				},
			).
			Unattended(true).
			Build()

		resp, err := sdktest.RunProvider(context.Background(), plugin, req)
		Expect(err).NotTo(HaveOccurred())
		Expect(resp.Results).To(HaveLen(2))

		Expect(resp.Results[0].Item).To(Equal("GitHub CLI"))
		Expect(resp.Results[0].Status).To(Equal(sdk.StatusInstalled))
		Expect(resp.Results[0].Version).To(Equal("2.65.0"))
		Expect(resp.Results[0].Changes).To(Equal([]sdk.Change{
			{Kind: "apt-keyring", Action: "created", Name: filepath.Join(etcDir, "keyrings", "github-cli.gpg")},
			{Kind: "apt-source", Action: "created", Name: filepath.Join(etcDir, "sources.list.d", "github-cli.sources")},
			{Kind: "package", Action: "installed", Name: "gh", Version: "2.65.0"},
		}))

		Expect(resp.Results[1].Item).To(Equal("Cursor"))
		Expect(resp.Results[1].Status).To(Equal(sdk.StatusInstalled))
		Expect(resp.Results[1].Version).To(Equal("0.49.0"))
		Expect(resp.Results[1].Changes).To(Equal([]sdk.Change{
			{Kind: "apt-keyring", Action: "created", Name: filepath.Join(etcDir, "keyrings", "cursor.gpg")},
			{Kind: "apt-source", Action: "created", Name: filepath.Join(etcDir, "sources.list.d", "cursor.sources")},
			{Kind: "package", Action: "installed", Name: "cursor", Version: "0.49.0"},
		}))

		// Debconf preseed was piped to debconf-set-selections with system elevation.
		debconfCalls := recorder.Calls("debconf-set-selections")
		Expect(debconfCalls).To(HaveLen(1))
		Expect(debconfCalls[0].ElevationRequested).To(BeTrue())
		Expect(recorder.Stdin("debconf-set-selections", nil)).To(Equal([]string{"cursor cursor/add-cursor-repo boolean false\n"}))

		// Exactly ONE apt-get update and ONE combined apt-get install -y.
		aptCalls := recorder.Calls("apt-get")
		Expect(aptCalls).To(Equal([]sdktest.Call{
			{Args: []string{"update"}, ElevationRequested: true},
			{Args: []string{"install", "-y", "gh", "cursor"}, ElevationRequested: true},
		}))

		GinkgoWriter.Printf("Recorded apt-get invocations (%d):\n", len(aptCalls))
		for i, call := range aptCalls {
			GinkgoWriter.Printf("  [%d] elevated=%v apt-get %v\n", i+1, call.ElevationRequested, call.Args)
		}
		GinkgoWriter.Printf("Recorded debconf-set-selections invocations (%d): stdin=%q\n", len(debconfCalls), recorder.Stdin("debconf-set-selections", nil))
		for _, res := range resp.Results {
			GinkgoWriter.Printf("Result item=%q status=%s version=%s changes=%d\n", res.Item, res.Status, res.Version, len(res.Changes))
			for _, ch := range res.Changes {
				GinkgoWriter.Printf("  - %s %s %s\n", ch.Kind, ch.Action, ch.Name)
			}
		}
	})

	It("skips apt-get update when populated lists are younger than lists_max_age and no source changed", func() {
		pkgIndex := filepath.Join(listsDir, "archive.ubuntu.com_ubuntu_dists_noble_main_binary-amd64_Packages")
		Expect(os.WriteFile(pkgIndex, []byte("Package: git\n"), 0o644)).To(Succeed())
		freshTime := now.Add(-5 * time.Minute)
		Expect(os.Chtimes(listsDir, freshTime, freshTime)).To(Succeed())

		recorder.Script("dpkg-query", []string{"-W", "-f=${Status}\t${Version}\n", "git"}, sdktest.Response{Stdout: "install ok installed\t2.43\n"})

		resp, err := sdktest.RunProvider(context.Background(), plugin, sdktest.NewRequest(sdk.CommandInstall).
			Item(main.APTItem{PackagesItem: sdk.PackagesItem{ID: "git", Packages: []string{"git"}}}).
			Settings(main.APTSettings{ListsMaxAge: "15m"}).
			Unattended(true).
			Build())
		Expect(err).NotTo(HaveOccurred())
		Expect(resp.Results[0].Status).To(Equal(sdk.StatusInstalled))
		Expect(recorder.Calls("apt-get")).To(Equal([]sdktest.Call{
			{Args: []string{"install", "-y", "git"}, ElevationRequested: true},
		}))
	})

	It("runs apt-get update when lists_max_age is 0 even if lists are fresh and populated", func() {
		pkgIndex := filepath.Join(listsDir, "archive.ubuntu.com_ubuntu_dists_noble_main_binary-amd64_Packages")
		Expect(os.WriteFile(pkgIndex, []byte("Package: git\n"), 0o644)).To(Succeed())
		Expect(os.Chtimes(listsDir, now, now)).To(Succeed())

		recorder.Script("dpkg-query", []string{"-W", "-f=${Status}\t${Version}\n", "git"}, sdktest.Response{Stdout: "install ok installed\t2.43\n"})

		_, err := sdktest.RunProvider(context.Background(), plugin, sdktest.NewRequest(sdk.CommandInstall).
			Item(main.APTItem{PackagesItem: sdk.PackagesItem{ID: "git", Packages: []string{"git"}}}).
			Settings(main.APTSettings{ListsMaxAge: "0"}).
			Unattended(true).
			Build())
		Expect(err).NotTo(HaveOccurred())
		Expect(recorder.Calls("apt-get")).To(Equal([]sdktest.Call{
			{Args: []string{"update"}, ElevationRequested: true},
			{Args: []string{"install", "-y", "git"}, ElevationRequested: true},
		}))
	})

	It("emits a slow-mirror warning when apt-get update takes longer than 20s", func() {
		ticks := 0
		plugin.SetNow(func() time.Time {
			ticks++
			if ticks == 1 {
				return now
			}
			return now.Add(25 * time.Second)
		})
		recorder.Script("dpkg-query", []string{"-W", "-f=${Status}\t${Version}\n", "git"}, sdktest.Response{Stdout: "install ok installed\t2.43\n"})

		resp, err := sdktest.RunProvider(context.Background(), plugin, sdktest.NewRequest(sdk.CommandInstall).
			Item(main.APTItem{PackagesItem: sdk.PackagesItem{ID: "git", Packages: []string{"git"}}}).
			Settings(main.APTSettings{ListsMaxAge: "0"}).
			Unattended(true).
			Build())
		Expect(err).NotTo(HaveOccurred())
		var foundWarning bool
		for _, p := range resp.Progress {
			if p.Message != "" && containsAll(p.Message, "slow mirror", "Acquire::ForceIPv4=true") {
				foundWarning = true
			}
		}
		Expect(foundWarning).To(BeTrue(), "expected slow-mirror warning in progress events: %+v", resp.Progress)
	})

	It("retries items individually without another update when the combined install fails", func() {
		recorder.Script("apt-get", []string{"install", "-y", "git", "broken-pkg"}, sdktest.Response{ExitCode: 100, Stderr: "E: Unable to locate package broken-pkg\n"})
		recorder.Script("apt-get", []string{"install", "-y", "broken-pkg"}, sdktest.Response{ExitCode: 100, Stderr: "E: Unable to locate package broken-pkg\n"})
		recorder.Script("dpkg-query", []string{"-W", "-f=${Status}\t${Version}\n", "git"}, sdktest.Response{Stdout: "install ok installed\t2.43\n"})

		resp, err := sdktest.RunProvider(context.Background(), plugin, sdktest.NewRequest(sdk.CommandInstall).
			Items(
				main.APTItem{PackagesItem: sdk.PackagesItem{ID: "Git", Packages: []string{"git"}}},
				main.APTItem{PackagesItem: sdk.PackagesItem{ID: "Broken", Packages: []string{"broken-pkg"}}},
			).
			Settings(main.APTSettings{ListsMaxAge: "0"}).
			Unattended(true).
			Build())
		Expect(err).To(HaveOccurred())
		Expect(resp.Results).To(HaveLen(2))

		gitRes, ok := resp.ResultFor("Git")
		Expect(ok).To(BeTrue())
		Expect(gitRes.Status).To(Equal(sdk.StatusInstalled))

		brokenRes, ok := resp.ResultFor("Broken")
		Expect(ok).To(BeTrue())
		Expect(brokenRes.Status).To(Equal(sdk.StatusFailed))

		// Only one apt-get update, then combined install, then individual retries.
		Expect(recorder.Calls("apt-get")).To(Equal([]sdktest.Call{
			{Args: []string{"update"}, ElevationRequested: true},
			{Args: []string{"install", "-y", "git", "broken-pkg"}, ElevationRequested: true},
			{Args: []string{"install", "-y", "git"}, ElevationRequested: true},
			{Args: []string{"install", "-y", "broken-pkg"}, ElevationRequested: true},
		}))
	})

	It("skips already-installed packages during batch install", func() {
		recorder.Script("dpkg-query", []string{"-W", "-f=${Package}\t${Status}\n", "git", "jq"}, sdktest.Response{
			Stdout:   "git\tinstall ok installed\n",
			ExitCode: 1,
		})
		recorder.Script("dpkg-query", []string{"-W", "-f=${Status}\t${Version}\n", "git"}, sdktest.Response{Stdout: "install ok installed\t2.43\n"})
		recorder.Script("dpkg-query", []string{"-W", "-f=${Status}\t${Version}\n", "jq"}, sdktest.Response{Stdout: "install ok installed\t1.7\n"})

		resp, err := sdktest.RunProvider(context.Background(), plugin, sdktest.NewRequest(sdk.CommandInstall).
			Items(
				main.APTItem{PackagesItem: sdk.PackagesItem{ID: "Git", Packages: []string{"git"}}},
				main.APTItem{PackagesItem: sdk.PackagesItem{ID: "jq", Packages: []string{"jq"}}},
			).
			Settings(main.APTSettings{ListsMaxAge: "0"}).
			Unattended(true).
			Build())
		Expect(err).NotTo(HaveOccurred())
		gitRes, _ := resp.ResultFor("Git")
		Expect(gitRes.Status).To(Equal(sdk.StatusAlreadyInstalled))
		jqRes, _ := resp.ResultFor("jq")
		Expect(jqRes.Status).To(Equal(sdk.StatusInstalled))

		Expect(recorder.Calls("apt-get")).To(Equal([]sdktest.Call{
			{Args: []string{"update"}, ElevationRequested: true},
			{Args: []string{"install", "-y", "jq"}, ElevationRequested: true},
		}))
	})

	It("passes allowlisted get_options to apt-get update and install and rejects dangerous options", func() {
		recorder.Script("dpkg-query", []string{"-W", "-f=${Status}\t${Version}\n", "git"}, sdktest.Response{Stdout: "install ok installed\t2.43\n"})

		_, err := sdktest.RunProvider(context.Background(), plugin, sdktest.NewRequest(sdk.CommandInstall).
			Item(main.APTItem{PackagesItem: sdk.PackagesItem{ID: "git", Packages: []string{"git"}}}).
			Settings(main.APTSettings{
				ListsMaxAge: "0",
				GetOptions:  []string{"-o", "Acquire::ForceIPv4=true", "-o", "Acquire::Retries=3"},
			}).
			Unattended(true).
			Build())
		Expect(err).NotTo(HaveOccurred())
		Expect(recorder.Calls("apt-get")).To(Equal([]sdktest.Call{
			{Args: []string{"-o", "Acquire::ForceIPv4=true", "-o", "Acquire::Retries=3", "update"}, ElevationRequested: true},
			{Args: []string{"-o", "Acquire::ForceIPv4=true", "-o", "Acquire::Retries=3", "install", "-y", "git"}, ElevationRequested: true},
		}))

		// Dangerous hook option must be rejected before executing anything.
		_, err = sdktest.RunProvider(context.Background(), plugin, sdktest.NewRequest(sdk.CommandInstall).
			Item(main.APTItem{PackagesItem: sdk.PackagesItem{ID: "git", Packages: []string{"git"}}}).
			Settings(main.APTSettings{
				GetOptions: []string{"-o", "DPkg::Pre-Invoke=evil"},
			}).
			Unattended(true).
			Build())
		Expect(err).To(MatchError(ContainSubstring("not in the allowlist")))
	})

	It("applies settings.sources on every install call", func() {
		recorder.Script("dpkg-query", []string{"-W", "-f=${Status}\t${Version}\n", "git"}, sdktest.Response{Stdout: "install ok installed\t2.43\n"})

		extraSrc := main.APTSource{
			Name:           "corp-mirror",
			URI:            "https://packages.corp.example/apt",
			Suites:         []string{"stable"},
			Components:     []string{"main"},
			KeyURL:         server.URL + "/key-a.asc",
			KeyFingerprint: fingerprintOf(keyA),
		}
		writeFakeReleaseIndex(listsDir, extraSrc.URI, "stable")

		_, err := sdktest.RunProvider(context.Background(), plugin, sdktest.NewRequest(sdk.CommandInstall).
			Item(main.APTItem{PackagesItem: sdk.PackagesItem{ID: "git", Packages: []string{"git"}}}).
			Settings(main.APTSettings{Sources: []main.APTSource{extraSrc}}).
			Unattended(true).
			Build())
		Expect(err).NotTo(HaveOccurred())
		Expect(filepath.Join(etcDir, "sources.list.d", "corp-mirror.sources")).To(BeAnExistingFile())
		Expect(filepath.Join(etcDir, "keyrings", "corp-mirror.gpg")).To(BeAnExistingFile())
	})

	It("tracks multi-app shared ownership and only removes unchanged unreferenced DevEx-owned files on uninstall", func() {
		sharedSrc := main.APTSource{
			Name:           "shared-repo",
			URI:            "https://shared.example/apt",
			Suites:         []string{"stable"},
			Components:     []string{"main"},
			KeyURL:         server.URL + "/key-a.asc",
			KeyFingerprint: fingerprintOf(keyA),
			Pin:            &main.APTPin{Origin: "shared.example", Priority: 900},
		}
		writeFakeReleaseIndex(listsDir, sharedSrc.URI, "stable")

		recorder.Script("dpkg-query", []string{"-W", "-f=${Status}\t${Version}\n", "pkg-a"}, sdktest.Response{Stdout: "install ok installed\t1.0\n"})
		recorder.Script("dpkg-query", []string{"-W", "-f=${Status}\t${Version}\n", "pkg-b"}, sdktest.Response{Stdout: "install ok installed\t1.0\n"})

		// Install App A and App B sharing the same source.
		_, err := sdktest.RunProvider(context.Background(), plugin, sdktest.NewRequest(sdk.CommandInstall).
			Items(
				main.APTItem{PackagesItem: sdk.PackagesItem{ID: "AppA", Packages: []string{"pkg-a"}}, Sources: []main.APTSource{sharedSrc}},
				main.APTItem{PackagesItem: sdk.PackagesItem{ID: "AppB", Packages: []string{"pkg-b"}}, Sources: []main.APTSource{sharedSrc}},
			).
			Unattended(true).
			Build())
		Expect(err).NotTo(HaveOccurred())

		sourcePath := filepath.Join(etcDir, "sources.list.d", "shared-repo.sources")
		keyPath := filepath.Join(etcDir, "keyrings", "shared-repo.gpg")
		pinPath := filepath.Join(etcDir, "preferences.d", "shared-repo.pref")
		Expect(sourcePath).To(BeAnExistingFile())
		Expect(keyPath).To(BeAnExistingFile())
		Expect(pinPath).To(BeAnExistingFile())

		// Uninstall App A: App B still owns the shared repo, so files stay.
		unA, err := sdktest.RunProvider(context.Background(), plugin, sdktest.NewRequest(sdk.CommandUninstall).
			Item(main.APTItem{PackagesItem: sdk.PackagesItem{ID: "AppA", Packages: []string{"pkg-a"}}, Sources: []main.APTSource{sharedSrc}}).
			Unattended(true).
			Build())
		Expect(err).NotTo(HaveOccurred())
		Expect(unA.Results[0].Changes).To(Equal([]sdk.Change{
			{Kind: "package", Action: "removed", Name: "pkg-a"},
			{Kind: "apt-source", Action: "skipped", Name: sourcePath, Detail: map[string]any{"reason": "shared"}},
			{Kind: "apt-pin", Action: "skipped", Name: pinPath, Detail: map[string]any{"reason": "shared"}},
			{Kind: "apt-keyring", Action: "skipped", Name: keyPath, Detail: map[string]any{"reason": "shared"}},
		}))
		Expect(sourcePath).To(BeAnExistingFile())
		Expect(keyPath).To(BeAnExistingFile())
		Expect(pinPath).To(BeAnExistingFile())

		// Uninstall App B: last owner dropped, all three DevEx-owned files removed.
		unB, err := sdktest.RunProvider(context.Background(), plugin, sdktest.NewRequest(sdk.CommandUninstall).
			Item(main.APTItem{PackagesItem: sdk.PackagesItem{ID: "AppB", Packages: []string{"pkg-b"}}, Sources: []main.APTSource{sharedSrc}}).
			Unattended(true).
			Build())
		Expect(err).NotTo(HaveOccurred())
		Expect(unB.Results[0].Changes).To(Equal([]sdk.Change{
			{Kind: "package", Action: "removed", Name: "pkg-b"},
			{Kind: "apt-source", Action: "removed", Name: sourcePath},
			{Kind: "apt-pin", Action: "removed", Name: pinPath},
			{Kind: "apt-keyring", Action: "removed", Name: keyPath},
		}))
		Expect(sourcePath).NotTo(BeAnExistingFile())
		Expect(keyPath).NotTo(BeAnExistingFile())
		Expect(pinPath).NotTo(BeAnExistingFile())
	})

	It("preserves modified source files and any keyring still referenced by another source on uninstall", func() {
		src := main.APTSource{
			Name:           "custom-app",
			URI:            "https://custom.example/apt",
			Suites:         []string{"stable"},
			Components:     []string{"main"},
			KeyURL:         server.URL + "/key-a.asc",
			KeyFingerprint: fingerprintOf(keyA),
		}
		writeFakeReleaseIndex(listsDir, src.URI, "stable")
		recorder.Script("dpkg-query", []string{"-W", "-f=${Status}\t${Version}\n", "custom-pkg"}, sdktest.Response{Stdout: "install ok installed\t1.0\n"})

		_, err := sdktest.RunProvider(context.Background(), plugin, sdktest.NewRequest(sdk.CommandInstall).
			Item(main.APTItem{PackagesItem: sdk.PackagesItem{ID: "CustomApp", Packages: []string{"custom-pkg"}}, Sources: []main.APTSource{src}}).
			Unattended(true).
			Build())
		Expect(err).NotTo(HaveOccurred())

		sourcePath := filepath.Join(etcDir, "sources.list.d", "custom-app.sources")
		keyPath := filepath.Join(etcDir, "keyrings", "custom-app.gpg")

		// User edits the .sources file -> hash no longer matches -> source AND referenced keyring must stay!
		data, err := os.ReadFile(sourcePath)
		Expect(err).NotTo(HaveOccurred())
		Expect(os.WriteFile(sourcePath, append(data, []byte("# user comment\n")...), 0o644)).To(Succeed())

		unResp, err := sdktest.RunProvider(context.Background(), plugin, sdktest.NewRequest(sdk.CommandUninstall).
			Item(main.APTItem{PackagesItem: sdk.PackagesItem{ID: "CustomApp", Packages: []string{"custom-pkg"}}, Sources: []main.APTSource{src}}).
			Unattended(true).
			Build())
		Expect(err).NotTo(HaveOccurred())
		Expect(unResp.Results[0].Changes).To(Equal([]sdk.Change{
			{Kind: "package", Action: "removed", Name: "custom-pkg"},
			{Kind: "apt-source", Action: "skipped", Name: sourcePath, Detail: map[string]any{"reason": "modified"}},
			{Kind: "apt-keyring", Action: "skipped", Name: keyPath, Detail: map[string]any{"reason": "referenced"}},
		}))
		Expect(sourcePath).To(BeAnExistingFile())
		Expect(keyPath).To(BeAnExistingFile())
	})

	It("publishes x-devex-source annotations on uri and key_url in its JSON Schema", func() {
		schema := plugin.Schema()
		raw, err := json.Marshal(schema)
		Expect(err).NotTo(HaveOccurred())
		Expect(string(raw)).To(ContainSubstring(`"x-devex-source":"repository"`))
		Expect(string(raw)).To(ContainSubstring(`"x-devex-source":"key"`))
		Expect(plugin.Info().Schemas).To(Equal([]string{"item", "settings"}))
		Expect(plugin.Info().Capabilities).To(ContainElement(sdk.CapabilityBatchInstall))
	})
})

func containsAll(s string, subs ...string) bool {
	for _, sub := range subs {
		if !stringContains(s, sub) {
			return false
		}
	}
	return true
}

func stringContains(s, sub string) bool {
	return len(sub) == 0 || (len(s) >= len(sub) && indexString(s, sub) >= 0)
}

func indexString(s, sub string) int {
	for i := 0; i+len(sub) <= len(s); i++ {
		if s[i:i+len(sub)] == sub {
			return i
		}
	}
	return -1
}
