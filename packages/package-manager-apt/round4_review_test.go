package main_test

import (
	"bytes"
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/ProtonMail/go-crypto/openpgp"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	main "github.com/jameswlane/devex/packages/package-manager-apt"
	sdk "github.com/jameswlane/devex/packages/plugin-sdk"
	"github.com/jameswlane/devex/packages/plugin-sdk/sdktest"
)

var _ = Describe("APT plugin round-4 review fixes (items 1, 2, 5, 6, 8, 10)", func() {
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
		keyA, keyB = testGPGKey("r4VendorA"), testGPGKey("r4VendorB")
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

	Context("Item 1: add-repository ignores skip_update when it creates or updates a source", func() {
		It("runs apt-get update and reports refreshed when configured skip_update is true and a new source is written", func() {
			src := main.APTSource{
				Name:           "github-cli",
				URI:            "https://cli.github.com/packages",
				Suites:         []string{"stable"},
				Components:     []string{"main"},
				KeyURL:         server.URL + "/key-a.asc",
				KeyFingerprint: fingerprintOf(keyA),
			}
			writeFakeReleaseIndex(listsDir, src.URI, "stable")

			resp, err := sdktest.RunProvider(context.Background(), plugin, sdktest.NewRequest("add-repository").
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
			Expect(string(resp.Results[0].Data)).To(Equal(`{"lists":"refreshed"}`))
			Expect(recorder.Calls("apt-get")).To(Equal([]sdktest.Call{
				{Args: []string{"update"}, ElevationRequested: true},
			}))

			// Re-running add-repository when the source is unchanged honors skip_update.
			resp2, err := sdktest.RunProvider(context.Background(), plugin, sdktest.NewRequest("add-repository").
				Item(main.APTItem{
					PackagesItem: sdk.PackagesItem{ID: "GitHub CLI", Packages: []string{"gh"}},
					Sources:      []main.APTSource{src},
				}).
				Settings(main.APTSettings{SkipUpdate: true}).
				Unattended(true).
				Build())
			Expect(err).NotTo(HaveOccurred())
			Expect(resp2.Results[0].Status).To(Equal(sdk.StatusInstalled))
			Expect(string(resp2.Results[0].Data)).To(Equal(`{"lists":"skipped"}`))
			Expect(recorder.Calls("apt-get")).To(HaveLen(1))
		})
	})

	Context("Item 2: a missing release index forces a refresh, even with skip_update", func() {
		It("forces apt-get update when lists are fresh and populated but a DevEx-configured source is missing its release file", func() {
			src := main.APTSource{
				Name:           "mirror-recover",
				URI:            "https://recover.example/repo",
				Suites:         []string{"stable"},
				Components:     []string{"main"},
				KeyURL:         server.URL + "/key-a.asc",
				KeyFingerprint: fingerprintOf(keyA),
			}

			// First run writes the source, but the mirror is down so no release file lands.
			firstResp, firstErr := sdktest.RunProvider(context.Background(), plugin, sdktest.NewRequest("add-repository").
				Item(main.APTItem{PackagesItem: sdk.PackagesItem{ID: "RecoverApp"}, Sources: []main.APTSource{src}}).
				Settings(main.APTSettings{ListsMaxAge: "15m"}).
				Unattended(true).
				Build())
			Expect(firstErr).To(HaveOccurred())
			Expect(firstResp.Results[0].Status).To(Equal(sdk.StatusFailed))
			Expect(recorder.Calls("apt-get")).To(HaveLen(1))

			// Populate listsDir with distro *_Packages and a fresh mtime within lists_max_age.
			Expect(os.WriteFile(filepath.Join(listsDir, "archive.ubuntu.com_ubuntu_dists_noble_main_binary-amd64_Packages"), []byte("Package: jq\n"), 0o644)).To(Succeed())
			freshTime := now.Add(-2 * time.Minute)
			Expect(os.Chtimes(listsDir, freshTime, freshTime)).To(Succeed())

			// Re-run while mirror is still missing release file: must NOT treat lists as fresh;
			// it must invoke apt-get update a second time rather than waiting for lists_max_age.
			secondResp, secondErr := sdktest.RunProvider(context.Background(), plugin, sdktest.NewRequest("add-repository").
				Item(main.APTItem{PackagesItem: sdk.PackagesItem{ID: "RecoverApp"}, Sources: []main.APTSource{src}}).
				Settings(main.APTSettings{ListsMaxAge: "15m"}).
				Unattended(true).
				Build())
			Expect(secondErr).To(HaveOccurred())
			Expect(secondResp.Results[0].Status).To(Equal(sdk.StatusFailed))
			Expect(recorder.Calls("apt-get")).To(HaveLen(2))
		})

		It("refreshes despite skip_update while a DevEx source has no release index, then honours it once the index exists", func() {
			src := main.APTSource{
				Name:           "mirror-skip",
				URI:            "https://skip.example/repo",
				Suites:         []string{"stable"},
				Components:     []string{"main"},
				KeyURL:         server.URL + "/key-a.asc",
				KeyFingerprint: fingerprintOf(keyA),
			}
			item := main.APTItem{PackagesItem: sdk.PackagesItem{ID: "SkipApp", Packages: []string{"skip-pkg"}}, Sources: []main.APTSource{src}}
			skip := main.APTSettings{SkipUpdate: true, ListsMaxAge: "15m"}

			// Preparation writes the source while the mirror is down: it refreshes
			// (the write overrides skip_update) and fails on the missing index.
			prepResp, prepErr := sdktest.RunProvider(context.Background(), plugin, sdktest.NewRequest("add-repository").
				Item(item).Settings(skip).Unattended(true).Build())
			Expect(prepErr).To(HaveOccurred())
			Expect(prepResp.Results[0].Status).To(Equal(sdk.StatusFailed))
			Expect(recorder.Calls("apt-get")).To(HaveLen(1))

			// Retry with the source unchanged and skip_update still set: the
			// missing index forces another refresh, for prep and for install,
			// and the package is never installed from other repositories.
			retryResp, retryErr := sdktest.RunProvider(context.Background(), plugin, sdktest.NewRequest("add-repository").
				Item(item).Settings(skip).Unattended(true).Build())
			Expect(retryErr).To(HaveOccurred())
			Expect(retryResp.Results[0].Error).To(ContainSubstring("has no package index"))
			Expect(recorder.Calls("apt-get")).To(HaveLen(2))

			installResp, installErr := sdktest.RunProvider(context.Background(), plugin, sdktest.NewRequest(sdk.CommandInstall).
				Item(item).Settings(skip).Unattended(true).Build())
			Expect(installErr).To(HaveOccurred())
			Expect(installResp.Results[0].Status).To(Equal(sdk.StatusFailed))
			Expect(recorder.Calls("apt-get")).To(Equal([]sdktest.Call{
				{Args: []string{"update"}, ElevationRequested: true},
				{Args: []string{"update"}, ElevationRequested: true},
				{Args: []string{"update"}, ElevationRequested: true},
			}))

			// Once the mirror recovered and apt has the index, skip_update holds.
			writeFakeReleaseIndex(listsDir, src.URI, "stable")
			// (The fake dpkg-query never reports the package installed, so only
			// the apt-get calls are checked: install runs with no refresh.)
			_, _ = sdktest.RunProvider(context.Background(), plugin, sdktest.NewRequest(sdk.CommandInstall).
				Item(item).Settings(skip).Unattended(true).Build())
			calls := recorder.Calls("apt-get")
			Expect(calls).To(HaveLen(4))
			Expect(calls[3].Args).To(Equal([]string{"install", "-y", "skip-pkg"}))
		})
	})

	Context("Round 6: package indexes are checked through apt-get indextargets", func() {
		var src main.APTSource
		install := func(source main.APTSource) (sdk.Response, error) {
			return sdktest.RunProvider(context.Background(), plugin, sdktest.NewRequest(sdk.CommandInstall).
				Item(main.APTItem{PackagesItem: sdk.PackagesItem{ID: "VendorApp", Packages: []string{"vendor-pkg"}}, Sources: []main.APTSource{source}}).
				Unattended(true).Build())
		}
		BeforeEach(func() {
			src = main.APTSource{
				Name:           "vendor",
				URI:            "https://vendor.example/apt",
				Suites:         []string{"stable"},
				Components:     []string{"main"},
				KeyURL:         server.URL + "/key-a.asc",
				KeyFingerprint: fingerprintOf(keyA),
			}
		})

		It("fails when the Release file is present but the Packages index is missing", func() {
			// The Codex reproduction: InRelease kept, Packages gone; apt would
			// then take the package from the distribution.
			writeFakeRelease(listsDir, src.URI, "stable", "main")
			resp, err := install(src)
			Expect(err).To(HaveOccurred())
			Expect(resp.Results[0].Status).To(Equal(sdk.StatusFailed))
			Expect(resp.Results[0].Error).To(ContainSubstring("APT has no package index for https://vendor.example/apt stable main"))
			for _, call := range recorder.Calls("apt-get") {
				Expect(call.Args).NotTo(ContainElement("vendor-pkg"))
			}
		})

		It("fails when a Packages index survives but the Release file is gone", func() {
			Expect(os.WriteFile(fakeIndexFile(listsDir, src.URI, "stable", "main"), []byte("Package: x\n"), 0o644)).To(Succeed())
			resp, err := install(src)
			Expect(err).To(HaveOccurred())
			Expect(resp.Results[0].Error).To(ContainSubstring("APT has no package index for https://vendor.example/apt stable;"))
		})

		It("forces a refresh with skip_update when the Release file is gone", func() {
			// The first call writes the source; the second sees it unchanged,
			// so only the missing Release file can force the refresh.
			writeFakeReleaseIndex(listsDir, src.URI, "stable")
			_, _ = install(src)
			Expect(os.Remove(fakeSuitePrefix(listsDir, src.URI, "stable") + "_InRelease")).To(Succeed())
			updates := func() int {
				n := 0
				for _, call := range recorder.Calls("apt-get") {
					if len(call.Args) == 1 && call.Args[0] == "update" {
						n++
					}
				}
				return n
			}
			before := updates()
			_, _ = sdktest.RunProvider(context.Background(), plugin, sdktest.NewRequest(sdk.CommandInstall).
				Item(main.APTItem{PackagesItem: sdk.PackagesItem{ID: "VendorApp", Packages: []string{"vendor-pkg"}}, Sources: []main.APTSource{src}}).
				Settings(main.APTSettings{SkipUpdate: true}).
				Unattended(true).Build())
			Expect(updates()).To(Equal(before + 1))
		})

		It("fails when one configured component's Packages index is missing", func() {
			src.Components = []string{"main", "extras"}
			writeFakeRelease(listsDir, src.URI, "stable", "main", "extras")
			Expect(os.WriteFile(fakeIndexFile(listsDir, src.URI, "stable", "main"), []byte("Package: x\n"), 0o644)).To(Succeed())
			resp, err := install(src)
			Expect(err).To(HaveOccurred())
			Expect(resp.Results[0].Error).To(ContainSubstring("APT has no package index for https://vendor.example/apt stable extras"))
		})

		It("fails when the repository does not publish a configured component", func() {
			src.Components = []string{"main", "extras"}
			writeFakeRelease(listsDir, src.URI, "stable", "main")
			Expect(os.WriteFile(fakeIndexFile(listsDir, src.URI, "stable", "main"), []byte("Package: x\n"), 0o644)).To(Succeed())
			resp, err := install(src)
			Expect(err).To(HaveOccurred())
			Expect(resp.Results[0].Error).To(ContainSubstring("APT has no package index for https://vendor.example/apt stable extras"))
		})

		It("ignores an architecture the Release file does not publish", func() {
			writeFakeReleaseIndex(listsDir, src.URI, "stable")
			DeferCleanup(main.SetIndexTargetsForTesting(func(ctx context.Context, sourceFile, lists string) ([]main.APTIndexTarget, error) {
				targets, err := fakeIndexTargets(ctx, sourceFile, lists)
				return append(targets, main.APTIndexTarget{
					Release: "stable", Component: "main", MetaKey: "main/binary-arm64/Packages",
					Filename: fakeSuitePrefix(lists, src.URI, "stable") + "_main_binary-arm64_Packages",
				}), err
			}))
			_, _ = install(src)
			Expect(recorder.Calls("apt-get")).To(ContainElement(sdktest.Call{Args: []string{"install", "-y", "vendor-pkg"}, ElevationRequested: true}))
		})

		writeRelease := func(content string) {
			Expect(os.WriteFile(fakeSuitePrefix(listsDir, src.URI, "stable")+"_InRelease", []byte(content), 0o644)).To(Succeed())
		}
		installed := func() bool {
			return slices.ContainsFunc(recorder.Calls("apt-get"), func(c sdktest.Call) bool {
				return slices.Equal(c.Args, []string{"install", "-y", "vendor-pkg"})
			})
		}

		It("reads checksum entries separated by tabs and starting on the field's own line", func() {
			writeRelease("Suite: stable\nSHA256: " + strings.Repeat("a", 64) + "\t100\tmain/binary-amd64/Packages\n")
			Expect(os.WriteFile(fakeIndexFile(listsDir, src.URI, "stable", "main"), []byte("Package: x\n"), 0o644)).To(Succeed())
			_, _ = install(src)
			Expect(installed()).To(BeTrue())
		})

		It("treats a zero-padded size as an empty index apt doesn't store", func() {
			writeRelease("Suite: stable\nSHA256:\n " + strings.Repeat("a", 64) + " 0000 main/binary-amd64/Packages\n")
			_, _ = install(src)
			Expect(installed()).To(BeTrue())
		})

		It("ignores index-like continuation lines outside the checksum fields", func() {
			writeRelease("Suite: stable\nDescription: vendor\n " + strings.Repeat("a", 64) + " 0 main/binary-amd64/Packages\n")
			resp, err := install(src)
			Expect(err).To(HaveOccurred())
			Expect(resp.Results[0].Error).To(ContainSubstring("APT has no package index for https://vendor.example/apt stable main"))
			Expect(installed()).To(BeFalse())
		})

		DescribeTable("requires the binary-all index exactly when apt downloads it",
			func(releaseHeader string, arch []string, required bool) {
				src.Arch = arch
				writeRelease("Suite: stable\n" + releaseHeader + "SHA256:\n " +
					strings.Repeat("a", 64) + " 100 main/binary-amd64/Packages\n " +
					strings.Repeat("b", 64) + " 100 main/binary-all/Packages\n")
				Expect(os.WriteFile(fakeIndexFile(listsDir, src.URI, "stable", "main"), []byte("Package: x\n"), 0o644)).To(Succeed())
				DeferCleanup(main.SetIndexTargetsForTesting(func(ctx context.Context, sourceFile, lists string) ([]main.APTIndexTarget, error) {
					targets, err := fakeIndexTargets(ctx, sourceFile, lists)
					return append(targets, main.APTIndexTarget{
						Release: "stable", Component: "main", MetaKey: "main/binary-all/Packages",
						Filename: fakeSuitePrefix(lists, src.URI, "stable") + "_main_binary-all_Packages",
					}), err
				}))
				_, _ = install(src)
				Expect(installed()).To(Equal(!required))
			},
			Entry("skipped for No-Support-for-Architecture-all: Packages", "No-Support-for-Architecture-all: Packages\n", nil, false),
			Entry("skipped when the list also names Translations", "No-Support-for-Architecture-all: Packages Translations\n", nil, false),
			Entry("skipped when Architectures doesn't list all", "Architectures: amd64 arm64\n", nil, false),
			Entry("skipped when folded Architectures doesn't list all", "Architectures: amd64\n arm64\n", nil, false),
			Entry("required when Architectures lists all", "Architectures: amd64 all\n", nil, true),
			Entry("required when folded Architectures lists all", "Architectures: amd64\n all\n", nil, true),
			Entry("required for an empty Architectures field", "Architectures:\n", nil, true),
			Entry("required for a lowercase packages entry, which apt ignores", "No-Support-for-Architecture-all: packages\n", nil, true),
			Entry("required for a tab-separated list, which apt doesn't split", "No-Support-for-Architecture-all: Packages\tTranslations\n", nil, true),
			Entry("required when the source lists arch all explicitly", "No-Support-for-Architecture-all: Packages\n", []string{"amd64", "all"}, true),
			Entry("required without either field", "", nil, true),
			Entry("skipped when a fold keeps a space after Packages, which apt splits off", "No-Support-for-Architecture-all: Packages \n Translations\n", nil, false),
			Entry("required when a fold keeps a space after all, which apt splits off", "Architectures: amd64 all \n arm64\n", nil, true),
		)

		It("matches the root flat suite, which apt reports as an empty RELEASE", func() {
			src.Suites = []string{"/"}
			src.Components = nil
			// apt's real names for this source: vendor.example_apt_InRelease, vendor.example_apt_Packages.
			prefix := filepath.Join(listsDir, "vendor.example_apt")
			Expect(os.WriteFile(prefix+"_InRelease", []byte("SHA256:\n "+strings.Repeat("a", 64)+" 100 Packages\n"), 0o644)).To(Succeed())
			Expect(os.WriteFile(prefix+"_Packages", []byte("Package: x\n"), 0o644)).To(Succeed())
			DeferCleanup(main.SetIndexTargetsForTesting(func(context.Context, string, string) ([]main.APTIndexTarget, error) {
				return []main.APTIndexTarget{{Release: "", Component: "", MetaKey: "Packages", Filename: prefix + "_Packages"}}, nil
			}))
			_, _ = install(src)
			Expect(installed()).To(BeTrue())
		})

		It("accepts a Packages index that apt keeps compressed", func() {
			writeFakeRelease(listsDir, src.URI, "stable", "main")
			Expect(os.WriteFile(fakeIndexFile(listsDir, src.URI, "stable", "main")+".lz4", []byte("lz4"), 0o644)).To(Succeed())
			_, _ = install(src)
			Expect(recorder.Calls("apt-get")).To(ContainElement(sdktest.Call{Args: []string{"install", "-y", "vendor-pkg"}, ElevationRequested: true}))
		})

		It("fails when one of two suites has no package index", func() {
			src.Suites = []string{"stable", "extra"}
			writeFakeReleaseIndex(listsDir, src.URI, "stable")
			resp, err := install(src)
			Expect(err).To(HaveOccurred())
			Expect(resp.Results[0].Error).To(ContainSubstring("APT has no package index for https://vendor.example/apt extra"))
		})

		It("fails the item when apt-get indextargets itself fails", func() {
			DeferCleanup(main.SetIndexTargetsForTesting(func(context.Context, string, string) ([]main.APTIndexTarget, error) {
				return nil, errors.New("apt-get indextargets: exit status 100")
			}))
			resp, err := install(src)
			Expect(err).To(HaveOccurred())
			Expect(resp.Results[0].Error).To(ContainSubstring("check the APT package index for https://vendor.example/apt: apt-get indextargets: exit status 100"))
		})

		It("asks apt about only DevEx's own sources file and the plugin's lists directory", func() {
			var gotSource, gotLists string
			DeferCleanup(main.SetIndexTargetsForTesting(func(_ context.Context, sourceFile, lists string) ([]main.APTIndexTarget, error) {
				gotSource, gotLists = sourceFile, lists
				return nil, nil
			}))
			_, _ = install(src)
			Expect(gotSource).To(Equal(filepath.Join(etcDir, "sources.list.d", "vendor.sources")))
			Expect(gotLists).To(Equal(listsDir))
		})
	})

	Context("Item 5: conflicting same-name definitions inside one owner are rejected and identical duplicates are deduplicated", func() {
		It("rejects conflicting same-name definitions within one item before writing anything while valid items succeed", func() {
			src1 := main.APTSource{
				Name:           "dup-repo",
				URI:            "https://dup.example/apt",
				Suites:         []string{"stable"},
				Components:     []string{"main"},
				KeyURL:         server.URL + "/key-a.asc",
				KeyFingerprint: fingerprintOf(keyA),
			}
			src2 := src1
			src2.Suites = []string{"testing"}

			goodSrc := main.APTSource{
				Name:           "valid-repo",
				URI:            "https://valid.example/apt",
				Suites:         []string{"stable"},
				Components:     []string{"main"},
				KeyURL:         server.URL + "/key-b.asc",
				KeyFingerprint: fingerprintOf(keyB),
			}
			writeFakeReleaseIndex(listsDir, goodSrc.URI, "stable")

			resp, err := sdktest.RunProvider(context.Background(), plugin, sdktest.NewRequest("add-repository").
				Items(
					main.APTItem{
						PackagesItem: sdk.PackagesItem{ID: "ConflictingApp"},
						Sources:      []main.APTSource{src1, src2},
					},
					main.APTItem{
						PackagesItem: sdk.PackagesItem{ID: "GoodApp"},
						Sources:      []main.APTSource{goodSrc},
					},
				).
				Unattended(true).
				Build())
			Expect(err).To(HaveOccurred())
			Expect(resp.Results).To(HaveLen(2))

			conflictRes, _ := resp.ResultFor("ConflictingApp")
			Expect(conflictRes.Status).To(Equal(sdk.StatusFailed))
			Expect(conflictRes.Error).To(ContainSubstring(`conflicting definitions for source "dup-repo"`))
			Expect(filepath.Join(etcDir, "sources.list.d", "dup-repo.sources")).NotTo(BeAnExistingFile())
			Expect(filepath.Join(etcDir, "keyrings", "dup-repo.gpg")).NotTo(BeAnExistingFile())

			goodRes, _ := resp.ResultFor("GoodApp")
			Expect(goodRes.Status).To(Equal(sdk.StatusInstalled))
			Expect(filepath.Join(etcDir, "sources.list.d", "valid-repo.sources")).To(BeAnExistingFile())
		})

		It("rejects conflicting same-name definitions inside settings.sources before writing anything", func() {
			src1 := main.APTSource{
				Name:           "corp",
				URI:            "https://corp.example/apt",
				Suites:         []string{"stable"},
				Components:     []string{"main"},
				KeyURL:         server.URL + "/key-a.asc",
				KeyFingerprint: fingerprintOf(keyA),
			}
			src2 := src1
			src2.KeyURL = server.URL + "/key-b.asc"
			src2.KeyFingerprint = fingerprintOf(keyB)

			_, err := sdktest.RunProvider(context.Background(), plugin, sdktest.NewRequest("add-repository").
				Settings(main.APTSettings{Sources: []main.APTSource{src1, src2}}).
				Unattended(true).
				Build())
			Expect(err).To(MatchError(ContainSubstring(`conflicting definitions for source "corp"`)))
			Expect(filepath.Join(etcDir, "sources.list.d", "corp.sources")).NotTo(BeAnExistingFile())
			Expect(filepath.Join(etcDir, "keyrings", "corp.gpg")).NotTo(BeAnExistingFile())
		})

		It("deduplicates identical same-name definitions within one item and runs apt-get update only once", func() {
			src := main.APTSource{
				Name:           "dedupe-repo",
				URI:            "https://dedupe.example/apt",
				Suites:         []string{"stable"},
				Components:     []string{"main"},
				KeyURL:         server.URL + "/key-a.asc",
				KeyFingerprint: fingerprintOf(keyA),
			}
			writeFakeReleaseIndex(listsDir, src.URI, "stable")

			resp, err := sdktest.RunProvider(context.Background(), plugin, sdktest.NewRequest("add-repository").
				Item(main.APTItem{
					PackagesItem: sdk.PackagesItem{ID: "DedupeApp"},
					Sources:      []main.APTSource{src, src},
				}).
				Unattended(true).
				Build())
			Expect(err).NotTo(HaveOccurred())
			Expect(resp.Results).To(HaveLen(1))
			Expect(resp.Results[0].Status).To(Equal(sdk.StatusInstalled))
			Expect(recorder.Calls("apt-get")).To(Equal([]sdktest.Call{
				{Args: []string{"update"}, ElevationRequested: true},
			}))
		})
	})

	Context("Item 8: expected fingerprint stored on the source record enforces multi-owner agreement even with a pre-existing keyring", func() {
		It("fails a second owner whose fingerprint differs regardless of keyring ownership", func() {
			keyringsDir := filepath.Join(etcDir, "keyrings")
			Expect(os.MkdirAll(keyringsDir, 0o755)).To(Succeed())
			keyPath := filepath.Join(keyringsDir, "preexist-shared.gpg")

			// Write a pre-existing unowned binary keyring matching keyA.
			var keyABuf bytes.Buffer
			Expect(keyA.Serialize(&keyABuf)).To(Succeed())
			Expect(os.WriteFile(keyPath, keyABuf.Bytes(), 0o644)).To(Succeed())

			srcA := main.APTSource{
				Name:           "preexist-shared",
				URI:            "https://preexist-shared.example/apt",
				Suites:         []string{"stable"},
				Components:     []string{"main"},
				Arch:           []string{"amd64"},
				KeyURL:         server.URL + "/key-a.asc",
				KeyFingerprint: fingerprintOf(keyA),
			}
			writeFakeReleaseIndex(listsDir, srcA.URI, "stable")

			// AppA creates the DevEx-owned .sources file while leaving the pre-existing keyring unowned.
			respA, err := sdktest.RunProvider(context.Background(), plugin, sdktest.NewRequest("add-repository").
				Item(main.APTItem{PackagesItem: sdk.PackagesItem{ID: "AppA"}, Sources: []main.APTSource{srcA}}).
				Unattended(true).
				Build())
			Expect(err).NotTo(HaveOccurred())
			Expect(respA.Results[0].Status).To(Equal(sdk.StatusInstalled))

			// Even if the unowned keyring is removed from disk (or replaced with keyB),
			// AppB with identical .sources content but keyB's fingerprint MUST fail because
			// the source ownership record itself carries keyA's expected fingerprint.
			Expect(os.Remove(keyPath)).To(Succeed())
			srcB := srcA
			srcB.KeyURL = server.URL + "/key-b.asc"
			srcB.KeyFingerprint = fingerprintOf(keyB)
			respB, err := sdktest.RunProvider(context.Background(), plugin, sdktest.NewRequest("add-repository").
				Item(main.APTItem{PackagesItem: sdk.PackagesItem{ID: "AppB"}, Sources: []main.APTSource{srcB}}).
				Unattended(true).
				Build())
			Expect(err).To(HaveOccurred())
			Expect(respB.Results[0].Status).To(Equal(sdk.StatusFailed))
			Expect(respB.Results[0].Error).To(ContainSubstring("conflicts with existing DevEx-owned source"))
			Expect(respB.Results[0].Error).To(ContainSubstring("different key fingerprint"))
			Expect(keyPath).NotTo(BeAnExistingFile())

			// Restore the pre-existing keyA keyring: AppC with keyA's fingerprint succeeds and joins ownership.
			Expect(os.WriteFile(keyPath, keyABuf.Bytes(), 0o644)).To(Succeed())
			respC, err := sdktest.RunProvider(context.Background(), plugin, sdktest.NewRequest("add-repository").
				Item(main.APTItem{PackagesItem: sdk.PackagesItem{ID: "AppC"}, Sources: []main.APTSource{srcA}}).
				Unattended(true).
				Build())
			Expect(err).NotTo(HaveOccurred())
			Expect(respC.Results[0].Status).NotTo(Equal(sdk.StatusFailed))

			// Removing AppA keeps the shared .sources file because AppC joined ownership.
			sourcePath := filepath.Join(etcDir, "sources.list.d", "preexist-shared.sources")
			rmResp, err := sdktest.RunProvider(context.Background(), plugin, sdktest.NewRequest("remove-repository").
				Item(main.APTItem{PackagesItem: sdk.PackagesItem{ID: "AppA"}, Sources: []main.APTSource{{Name: "preexist-shared"}}}).
				Settings(main.APTSettings{SkipUpdate: true}).
				Unattended(true).
				Build())
			Expect(err).NotTo(HaveOccurred())
			Expect(rmResp.Results[0].Changes).To(ContainElement(sdk.Change{
				Kind:   "apt-source",
				Action: "skipped",
				Name:   sourcePath,
				Detail: map[string]any{"reason": "shared"},
			}))
			Expect(sourcePath).To(BeAnExistingFile())
		})
	})

	Context("Item 10: debconf type and boolean value validation", func() {
		DescribeTable("accepts valid debconf-set-selections lines",
			func(line string) {
				Expect(main.ValidateDebconfLine(line)).To(Succeed())
			},
			Entry("boolean false", "cursor cursor/add-cursor-repo boolean false"),
			Entry("boolean true", "code code/add-microsoft-repo boolean true"),
			Entry("string with value", "tzdata tzdata/Area string America"),
			Entry("select", "debconf debconf/priority select critical"),
			Entry("multiselect", "locales locales/locales_to_be_generated multiselect en_US.UTF-8 UTF-8"),
			Entry("note without value", "pkg pkg/notice note"),
			Entry("text", "pkg pkg/info text hello world"),
			Entry("password", "pkg pkg/pass password secret"),
			Entry("title", "pkg pkg/title title My Title"),
			Entry("seen flag false", "debconf debconf/frontend seen false"),
			Entry("seen flag true", "debconf debconf/frontend seen true"),
		)

		DescribeTable("rejects unknown debconf types and invalid boolean values",
			func(line, wantErr string) {
				Expect(main.ValidateDebconfLine(line)).To(MatchError(ContainSubstring(wantErr)))
			},
			Entry("unknown type invalid", "pkg pkg/question invalid value", `unsupported type "invalid"`),
			Entry("debconf-set-selections unsupported type error", "pkg pkg/question error msg", `unsupported type "error"`),
			Entry("boolean with yes", "pkg pkg/question boolean yes", `requires value "true" or "false"`),
			Entry("boolean missing value", "pkg pkg/question boolean", `requires value "true" or "false"`),
			Entry("boolean with extra tokens", "pkg pkg/question boolean true extra", `requires value "true" or "false"`),
			Entry("seen with invalid value", "pkg pkg/question seen 1", `requires value "true" or "false"`),
		)
	})
})
