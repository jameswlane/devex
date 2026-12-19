package main_test

import (
	"context"
	"crypto/x509"
	"errors"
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

// #1018: a host without CA roots must stop before any APT source change,
// naming the missing ca-certificates prerequisite.
var _ = Describe("APT key_url downloads and the host's CA roots (#1018)", func() {
	var (
		key      *openpgp.Entity
		server   *httptest.Server
		etcDir   string
		listsDir string
		stateDir string
		plugin   *main.APTInstaller
		recorder *sdktest.Recorder
		src      main.APTSource
	)

	BeforeEach(func() {
		key = testGPGKey("caRootsVendor")
		server = httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			_, _ = w.Write(armoredKeyring(key))
		}))
		DeferCleanup(server.Close)

		recorder = sdktest.NewRecorder(GinkgoT(), "apt", "apt-get", "dpkg-query", "install", "rm", "debconf-set-selections")
		simulateInstallAndRm()

		etcDir = filepath.Join(GinkgoT().TempDir(), "apt")
		listsDir = filepath.Join(GinkgoT().TempDir(), "lists")
		Expect(os.MkdirAll(etcDir, 0o755)).To(Succeed())
		Expect(os.MkdirAll(listsDir, 0o755)).To(Succeed())

		// No SetHTTPClient: the plugin uses the host's trust store, as in production.
		plugin = main.NewAPTPlugin()
		plugin.SetAPTEtcDir(etcDir)
		plugin.SetListsDir(listsDir)
		stateDir = GinkgoT().TempDir()
		plugin.SetOwnershipPath(filepath.Join(stateDir, "apt-ownership.json"))
		plugin.SetNow(func() time.Time { return time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC) })

		src = main.APTSource{
			Name:           "docker",
			URI:            "https://download.docker.com/linux/ubuntu",
			Suites:         []string{"noble"},
			Components:     []string{"stable"},
			KeyURL:         server.URL + "/gpg",
			KeyFingerprint: fingerprintOf(key),
		}
		writeFakeReleaseIndex(listsDir, src.URI, "noble")
	})

	Context("when the host has no CA roots", func() {
		var loadErr error

		BeforeEach(func() {
			// Go's Linux loader returns an empty pool and no error when the
			// CA bundle is missing; a read error comes back as loadErr.
			loadErr = nil
			DeferCleanup(main.SetSystemCertPoolForTest(func() (*x509.CertPool, error) {
				if loadErr != nil {
					return nil, loadErr
				}
				return x509.NewCertPool(), nil
			}))
		})

		expectNoChange := func() {
			Expect(recorder.Calls("apt-get")).To(BeEmpty())
			Expect(recorder.Calls("install")).To(BeEmpty())
			entries, err := os.ReadDir(etcDir)
			Expect(err).NotTo(HaveOccurred())
			Expect(entries).To(BeEmpty(), "preflight must run before any APT write")
			Expect(filepath.Join(stateDir, "apt-ownership.json")).NotTo(BeAnExistingFile())
		}

		It("reports a mismatched unowned keyring instead of the CA-root error", func() {
			Expect(os.MkdirAll(filepath.Join(etcDir, "keyrings"), 0o755)).To(Succeed())
			other := testGPGKey("caRootsOther")
			pinned, err := main.PinnedAPTKey(armoredKeyring(other), fingerprintOf(other))
			Expect(err).NotTo(HaveOccurred())
			Expect(os.WriteFile(filepath.Join(etcDir, "keyrings", "docker.gpg"), pinned, 0o644)).To(Succeed())

			req := sdktest.NewRequest("add-repository").
				Item(main.APTItem{
					PackagesItem: sdk.PackagesItem{ID: "Docker", Packages: []string{"docker-ce"}},
					Sources:      []main.APTSource{src},
				}).
				Build()

			resp, _ := sdktest.RunProvider(context.Background(), plugin, req)
			Expect(resp.Results).To(HaveLen(1))
			Expect(resp.Results[0].Error).To(ContainSubstring("does not match pinned fingerprint"))
			Expect(resp.Results[0].Error).NotTo(ContainSubstring("ca-certificates"))
		})

		It("does not require CA roots for a source already configured outside DevEx", func() {
			Expect(os.MkdirAll(filepath.Join(etcDir, "sources.list.d"), 0o755)).To(Succeed())
			unmanaged := filepath.Join(etcDir, "sources.list.d", "docker.list")
			Expect(os.WriteFile(unmanaged, []byte("deb [signed-by=/usr/share/keyrings/docker-archive.gpg] https://download.docker.com/linux/ubuntu noble stable\n"), 0o644)).To(Succeed())

			req := sdktest.NewRequest("add-repository").
				Item(main.APTItem{
					PackagesItem: sdk.PackagesItem{ID: "Docker", Packages: []string{"docker-ce"}},
					Sources:      []main.APTSource{src},
				}).
				Build()

			resp, err := sdktest.RunProvider(context.Background(), plugin, req)
			if err != nil {
				Expect(err.Error()).NotTo(ContainSubstring("ca-certificates"))
			}
			for _, r := range resp.Results {
				Expect(r.Error).NotTo(ContainSubstring("ca-certificates"))
			}
			Expect(filepath.Join(etcDir, "sources.list.d", "docker.sources")).NotTo(BeAnExistingFile())
			Expect(filepath.Join(etcDir, "keyrings", "docker.gpg")).NotTo(BeAnExistingFile())
		})

		It("does not require CA roots when every keyring already matches its pin", func() {
			pinned, err := main.PinnedAPTKey(armoredKeyring(key), src.KeyFingerprint)
			Expect(err).NotTo(HaveOccurred())
			Expect(os.MkdirAll(filepath.Join(etcDir, "keyrings"), 0o755)).To(Succeed())
			Expect(os.WriteFile(filepath.Join(etcDir, "keyrings", "docker.gpg"), pinned, 0o644)).To(Succeed())

			req := sdktest.NewRequest("add-repository").
				Item(main.APTItem{
					PackagesItem: sdk.PackagesItem{ID: "Docker", Packages: []string{"docker-ce"}},
					Sources:      []main.APTSource{src},
				}).
				Build()

			// The fake host has no package index for this source, so the run can
			// still fail later; it must not stop at the CA-root preflight.
			resp, err := sdktest.RunProvider(context.Background(), plugin, req)
			if err != nil {
				Expect(err.Error()).NotTo(ContainSubstring("ca-certificates"))
			}
			for _, r := range resp.Results {
				Expect(r.Error).NotTo(ContainSubstring("ca-certificates"))
			}
			Expect(filepath.Join(etcDir, "sources.list.d", "docker.sources")).To(BeAnExistingFile())
		})

		It("stops when the CA bundle cannot be read", func() {
			loadErr = errors.New("open /etc/ssl/certs/ca-certificates.crt: permission denied")
			req := sdktest.NewRequest("add-repository").
				Item(main.APTItem{
					PackagesItem: sdk.PackagesItem{ID: "Docker", Packages: []string{"docker-ce"}},
					Sources:      []main.APTSource{src},
				}).
				Build()

			_, err := sdktest.RunProvider(context.Background(), plugin, req)
			Expect(err).To(HaveOccurred())
			Expect(err.Error()).To(ContainSubstring("sudo apt-get install ca-certificates"))
			Expect(err.Error()).To(ContainSubstring("permission denied"))
			expectNoChange()
		})

		It("stops install before any change and names ca-certificates", func() {
			req := sdktest.NewRequest(sdk.CommandInstall).
				Item(main.APTItem{
					PackagesItem: sdk.PackagesItem{ID: "Docker", Packages: []string{"docker-ce"}},
					Sources:      []main.APTSource{src},
				}).
				Unattended(true).
				Build()

			_, err := sdktest.RunProvider(context.Background(), plugin, req)
			Expect(err).To(HaveOccurred())
			Expect(err.Error()).To(ContainSubstring("sudo apt-get install ca-certificates"))
			expectNoChange()
		})

		It("stops add-repository before any change and names ca-certificates", func() {
			req := sdktest.NewRequest("add-repository").
				Item(main.APTItem{
					PackagesItem: sdk.PackagesItem{ID: "Docker", Packages: []string{"docker-ce"}},
					Sources:      []main.APTSource{src},
				}).
				Build()

			_, err := sdktest.RunProvider(context.Background(), plugin, req)
			Expect(err).To(HaveOccurred())
			Expect(err.Error()).To(ContainSubstring("sudo apt-get install ca-certificates"))
			expectNoChange()
		})
	})

	Context("when the key server's certificate is not trusted", func() {
		BeforeEach(func() {
			// A non-empty pool passes the preflight; the download itself still
			// uses the host's real trust store, which does not trust httptest.
			DeferCleanup(main.SetSystemCertPoolForTest(func() (*x509.CertPool, error) {
				pool := x509.NewCertPool()
				pool.AddCert(server.Certificate())
				return pool, nil
			}))
		})

		It("reports the untrusted certificate and the ca-certificates hint", func() {
			req := sdktest.NewRequest("add-repository").
				Item(main.APTItem{
					PackagesItem: sdk.PackagesItem{ID: "Docker", Packages: []string{"docker-ce"}},
					Sources:      []main.APTSource{src},
				}).
				Build()

			resp, err := sdktest.RunProvider(context.Background(), plugin, req)
			var msg string
			if err != nil {
				msg = err.Error()
			} else {
				Expect(resp.Results).To(HaveLen(1))
				Expect(resp.Results[0].Status).To(Equal(sdk.StatusFailed))
				msg = resp.Results[0].Error
			}
			Expect(msg).To(ContainSubstring("certificate is not trusted"))
			Expect(msg).To(ContainSubstring("ca-certificates"))
		})
	})
})
