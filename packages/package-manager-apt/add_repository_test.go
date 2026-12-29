package main_test

import (
	"bytes"
	"context"
	"crypto/sha256"
	"crypto/x509"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync/atomic"
	"time"

	"github.com/ProtonMail/go-crypto/openpgp"
	"github.com/ProtonMail/go-crypto/openpgp/armor"
	"github.com/ProtonMail/go-crypto/openpgp/packet"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	main "github.com/jameswlane/devex/packages/package-manager-apt"
	sdk "github.com/jameswlane/devex/packages/plugin-sdk"
	"github.com/jameswlane/devex/packages/plugin-sdk/sdktest"
	"github.com/jameswlane/devex/packages/plugin-sdk/sdktest/testhost"
)

func testGPGKey(name string) *openpgp.Entity {
	entity, err := openpgp.NewEntity(name, "", name+"@example.test", nil)
	Expect(err).NotTo(HaveOccurred())
	return entity
}

func fingerprintOf(entity *openpgp.Entity) string {
	return fmt.Sprintf("%X", entity.PrimaryKey.Fingerprint)
}

func armoredKeyring(entities ...*openpgp.Entity) []byte {
	var buf bytes.Buffer
	w, err := armor.Encode(&buf, openpgp.PublicKeyType, nil)
	Expect(err).NotTo(HaveOccurred())
	for _, entity := range entities {
		Expect(entity.Serialize(w)).To(Succeed())
	}
	Expect(w.Close()).To(Succeed())
	return buf.Bytes()
}

// fakeSuitePrefix is the lists-dir prefix the suite's fake apt-get
// indextargets uses for uri/suite.
func fakeSuitePrefix(listsDir, uri, suite string) string {
	name := strings.Map(func(r rune) rune {
		if r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' {
			return r
		}
		return '-'
	}, uri+"-"+suite)
	return filepath.Join(listsDir, name)
}

// fakeMetaKey is the MetaKey of the amd64 Packages index of a component, or of
// a flat repository's index when component is empty.
func fakeMetaKey(component string) string {
	if component == "" {
		return "Packages"
	}
	return component + "/binary-amd64/Packages"
}

// fakeIndexFile is where the fake indextargets says the Packages index of
// uri/suite/component lives: apt's naming, the MetaKey's '/' turned into '_'.
func fakeIndexFile(listsDir, uri, suite, component string) string {
	return fakeSuitePrefix(listsDir, uri, suite) + "_" + strings.ReplaceAll(fakeMetaKey(component), "/", "_")
}

// fakeComponent is the component the fake lookup uses for a suite: none for a
// flat repository, "main" otherwise.
func fakeComponent(suite string) string {
	if strings.HasSuffix(suite, "/") {
		return ""
	}
	return "main"
}

// writeFakeRelease writes the suite's InRelease file publishing the Packages
// index of each component.
func writeFakeRelease(listsDir, uri, suite string, components ...string) {
	var b strings.Builder
	b.WriteString("Suite: " + suite + "\nSHA256:\n")
	for _, component := range components {
		fmt.Fprintf(&b, " %064d 100 %s\n %064d 50 %s.gz\n", 0, fakeMetaKey(component), 0, fakeMetaKey(component))
	}
	Expect(os.WriteFile(fakeSuitePrefix(listsDir, uri, suite)+"_InRelease", []byte(b.String()), 0o644)).To(Succeed())
}

// writeFakeReleaseIndex stands in for a successful apt-get update of uri/suite:
// it writes the suite's InRelease file and its Packages index.
func writeFakeReleaseIndex(listsDir, uri, suite string) {
	component := fakeComponent(suite)
	writeFakeRelease(listsDir, uri, suite, component)
	Expect(os.WriteFile(fakeIndexFile(listsDir, uri, suite, component), []byte("Package: test\n"), 0o644)).To(Succeed())
}

