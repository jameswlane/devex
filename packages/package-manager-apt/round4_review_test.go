package main_test

import (
	"bytes"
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

	Context("Item 2: missing release index forces refresh and update output failures fail managed sources even with stale files", func() {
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

		DescribeTable("fails a managed source when apt-get update output reports a fetch or verification failure even if an older release file exists",
			func(sourceURI, suite, stdout, stderr string) {
				src := main.APTSource{
					Name:           "stale-repo",
					URI:            sourceURI,
					Suites:         []string{suite},
					KeyURL:         server.URL + "/key-a.asc",
					KeyFingerprint: fingerprintOf(keyA),
				}
				if suite != "./" && suite != "/" {
					src.Components = []string{"main"}
				}
				// Pre-populate an older release file on disk so file existence alone would pass.
				writeFakeReleaseIndex(listsDir, src.URI, suite)
				recorder.Script("apt-get", []string{"update"}, sdktest.Response{
					ExitCode: 0,
					Stdout:   stdout,
					Stderr:   stderr,
				})

				resp, err := sdktest.RunProvider(context.Background(), plugin, sdktest.NewRequest(sdk.CommandInstall).
					Item(main.APTItem{
						PackagesItem: sdk.PackagesItem{ID: "StaleApp", Packages: []string{"stale-pkg"}},
						Sources:      []main.APTSource{src},
					}).
					Unattended(true).
					Build())
				Expect(err).To(HaveOccurred())
				Expect(resp.Results).To(HaveLen(1))
				Expect(resp.Results[0].Status).To(Equal(sdk.StatusFailed))
				Expect(resp.Results[0].Error).To(ContainSubstring("APT failed to refresh"))

				// Package was never installed because the repo refresh failed.
				Expect(recorder.Calls("apt-get")).To(Equal([]sdktest.Call{
					{Args: []string{"update"}, ElevationRequested: true},
				}))
			},
			Entry("Err:N line (with carriage-return progress prefix and trailing slash mismatch)",
				"https://example.com/repo/", "stable",
				"\r0% [Working]\r            \rErr:3 https://example.com/repo stable InRelease\n  403  Forbidden\n",
				"",
			),
			Entry("W: Failed to fetch line",
				"https://example.com/repo", "stable",
				"",
				"W: Failed to fetch https://example.com/repo/dists/stable/InRelease  The following signatures were invalid: EXPKEYSIG 1234\nW: Some index files failed to download. They have been ignored, or old ones used instead.\n",
			),
			Entry("E: The repository ... is not signed line",
				"https://example.com/repo/", "stable",
				"",
				"E: The repository 'https://example.com/repo stable InRelease' is not signed.\n",
			),
			Entry("W: GPG error line",
				"https://example.com/repo", "stable",
				"",
				"W: GPG error: https://example.com/repo stable InRelease: The following signatures couldn't be verified because the public key is not available: NO_PUBKEY 1234567890ABCDEF\n",
			),
			Entry("E: Signature verification failed line (apt 3.x)",
				"https://example.com/repo", "stable",
				"",
				"E: Signature verification failed: https://example.com/repo stable Release: Signed file isn't valid, got 'NODATA'\n",
			),
			Entry("flat suite ./ Failed to fetch line",
				"https://typora.io/linux", "./",
				"",
				"W: Failed to fetch https://typora.io/linux/./InRelease  500 Internal Server Error\n",
			),
		)

		It("tolerates fetch or GPG failures for unrelated user repositories or different suites", func() {
			src := main.APTSource{
				Name:           "good-repo",
				URI:            "https://example.com/repo",
				Suites:         []string{"stable"},
				Components:     []string{"main"},
				KeyURL:         server.URL + "/key-a.asc",
				KeyFingerprint: fingerprintOf(keyA),
			}
			writeFakeReleaseIndex(listsDir, src.URI, "stable")
			recorder.Script("apt-get", []string{"update"}, sdktest.Response{
				ExitCode: 0,
				Stdout:   "Err:1 https://unrelated-user.example/apt noble InRelease\nErr:2 https://example.com/repo testing InRelease\n",
				Stderr:   "W: Failed to fetch https://unrelated-user.example/apt/dists/noble/InRelease  Connection timed out\nW: GPG error: https://example.com/repo-other stable InRelease: BADSIG\n",
			})
			recorder.Script("dpkg-query", []string{"-W", "-f=${Status}\t${Version}\n", "good-pkg"}, sdktest.Response{Stdout: "install ok installed\t1.0\n"})

			resp, err := sdktest.RunProvider(context.Background(), plugin, sdktest.NewRequest(sdk.CommandInstall).
				Item(main.APTItem{
					PackagesItem: sdk.PackagesItem{ID: "GoodApp", Packages: []string{"good-pkg"}},
					Sources:      []main.APTSource{src},
				}).
				Unattended(true).
				Build())
			Expect(err).NotTo(HaveOccurred())
			Expect(resp.Results[0].Status).To(Equal(sdk.StatusInstalled))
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

	Context("Item 6: APT list filenames mirror apt URItoFileName / URI::NoUserPassword", func() {
		// Expected values verified directly against `apt-get update --print-uris` (apt 3.3.3ubuntu0.1).
		DescribeTable("matches real apt-get update --print-uris filenames",
			func(uri, suite, wantInRelease, wantRelease string) {
				Expect(main.APTReleaseFileNames(uri, suite)).To(Equal([]string{wantInRelease, wantRelease}))
			},
			Entry("ordinary URI",
				"https://example.com/repo", "stable",
				"example.com_repo_dists_stable_InRelease",
				"example.com_repo_dists_stable_Release",
			),
			Entry("explicit port",
				"https://example.com:8443/repo", "stable",
				"example.com:8443_repo_dists_stable_InRelease",
				"example.com:8443_repo_dists_stable_Release",
			),
			Entry("nested path",
				"https://example.com/a/b/c", "noble",
				"example.com_a_b_c_dists_noble_InRelease",
				"example.com_a_b_c_dists_noble_Release",
			),
			Entry("flat ./ suite",
				"https://typora.io/linux", "./",
				"typora.io_linux_._InRelease",
				"typora.io_linux_._Release",
			),
			Entry("flat / suite",
				"https://example.com/root", "/",
				"example.com_root_InRelease",
				"example.com_root_Release",
			),
			Entry("IPv6 host with port and underscore in path",
				"https://[2001:db8::1]:8443/my_repo/", "stable",
				"2001:db8::1:8443_my%5frepo_dists_stable_InRelease",
				"2001:db8::1:8443_my%5frepo_dists_stable_Release",
			),
			Entry("IPv6 host without port",
				"https://[2001:db8::1]/repo/", "stable",
				"2001:db8::1_repo_dists_stable_InRelease",
				"2001:db8::1_repo_dists_stable_Release",
			),
			Entry("trailing double slash with standard suite",
				"https://example.com/repo//", "stable",
				"example.com_repo__dists_stable_InRelease",
				"example.com_repo__dists_stable_Release",
			),
			Entry("trailing double slash with flat ./ suite",
				"https://example.com/repo//", "./",
				"example.com_repo__._InRelease",
				"example.com_repo__._Release",
			),
			Entry("trailing double slash with flat / suite",
				"https://example.com/repo//", "/",
				"example.com_repo__InRelease",
				"example.com_repo__Release",
			),
			Entry("user:pass credentials stripped",
				"https://user:pass@example.com/private", "stable",
				"example.com_private_dists_stable_InRelease",
				"example.com_private_dists_stable_Release",
			),
			Entry("user:pass credentials stripped with port preserved",
				"https://user:pass@example.com:8443/private", "stable",
				"example.com:8443_private_dists_stable_InRelease",
				"example.com:8443_private_dists_stable_Release",
			),
		)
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
