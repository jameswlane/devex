package main_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	main "github.com/jameswlane/devex/packages/package-manager-apt"
	sdk "github.com/jameswlane/devex/packages/plugin-sdk"
	"github.com/jameswlane/devex/packages/plugin-sdk/sdktest"
)

var _ = Describe("APT suite {codename} token resolution", func() {
	var (
		plugin    *main.APTInstaller
		aptEtcDir string
		listsDir  string
		ownerPath string
		keyServer *httptest.Server
		keyFP     string
	)

	writeOSRelease := func(content string) string {
		path := filepath.Join(GinkgoT().TempDir(), "os-release")
		Expect(os.WriteFile(path, []byte(content), 0o600)).To(Succeed())
		plugin.SetOSReleasePath(path)
		return path
	}

	writeFakeSuiteIndex := func(uri, suite, component string) {
		writeFakeRelease(listsDir, uri, suite, component)
		Expect(os.WriteFile(fakeIndexFile(listsDir, uri, suite, component), []byte("Package: docker-ce\n"), 0o644)).To(Succeed())
	}

	BeforeEach(func() {
		tmp := GinkgoT().TempDir()
		aptEtcDir = filepath.Join(tmp, "etc", "apt")
		listsDir = filepath.Join(tmp, "var", "lib", "apt", "lists")
		ownerPath = filepath.Join(tmp, "ownership.json")
		Expect(os.MkdirAll(listsDir, 0o755)).To(Succeed())

		entity := testGPGKey("Docker Release")
		keyFP = fingerprintOf(entity)
		armored := armoredKeyring(entity)
		keyServer = httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write(armored)
		}))
		DeferCleanup(keyServer.Close)

		plugin = main.NewAPTPlugin()
		plugin.SetLogger(sdk.NewDefaultLogger(true))
		plugin.SetAPTEtcDir(aptEtcDir)
		plugin.SetListsDir(listsDir)
		plugin.SetOwnershipPath(ownerPath)
		plugin.SetHTTPClient(keyServer.Client())
	})

	DescribeTable("resolves {codename} from os-release into the rendered deb822 source",
		func(osRelease, expectedSuite string) {
			writeOSRelease(osRelease)
			sdktest.NewRecorder(GinkgoT(), "apt", "apt-get", "install", "rm", "dpkg-query")
			simulateInstallAndRm()
			writeFakeSuiteIndex("https://download.docker.com/linux/ubuntu", expectedSuite, "stable")

			req := sdktest.NewRequest("add-repository").
				Item(main.APTItem{
					PackagesItem: sdk.PackagesItem{ID: "Docker", Packages: []string{"docker-ce"}},
					Sources: []main.APTSource{{
						Name:           "docker",
						URI:            "https://download.docker.com/linux/ubuntu",
						Suites:         []string{"{codename}"},
						Components:     []string{"stable"},
						Arch:           []string{"amd64", "arm64"},
						KeyURL:         keyServer.URL + "/gpg",
						KeyFingerprint: keyFP,
					}},
				}).
				Build()

			resp, err := sdktest.RunProvider(context.Background(), plugin, req)
			Expect(err).NotTo(HaveOccurred())
			Expect(resp.Results).To(HaveLen(1))
			Expect(resp.Results[0].Status).To(Equal(sdk.StatusInstalled))

			sourceBytes, readErr := os.ReadFile(filepath.Join(aptEtcDir, "sources.list.d", "docker.sources"))
			Expect(readErr).NotTo(HaveOccurred())
			Expect(string(sourceBytes)).To(ContainSubstring("Suites: " + expectedSuite + "\n"))
			Expect(string(sourceBytes)).NotTo(ContainSubstring("{codename}"))
		},
		Entry("UBUNTU_CODENAME wins over VERSION_CODENAME on Ubuntu derivatives",
			"ID=linuxmint\nID_LIKE=\"ubuntu debian\"\nUBUNTU_CODENAME=noble\nVERSION_CODENAME=wilma\n",
			"noble"),
		Entry("falls back to VERSION_CODENAME on Debian",
			"ID=debian\nVERSION_CODENAME=bookworm\n",
			"bookworm"),
		Entry("unquotes shell-quoted codename values",
			"ID=\"debian\"\nPRETTY_NAME=\"Debian \\$ test\"\nVERSION_CODENAME=\"trixie\"\n",
			"trixie"),
	)

	It("returns an actionable error naming the os-release file when no codename is set", func() {
		releasePath := writeOSRelease("ID=debian\nPRETTY_NAME=\"Custom Linux\"\n")
		sdktest.NewRecorder(GinkgoT(), "apt", "apt-get")

		req := sdktest.NewRequest("add-repository").
			Item(main.APTItem{
				PackagesItem: sdk.PackagesItem{ID: "Docker", Packages: []string{"docker-ce"}},
				Sources: []main.APTSource{{
					Name:           "docker",
					URI:            "https://download.docker.com/linux/debian",
					Suites:         []string{"{codename}"},
					Components:     []string{"stable"},
					KeyURL:         keyServer.URL + "/gpg",
					KeyFingerprint: keyFP,
				}},
			}).
			Build()

		resp, err := sdktest.RunProvider(context.Background(), plugin, req)
		Expect(err).To(HaveOccurred())
		Expect(resp.Results).To(HaveLen(1))
		Expect(resp.Results[0].Status).To(Equal(sdk.StatusFailed))
		Expect(resp.Results[0].Error).To(ContainSubstring("UBUNTU_CODENAME"))
		Expect(resp.Results[0].Error).To(ContainSubstring("VERSION_CODENAME"))
		Expect(resp.Results[0].Error).To(ContainSubstring(releasePath))
	})

	It("returns an error naming the os-release file when it cannot be read", func() {
		missingPath := filepath.Join(GinkgoT().TempDir(), "missing-os-release")
		plugin.SetOSReleasePath(missingPath)

		req := sdktest.NewRequest(sdk.CommandInstall).
			Item(main.APTItem{
				PackagesItem: sdk.PackagesItem{ID: "Docker", Packages: []string{"docker-ce"}},
				Sources: []main.APTSource{{
					Name:           "docker",
					URI:            "https://download.docker.com/linux/debian",
					Suites:         []string{"{codename}"},
					Components:     []string{"stable"},
					KeyURL:         keyServer.URL + "/gpg",
					KeyFingerprint: keyFP,
				}},
			}).
			DryRun(true).
			Build()

		resp, err := sdktest.RunProvider(context.Background(), plugin, req)
		Expect(err).To(HaveOccurred())
		Expect(resp.Results).To(HaveLen(1))
		Expect(resp.Results[0].Status).To(Equal(sdk.StatusFailed))
		Expect(resp.Results[0].Error).To(ContainSubstring(missingPath))
	})

	It("deduplicates {codename} against an equivalent literal suite under the same name", func() {
		writeOSRelease("ID=ubuntu\nUBUNTU_CODENAME=noble\n")
		sdktest.NewRecorder(GinkgoT(), "apt", "apt-get", "install", "rm", "dpkg-query")
		simulateInstallAndRm()
		writeFakeSuiteIndex("https://download.docker.com/linux/ubuntu", "noble", "stable")

		req := sdktest.NewRequest("add-repository").
			Item(main.APTItem{
				PackagesItem: sdk.PackagesItem{ID: "Docker", Packages: []string{"docker-ce"}},
				Sources: []main.APTSource{
					{
						Name:           "docker",
						URI:            "https://download.docker.com/linux/ubuntu",
						Suites:         []string{"{codename}"},
						Components:     []string{"stable"},
						KeyURL:         keyServer.URL + "/gpg",
						KeyFingerprint: keyFP,
					},
					{
						Name:           "docker",
						URI:            "https://download.docker.com/linux/ubuntu",
						Suites:         []string{"noble"},
						Components:     []string{"stable"},
						KeyURL:         keyServer.URL + "/gpg",
						KeyFingerprint: keyFP,
					},
				},
			}).
			Build()

		resp, err := sdktest.RunProvider(context.Background(), plugin, req)
		Expect(err).NotTo(HaveOccurred())
		Expect(resp.Results).To(HaveLen(1))
		Expect(resp.Results[0].Status).To(Equal(sdk.StatusInstalled))
	})

	It("rejects a duplicate DevEx source under a different name when {codename} overlaps an existing literal suite", func() {
		writeOSRelease("ID=ubuntu\nUBUNTU_CODENAME=noble\n")
		sdktest.NewRecorder(GinkgoT(), "apt", "apt-get", "install", "rm", "dpkg-query")
		simulateInstallAndRm()
		writeFakeSuiteIndex("https://download.docker.com/linux/ubuntu", "noble", "stable")

		first := sdktest.NewRequest("add-repository").
			Item(main.APTItem{
				PackagesItem: sdk.PackagesItem{ID: "Docker", Packages: []string{"docker-ce"}},
				Sources: []main.APTSource{{
					Name:           "docker",
					URI:            "https://download.docker.com/linux/ubuntu",
					Suites:         []string{"noble"},
					Components:     []string{"stable"},
					KeyURL:         keyServer.URL + "/gpg",
					KeyFingerprint: keyFP,
				}},
			}).
			Build()
		resp, err := sdktest.RunProvider(context.Background(), plugin, first)
		Expect(err).NotTo(HaveOccurred())
		Expect(resp.Results[0].Status).To(Equal(sdk.StatusInstalled))

		second := sdktest.NewRequest("add-repository").
			Item(main.APTItem{
				PackagesItem: sdk.PackagesItem{ID: "Other", Packages: []string{"other-pkg"}},
				Sources: []main.APTSource{{
					Name:           "docker-dup",
					URI:            "https://download.docker.com/linux/ubuntu",
					Suites:         []string{"{codename}"},
					Components:     []string{"stable"},
					KeyURL:         keyServer.URL + "/gpg",
					KeyFingerprint: keyFP,
				}},
			}).
			Build()
		resp, err = sdktest.RunProvider(context.Background(), plugin, second)
		Expect(err).To(HaveOccurred())
		Expect(resp.Results).To(HaveLen(1))
		Expect(resp.Results[0].Status).To(Equal(sdk.StatusFailed))
		Expect(resp.Results[0].Error).To(ContainSubstring(`duplicates DevEx source "docker"`))
	})

	It("reports the resolved codename in describe output without mutating disk", func() {
		writeOSRelease("ID=ubuntu\nUBUNTU_CODENAME=noble\n")
		sdktest.NewRecorder(GinkgoT(), "apt", "apt-get")

		req := sdktest.NewRequest(sdk.CommandInstall).
			Item(main.APTItem{
				PackagesItem: sdk.PackagesItem{ID: "Docker", Packages: []string{"docker-ce"}},
				Sources: []main.APTSource{{
					Name:           "docker",
					URI:            "https://download.docker.com/linux/ubuntu",
					Suites:         []string{"{codename}"},
					Components:     []string{"stable"},
					KeyURL:         keyServer.URL + "/gpg",
					KeyFingerprint: keyFP,
				}},
			}).
			Build()

		desc, err := sdktest.DescribeProvider(context.Background(), plugin, req)
		Expect(err).NotTo(HaveOccurred())
		Expect(desc.Validate()).To(Succeed())

		var repoAction *sdk.PlannedAction
		for i := range desc.Actions {
			if desc.Actions[i].Kind == sdk.ActionRepository {
				repoAction = &desc.Actions[i]
				break
			}
		}
		Expect(repoAction).NotTo(BeNil())
		Expect(repoAction.Detail).To(ContainSubstring("https://download.docker.com/linux/ubuntu noble stable"))
		Expect(repoAction.Detail).NotTo(ContainSubstring("{codename}"))
	})

	It("accepts {codename} and rejects unknown tokens in ValidateAPTSource, and documents it in the schema", func() {
		writeOSRelease("VERSION_CODENAME=noble\n")
		valid := main.APTSource{
			Name:           "docker",
			URI:            "https://download.docker.com/linux/ubuntu",
			Suites:         []string{"{codename}"},
			Components:     []string{"stable"},
			KeyURL:         "https://download.docker.com/linux/ubuntu/gpg",
			KeyFingerprint: keyFP,
		}
		Expect(plugin.ValidateAPTSource(valid)).To(Succeed())

		invalid := valid
		invalid.Suites = []string{"{unknown}"}
		Expect(plugin.ValidateAPTSource(invalid)).To(MatchError(ContainSubstring("contains invalid characters")))

		schemaJSON, err := json.Marshal(plugin.Schema())
		Expect(err).NotTo(HaveOccurred())
		Expect(string(schemaJSON)).To(ContainSubstring("{codename}"))
	})
})