// fakeIndexTargets lists one amd64 Packages target per URI, suite and
// component of a deb822 sources file, the way apt-get indextargets would.
// Every spec in the suite uses it instead of the real apt.
func fakeIndexTargets(_ context.Context, sourceFile, listsDir string) ([]main.APTIndexTarget, error) {
	data, err := os.ReadFile(sourceFile)
	if err != nil {
		return nil, nil
	}
	var uris, suites, components []string
	for _, line := range strings.Split(string(data), "\n") {
		if v, ok := strings.CutPrefix(line, "URIs: "); ok {
			uris = strings.Fields(v)
		}
		if v, ok := strings.CutPrefix(line, "Suites: "); ok {
			suites = strings.Fields(v)
		}
		if v, ok := strings.CutPrefix(line, "Components: "); ok {
			components = strings.Fields(v)
		}
	}
	var targets []main.APTIndexTarget
	for _, uri := range uris {
		for _, suite := range suites {
			suiteComponents := components
			if len(suiteComponents) == 0 || strings.HasSuffix(suite, "/") {
				suiteComponents = []string{fakeComponent(suite)}
			}
			for _, component := range suiteComponents {
				targets = append(targets, main.APTIndexTarget{
					Release: suite, Component: component, MetaKey: fakeMetaKey(component),
					Filename: fakeIndexFile(listsDir, uri, suite, component),
				})
			}
		}
	}
	return targets, nil
}

var _ = BeforeEach(func() {
	DeferCleanup(main.SetIndexTargetsForTesting(fakeIndexTargets))
})

// simulateInstallAndRm intercepts `install -D -m 0644 <src> <dst>` and `rm -f -- <dst>`
// so temp-dir filesystem assertions see real writes/removals while sdktest still records calls.
func simulateInstallAndRm() {
	prev := sdk.NewCommandContext
	sdk.NewCommandContext = func(ctx context.Context, name string, args ...string) *exec.Cmd {
		argv := append([]string{name}, args...)
		for i := 0; i < len(argv); i++ {
			if argv[i] == "install" && i+5 < len(argv) &&
				argv[i+1] == "-D" && argv[i+2] == "-m" && argv[i+3] == "0644" {
				src, dst := argv[i+4], argv[i+5]
				data, err := os.ReadFile(src)
				Expect(err).NotTo(HaveOccurred())
				Expect(os.MkdirAll(filepath.Dir(dst), 0o755)).To(Succeed())
				Expect(os.WriteFile(dst, data, 0o644)).To(Succeed())
				break
			}
			if argv[i] == "rm" && i+3 < len(argv) && argv[i+1] == "-f" && argv[i+2] == "--" {
				_ = os.Remove(argv[i+3])
				break
			}
		}
		return prev(ctx, name, args...)
	}
	DeferCleanup(func() { sdk.NewCommandContext = prev })
}

var _ = Describe("APT deb822 sources, pinned keys, and pre-existing detection", func() {
	var (
		pinned, other *openpgp.Entity
		served        atomic.Value
		downloads     *atomic.Int32
		server        *httptest.Server
		etcDir        string
		listsDir      string
		plugin        *main.APTInstaller
		recorder      *sdktest.Recorder
	)

	BeforeEach(func() {
		pinned, other = testGPGKey("pinned"), testGPGKey("other")
		served.Store(armoredKeyring(other, pinned))
		downloads = new(atomic.Int32)
		server = httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			downloads.Add(1)
			_, _ = w.Write(served.Load().([]byte))
		}))
		DeferCleanup(server.Close)

		recorder = sdktest.NewRecorder(GinkgoT(), "apt", "apt-get", "apt-cache", "dpkg-query", "gpg", "install", "rm", "debconf-set-selections")
		simulateInstallAndRm()

		etcDir = filepath.Join(GinkgoT().TempDir(), "apt")
		listsDir = filepath.Join(GinkgoT().TempDir(), "lists")
		Expect(os.MkdirAll(etcDir, 0o755)).To(Succeed())
		Expect(os.MkdirAll(listsDir, 0o755)).To(Succeed())

		plugin = main.NewAPTPlugin()
		plugin.SetAPTEtcDir(etcDir)
		plugin.SetListsDir(listsDir)
		plugin.SetHTTPClient(server.Client())
	})

	Context("key renewal regressions", func() {
		var item main.APTItem
		var path, state string
		var original []byte
		var now time.Time
		run := func(command string, offline bool) (sdk.Response, error) {
			req := sdktest.NewRequest(command).Item(item).Unattended(true).Build()
			req.Options.Offline = offline
			return sdktest.RunProvider(context.Background(), plugin, req)
		}
		BeforeEach(func() {
			state = filepath.Join(GinkgoT().TempDir(), "ownership.json")
			plugin.SetOwnershipPath(state)
			now = pinned.PrimaryKey.CreationTime
			plugin.SetNow(func() time.Time { return now })
			src := main.APTSource{Name: "vendor", URI: "https://vendor.example/packages", Suites: []string{"stable"}, Components: []string{"main"}, KeyURL: server.URL + "/key", KeyFingerprint: fingerprintOf(pinned)}
			item = main.APTItem{PackagesItem: sdk.PackagesItem{ID: "Vendor App", Packages: []string{"vendor-tool"}}, Sources: []main.APTSource{src}}
			path = filepath.Join(etcDir, "keyrings", "vendor.gpg")
			writeFakeReleaseIndex(listsDir, src.URI, "stable")
		})
		seed := func(subkey bool) {
			if subkey {
				Expect(pinned.AddSigningSubkey(&packet.Config{KeyLifetimeSecs: 60})).To(Succeed())
				// A revoked subkey never signs, however long it would have lived.
				Expect(pinned.AddSigningSubkey(nil)).To(Succeed())
				Expect(pinned.RevokeSubkey(&pinned.Subkeys[len(pinned.Subkeys)-1], packet.KeySuperseded, "", nil)).To(Succeed())
			} else {
				life := uint32(60)
				id := pinned.PrimaryIdentity()
				id.SelfSignature.KeyLifetimeSecs = &life
				Expect(id.SelfSignature.SignUserId(id.UserId.Id, pinned.PrimaryKey, pinned.PrivateKey, nil)).To(Succeed())
			}
			served.Store(armoredKeyring(pinned))
			_, err := run("add-repository", false)
			Expect(err).NotTo(HaveOccurred())
			original, err = os.ReadFile(path)
			Expect(err).NotTo(HaveOccurred())
			now = now.Add(time.Hour)
			if subkey {
				Expect(pinned.AddSigningSubkey(nil)).To(Succeed())
			} else {
				id := pinned.PrimaryIdentity()
				id.SelfSignature.KeyLifetimeSecs = nil
				Expect(id.SelfSignature.SignUserId(id.UserId.Id, pinned.PrimaryKey, pinned.PrivateKey, nil)).To(Succeed())
			}
			served.Store(armoredKeyring(pinned))
		}
		It("validates an item with sources and the host without items", func(ctx SpecContext) {
			_, err := run("add-repository", false)
			Expect(err).NotTo(HaveOccurred())
			resp, err := run("validate-repository", false)
			Expect(err).NotTo(HaveOccurred())
			Expect(resp.Results).To(Equal([]sdk.Result{{Item: item.ID, Status: sdk.StatusInstalled}}))
			resp, err = sdktest.RunProvider(ctx, plugin, sdktest.NewRequest("validate-repository").Build())
			Expect(err).NotTo(HaveOccurred())
			Expect(resp.Results).To(Equal([]sdk.Result{{Item: "apt", Status: sdk.StatusInstalled}}))
		})

		DescribeTable("replaces only the expired pinned key", func(command string, subkey bool) {
			seed(subkey)
			if command == "upgrade" {
				Expect(os.Remove(filepath.Join(etcDir, "sources.list.d", "vendor.sources"))).To(Succeed())
			}
			resp, err := run(command, false)
			Expect(err).NotTo(HaveOccurred())
			Expect(resp.Results[0].Item).To(Equal(item.ID))
			Expect(resp.Results[0].Changes).To(ContainElement(sdk.Change{Kind: "apt-keyring", Action: "updated", Name: path}))
			data, err := os.ReadFile(path)
			Expect(err).NotTo(HaveOccurred())
			Expect(data).NotTo(Equal(original))
			Expect(os.ReadFile(state)).To(ContainSubstring(fmt.Sprintf("%x", sha256.Sum256(data))))
			if command == "upgrade" {
				Expect(filepath.Join(etcDir, "sources.list.d", "vendor.sources")).NotTo(BeAnExistingFile())
			}
			_, err = run(command, false)
			Expect(err).NotTo(HaveOccurred())
			Expect(downloads.Load()).To(Equal(int32(2)))
		}, Entry("primary", "add-repository", false), Entry("signing subkey", "add-repository", true), Entry("upgrade", "upgrade", false))
		It("keeps the old key on a bad pin and upgrades unrelated items", func() {
			seed(false)
			served.Store(armoredKeyring(other))
			req := sdktest.NewRequest("upgrade").Items(item, sdk.PackagesItem{ID: "good", Packages: []string{"git"}}).Unattended(true).Build()
			resp, err := sdktest.RunProvider(context.Background(), plugin, req)
			Expect(err).To(MatchError(ContainSubstring("fingerprint mismatch")))
			Expect(resp.Results).To(HaveLen(2))
			Expect(resp.Results[0].Status).To(Equal(sdk.StatusFailed))
			Expect(resp.Results[1].Status).To(Equal(sdk.StatusUpgraded))
			Expect(recorder.Calls("apt-get")).To(ContainElement(HaveField("Args", Equal([]string{"install", "--only-upgrade", "-y", "git"}))))
			Expect(os.ReadFile(path)).To(Equal(original))
		})
		It("keeps each item's own error when the shared upgrade fails", func() {
			seed(false)
			served.Store(armoredKeyring(other))
			recorder.Script("apt-get", []string{"install", "--only-upgrade", "-y", "git"}, sdktest.Response{ExitCode: 100})
			req := sdktest.NewRequest("upgrade").Items(item, sdk.PackagesItem{ID: "good", Packages: []string{"git"}}).Unattended(true).Build()
			resp, err := sdktest.RunProvider(context.Background(), plugin, req)
			Expect(err).To(HaveOccurred())
			Expect(resp.Results).To(HaveLen(2))
			Expect(resp.Results[0].Error).To(ContainSubstring("fingerprint mismatch"))
			Expect(resp.Results[1].Error).To(ContainSubstring("failed to upgrade packages"))
		})
		It("never installs offline from a source without an index", func() {
			_, err := run("add-repository", false)
			Expect(err).NotTo(HaveOccurred())
			Expect(os.RemoveAll(listsDir)).To(Succeed())
			recorder.Reset()
			_, err = run("install", true)
			Expect(err).To(MatchError(ContainSubstring("APT has no package index for https://vendor.example/packages")))
			for _, call := range recorder.Calls("apt-get") {
				Expect(call.Args).NotTo(ContainElement("vendor-tool"))
			}
		})
		It("fails a settings renewal before upgrading", func() {
			seed(false)
			served.Store(armoredKeyring(other))
			req := sdktest.NewRequest("upgrade").Settings(main.APTSettings{Sources: item.Sources}).Build()
			_, err := sdktest.RunProvider(context.Background(), plugin, req)
			Expect(err).To(MatchError(ContainSubstring("fingerprint mismatch")))
			Expect(recorder.Calls("apt-get")).To(HaveLen(1))
			Expect(os.ReadFile(path)).To(Equal(original))
		})
		It("preserves the old file when a renewal download fails", func() {
			seed(false)
			served.Store([]byte(nil))
			_, err := run("add-repository", false)
			Expect(err).To(MatchError(ContainSubstring("empty response")))
			Expect(os.ReadFile(path)).To(Equal(original))
		})
		It("renews a shared key without claiming a missing key on upgrade", func() {
			seed(false)
			now = now.Add(-time.Hour)
			item.ID = "second owner"
			_, err := run("add-repository", false)
			Expect(err).NotTo(HaveOccurred())
			now = now.Add(time.Hour)
			resp, err := run("upgrade", false)
			Expect(err).NotTo(HaveOccurred())
			Expect(resp.Results[0].Changes).To(ContainElement(sdk.Change{Kind: "apt-keyring", Action: "updated", Name: path}))
			Expect(os.Remove(path)).To(Succeed())
			_, err = run("upgrade", false)
			Expect(err).NotTo(HaveOccurred())
			Expect(path).NotTo(BeAnExistingFile())
			Expect(downloads.Load()).To(Equal(int32(2)))
		})
		It("keeps a still expired download and continues", func() {
			seed(false)
			served.Store(original)
			_, err := run("add-repository", false)
			Expect(err).NotTo(HaveOccurred())
			Expect(downloads.Load()).To(Equal(int32(2)))
			Expect(os.ReadFile(path)).To(Equal(original))
			Expect(recorder.Calls("install")).To(HaveLen(2))
		})
		It("requires CA roots for a renewal", func() {
			seed(false)
			plugin.SetHTTPClient(nil)
			DeferCleanup(main.SetSystemCertPoolForTest(func() (*x509.CertPool, error) { return x509.NewCertPool(), nil }))
			_, err := run("add-repository", false)
			Expect(err).To(MatchError(ContainSubstring("no trusted CA")))
		})
		It("skips offline, valid and user-modified keyrings", func() {
			seed(false)
			_, err := run("add-repository", true)
			Expect(err).NotTo(HaveOccurred())
			now = now.Add(-time.Hour)
			_, err = run("add-repository", false)
			Expect(err).NotTo(HaveOccurred())
			Expect(downloads.Load()).To(Equal(int32(1)))
			now = now.Add(time.Hour)
			_, err = run("add-repository", false)
			Expect(err).NotTo(HaveOccurred())
			Expect(downloads.Load()).To(Equal(int32(2)))
			Expect(os.WriteFile(path, original, 0600)).To(Succeed())
			_, err = run("upgrade", false)
			Expect(err).NotTo(HaveOccurred())
			Expect(downloads.Load()).To(Equal(int32(2)))
			Expect(os.ReadFile(path)).To(Equal(original))
		})
		It("removes offline without refreshing", func() {
			seed(false)
			_, err := run("remove-repository", true)
			Expect(err).NotTo(HaveOccurred())
			Expect(path).NotTo(BeAnExistingFile())
			Expect(recorder.Calls("apt-get")).To(HaveLen(1))
		})
		It("advertises whole upgrade items", func() { Expect(plugin.Info().Catalog.UpgradeItem).To(BeTrue()) })
	})
	It("writes a deb822 .sources file, binary pinned keyring, and optional pin with one apt-get update", func() {
		src := main.APTSource{
			Name:           "github-cli",
			URI:            "https://cli.github.com/packages",
			Suites:         []string{"stable"},
			Components:     []string{"main"},
			Arch:           []string{"amd64", "arm64"},
			KeyURL:         server.URL + "/githubcli.gpg",
			KeyFingerprint: fingerprintOf(pinned),
			Pin:            &main.APTPin{Origin: "cli.github.com", Priority: 1000},
		}
		writeFakeReleaseIndex(listsDir, src.URI, "stable")

		resp, err := sdktest.RunProvider(context.Background(), plugin, sdktest.NewRequest("add-repository").
			Item(main.APTItem{
				PackagesItem: sdk.PackagesItem{ID: "GitHub CLI"},
				Sources:      []main.APTSource{src},
			}).
			Unattended(true).
			Build())
		Expect(err).NotTo(HaveOccurred())
		Expect(resp.Results).To(HaveLen(1))
		Expect(resp.Results[0].Item).To(Equal("GitHub CLI"))
		Expect(resp.Results[0].Status).To(Equal(sdk.StatusInstalled))

		keyPath := filepath.Join(etcDir, "keyrings", "github-cli.gpg")
		sourcePath := filepath.Join(etcDir, "sources.list.d", "github-cli.sources")
		pinPath := filepath.Join(etcDir, "preferences.d", "github-cli.pref")

		Expect(resp.Results[0].Changes).To(Equal([]sdk.Change{
			{Kind: "apt-keyring", Action: "created", Name: keyPath},
			{Kind: "apt-source", Action: "created", Name: sourcePath},
			{Kind: "apt-pin", Action: "created", Name: pinPath},
		}))

		// Keyring must contain ONLY the pinned key in binary format, without invoking gpg.
		Expect(recorder.Calls("gpg")).To(BeEmpty())
		keyBytes, err := os.ReadFile(keyPath)
		Expect(err).NotTo(HaveOccurred())
		entities, err := openpgp.ReadKeyRing(bytes.NewReader(keyBytes))
		Expect(err).NotTo(HaveOccurred())
		Expect(entities).To(HaveLen(1))
		Expect(fingerprintOf(entities[0])).To(Equal(fingerprintOf(pinned)))

		// Deb822 .sources content.
		sourceBytes, err := os.ReadFile(sourcePath)
		Expect(err).NotTo(HaveOccurred())
		Expect(string(sourceBytes)).To(Equal(
			"Types: deb\n" +
				"URIs: https://cli.github.com/packages\n" +
				"Suites: stable\n" +
				"Components: main\n" +
				"Architectures: amd64 arm64\n" +
				"Signed-By: " + keyPath + "\n",
		))

		// Preferences pin content.
		pinBytes, err := os.ReadFile(pinPath)
		Expect(err).NotTo(HaveOccurred())
		Expect(string(pinBytes)).To(Equal("Package: *\nPin: origin cli.github.com\nPin-Priority: 1000\n"))

		// One apt-get update.
		Expect(recorder.Calls("apt-get")).To(Equal([]sdktest.Call{
			{Args: []string{"update"}, ElevationRequested: true},
		}))

		// Temp files are cleaned up.
		for _, call := range recorder.Calls("install") {
			Expect(call.Args[:3]).To(Equal([]string{"-D", "-m", "0644"}))
			_, statErr := os.Stat(call.Args[3])
			Expect(os.IsNotExist(statErr)).To(BeTrue(), "temp file %s should be cleaned up", call.Args[3])
		}
	})

	It("defaults Architectures to the host dpkg architecture when arch is omitted and omits Components for flat repos", func() {
		src := main.APTSource{
			Name:           "typora",
			URI:            "https://typora.io/linux",
			Suites:         []string{"./"},
			KeyURL:         server.URL + "/typora.asc",
			KeyFingerprint: fingerprintOf(pinned),
		}
		writeFakeReleaseIndex(listsDir, src.URI, "./")

		_, err := sdktest.RunProvider(context.Background(), plugin, sdktest.NewRequest("add-repository").
			Environment(sdk.Environment{OS: "linux", Arch: "arm64"}).
			Item(main.APTItem{
				PackagesItem: sdk.PackagesItem{ID: "Typora"},
				Sources:      []main.APTSource{src},
			}).
			Unattended(true).
			Build())
		Expect(err).NotTo(HaveOccurred())

		sourcePath := filepath.Join(etcDir, "sources.list.d", "typora.sources")
		content, err := os.ReadFile(sourcePath)
		Expect(err).NotTo(HaveOccurred())
		Expect(string(content)).To(ContainSubstring("Suites: ./\n"))
		Expect(string(content)).NotTo(ContainSubstring("Components:"))
		Expect(string(content)).To(ContainSubstring("Architectures: arm64\n"))
	})

	It("fails and writes nothing when the downloaded key fingerprint does not match the pin", func() {
		served.Store(armoredKeyring(other))
		src := main.APTSource{
			Name:           "bad-key",
			URI:            "https://example.test/repo",
			Suites:         []string{"stable"},
			Components:     []string{"main"},
			KeyURL:         server.URL + "/wrong.asc",
			KeyFingerprint: fingerprintOf(pinned),
		}

		resp, err := sdktest.RunProvider(context.Background(), plugin, sdktest.NewRequest("add-repository").
			Item(main.APTItem{
				PackagesItem: sdk.PackagesItem{ID: "BadApp"},
				Sources:      []main.APTSource{src},
			}).
			Unattended(true).
			Build())
		Expect(err).To(HaveOccurred())
		Expect(err.Error()).To(ContainSubstring("fingerprint mismatch"))
		Expect(err.Error()).To(ContainSubstring(fingerprintOf(pinned)))
		Expect(err.Error()).To(ContainSubstring(fingerprintOf(other)))
		Expect(resp.Results).To(HaveLen(1))
		Expect(resp.Results[0].Status).To(Equal(sdk.StatusFailed))
		Expect(recorder.Calls("install")).To(BeEmpty())
	})

	It("skips writing both source and key when a pre-existing unowned .list file already configures the same URI (#705)", func() {
		sourcesDir := filepath.Join(etcDir, "sources.list.d")
		Expect(os.MkdirAll(sourcesDir, 0o755)).To(Succeed())
		existingPath := filepath.Join(sourcesDir, "user-gh.list")
		Expect(os.WriteFile(existingPath, []byte("deb [signed-by=/usr/share/keyrings/user.gpg] https://cli.github.com/packages/ stable main\n"), 0o644)).To(Succeed())

		src := main.APTSource{
			Name:           "github-cli",
			URI:            "https://cli.github.com/packages",
			Suites:         []string{"stable"},
			Components:     []string{"main"},
			KeyURL:         server.URL + "/gh.gpg",
			KeyFingerprint: fingerprintOf(pinned),
		}

		resp, err := sdktest.RunProvider(context.Background(), plugin, sdktest.NewRequest("add-repository").
			Item(main.APTItem{
				PackagesItem: sdk.PackagesItem{ID: "GitHub CLI"},
				Sources:      []main.APTSource{src},
			}).
			Settings(main.APTSettings{SkipUpdate: true}).
			Unattended(true).
			Build())
		Expect(err).NotTo(HaveOccurred())
		Expect(resp.Results).To(HaveLen(1))
		Expect(resp.Results[0].Status).To(Equal(sdk.StatusSkipped))
		Expect(resp.Results[0].Changes).To(HaveLen(1))
		Expect(resp.Results[0].Changes[0].Action).To(Equal("skipped"))
		Expect(resp.Results[0].Changes[0].Detail["reason"]).To(Equal("pre-existing"))
		Expect(recorder.Calls("install")).To(BeEmpty())

		_, err = os.Stat(filepath.Join(etcDir, "sources.list.d", "github-cli.sources"))
		Expect(os.IsNotExist(err)).To(BeTrue())
		_, err = os.Stat(filepath.Join(etcDir, "keyrings", "github-cli.gpg"))
		Expect(os.IsNotExist(err)).To(BeTrue())
	})

	It("skips when a pre-existing unowned deb822 .sources file configures the URI, but ignores disabled stanzas", func() {
		sourcesDir := filepath.Join(etcDir, "sources.list.d")
		Expect(os.MkdirAll(sourcesDir, 0o755)).To(Succeed())
		existingPath := filepath.Join(sourcesDir, "custom.sources")
		Expect(os.WriteFile(existingPath, []byte("Enabled: no\nTypes: deb\nURIs: https://cli.github.com/packages\nSuites: stable\n"), 0o644)).To(Succeed())

		src := main.APTSource{
			Name:           "github-cli",
			URI:            "https://cli.github.com/packages",
			Suites:         []string{"stable"},
			Components:     []string{"main"},
			KeyURL:         server.URL + "/gh.gpg",
			KeyFingerprint: fingerprintOf(pinned),
		}

		// Disabled stanza does not block writing.
		writeFakeReleaseIndex(listsDir, src.URI, "stable")
		resp, err := sdktest.RunProvider(context.Background(), plugin, sdktest.NewRequest("add-repository").
			Item(main.APTItem{
				PackagesItem: sdk.PackagesItem{ID: "GitHub CLI"},
				Sources:      []main.APTSource{src},
			}).
			Settings(main.APTSettings{SkipUpdate: true}).
			Unattended(true).
			Build())
		Expect(err).NotTo(HaveOccurred())
		Expect(resp.Results[0].Status).To(Equal(sdk.StatusInstalled))
	})

	It("leaves a verified pre-existing unowned keyring untouched and never deletes it on remove-repository", func() {
		keyringsDir := filepath.Join(etcDir, "keyrings")
		Expect(os.MkdirAll(keyringsDir, 0o755)).To(Succeed())
		keyPath := filepath.Join(keyringsDir, "vendor.gpg")
		var userKeyBuf bytes.Buffer
		Expect(pinned.Serialize(&userKeyBuf)).To(Succeed())
		userKeyBytes := userKeyBuf.Bytes()
		Expect(os.WriteFile(keyPath, userKeyBytes, 0o644)).To(Succeed())

		src := main.APTSource{
			Name:           "vendor",
			URI:            "https://vendor.example/apt",
			Suites:         []string{"stable"},
			Components:     []string{"main"},
			KeyURL:         server.URL + "/vendor.asc",
			KeyFingerprint: fingerprintOf(pinned),
		}
		writeFakeReleaseIndex(listsDir, src.URI, "stable")

		addResp, err := sdktest.RunProvider(context.Background(), plugin, sdktest.NewRequest("add-repository").
			Item(main.APTItem{
				PackagesItem: sdk.PackagesItem{ID: "VendorApp"},
				Sources:      []main.APTSource{src},
			}).
			Settings(main.APTSettings{SkipUpdate: true}).
			Unattended(true).
			Build())
		Expect(err).NotTo(HaveOccurred())
		Expect(addResp.Results[0].Changes).To(ContainElement(sdk.Change{
			Kind:   "apt-keyring",
			Action: "skipped",
			Name:   keyPath,
			Detail: map[string]any{"reason": "pre-existing"},
		}))
		Expect(os.ReadFile(keyPath)).To(Equal(userKeyBytes))

		// Removing the repository removes DevEx's .sources file but preserves the user's keyring.
		rmResp, err := sdktest.RunProvider(context.Background(), plugin, sdktest.NewRequest("remove-repository").
			Item(main.APTItem{
				PackagesItem: sdk.PackagesItem{ID: "VendorApp"},
				Sources:      []main.APTSource{{Name: "vendor"}},
			}).
			Settings(main.APTSettings{SkipUpdate: true}).
			Unattended(true).
			Build())
		Expect(err).NotTo(HaveOccurred())
		Expect(rmResp.Results[0].Status).To(Equal(sdk.StatusRemoved))
		Expect(rmResp.Results[0].Changes).To(Equal([]sdk.Change{
			{Kind: "apt-source", Action: "removed", Name: filepath.Join(etcDir, "sources.list.d", "vendor.sources")},
		}))
		Expect(os.ReadFile(keyPath)).To(Equal(userKeyBytes))
	})

	It("requires elevation for standard /etc/apt paths and runs unprivileged for temp paths", func() {
		testhost.SkipOnWindows(GinkgoT(), "apt paths are absolute only on a POSIX host")
		Expect(main.NeedsElevation("/etc/apt/sources.list.d/github-cli.sources")).To(BeTrue())
		Expect(main.NeedsElevation("/etc/apt/keyrings/github-cli.gpg")).To(BeTrue())
		Expect(main.NeedsElevation("/etc/apt/preferences.d/github-cli")).To(BeTrue())
		Expect(main.NeedsElevation("/usr/share/keyrings/vendor.gpg")).To(BeTrue())
		Expect(main.NeedsElevation(filepath.Join(etcDir, "sources.list.d", "x.sources"))).To(BeFalse())
	})

	Describe("PinnedAPTKey and DearmorPublicKey", func() {
		It("accepts binary keyrings and spaced lowercase 0x pins", func() {
			var binary bytes.Buffer
			Expect(pinned.Serialize(&binary)).To(Succeed())
			fp := fingerprintOf(pinned)
			spaced := "0x" + strings.ToLower(fp[:20]+" "+fp[20:])
			got, err := main.PinnedAPTKey(binary.Bytes(), spaced)
			Expect(err).NotTo(HaveOccurred())
			entities, err := openpgp.ReadKeyRing(bytes.NewReader(got))
			Expect(err).NotTo(HaveOccurred())
			Expect(entities).To(HaveLen(1))
			Expect(fingerprintOf(entities[0])).To(Equal(fp))
		})

		It("rejects downloads that are not GPG keys", func() {
			_, err := main.PinnedAPTKey([]byte("<html>not a key</html>"), fingerprintOf(pinned))
			Expect(err).To(MatchError(ContainSubstring("cannot parse")))
		})

		readFixture := func(name string) []byte {
			data, err := os.ReadFile(filepath.Join("testdata", name))
			Expect(err).NotTo(HaveOccurred())
			return data
		}

		It("dearmors multiple ASCII-armored public key blocks and rejects malformed blocks", func() {
			microsoft := string(readFixture("microsoft.asc"))
			docker := string(readFixture("docker.asc"))

			armored := append(readFixture("microsoft.asc"), readFixture("docker.asc")...)
			Expect(main.DearmorPublicKey(armored)).To(Equal(readFixture("microsoft-docker.gpg")))

			_, err := main.DearmorPublicKey([]byte("-----BEGIN PGP PUBLIC KEY BLOCK-----\n\n-----END PGP PUBLIC KEY BLOCK-----\n"))
			Expect(err).To(HaveOccurred())

			truncated := strings.Replace(microsoft, "-----END PGP PUBLIC KEY BLOCK-----", "", 1)
			_, err = main.DearmorPublicKey([]byte(truncated + docker))
			Expect(err).To(MatchError(ContainSubstring("missing its END line")))

			commented := "# vendor signing key\n" + microsoft
			Expect(main.DearmorPublicKey([]byte(commented + docker))).To(Equal(readFixture("microsoft-docker.gpg")))
		})
	})
})
