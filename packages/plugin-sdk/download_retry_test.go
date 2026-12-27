package sdk_test

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	sdk "github.com/jameswlane/devex/packages/plugin-sdk"
)

type retryWarningLogger struct {
	SilentLogger
	warnings []string
}

func (l *retryWarningLogger) Warning(msg string, args ...any) {
	l.warnings = append(l.warnings, fmt.Sprintf(msg, args...))
}

var _ = Describe("Plugin download retries", func() {
	var (
		pluginDir   string
		platformKey string
		payload     []byte
		checksum    string
	)

	BeforeEach(func() {
		pluginDir = GinkgoT().TempDir()
		platformKey = runtime.GOOS + "-" + runtime.GOARCH
		payload = []byte(fakeExecutable)
		checksum = fmt.Sprintf("%x", sha256.Sum256(payload))
	})

	newDownloader := func(registryURL string) *sdk.Downloader {
		downloader := sdk.NewSecureDownloader(sdk.DownloaderConfig{
			RegistryURL:     registryURL,
			PluginDir:       pluginDir,
			CacheDir:        GinkgoT().TempDir(),
			VerifyChecksums: true,
		})
		downloader.SetSilent(true)
		downloader.SetRetryBackoff(func(context.Context, int, time.Duration) error { return nil })
		return downloader
	}

	writeMetadata := func(w http.ResponseWriter, expectedChecksum string) {
		_ = json.NewEncoder(w).Encode(sdk.PluginMetadata{
			PluginInfo: sdk.PluginInfo{Name: "demo", Version: "1.0.0"},
			Binaries: map[string]sdk.PlatformBinary{
				platformKey: {URL: "https://example.invalid/demo", Checksum: expectedChecksum, Size: int64(len(payload))},
			},
		})
	}

	// serveDownload answers metadata normally and each download with the next status, repeating the last.
	serveDownload := func(statuses ...int) (*sdk.Downloader, *int, *[]int) {
		downloads, pauses := 0, []int{}
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch r.URL.Path {
			case "/api/v1/plugins/demo":
				writeMetadata(w, checksum)
			case "/api/v1/plugins/demo/download/" + platformKey:
				status := statuses[min(downloads, len(statuses)-1)]
				downloads++
				w.WriteHeader(status)
				if status == http.StatusOK {
					_, _ = w.Write(payload)
				}
			default:
				http.NotFound(w, r)
			}
		}))
		DeferCleanup(server.Close)
		downloader := newDownloader(server.URL)
		downloader.SetRetryBackoff(func(_ context.Context, attempt int, _ time.Duration) error {
			pauses = append(pauses, attempt)
			return nil
		})
		return downloader, &downloads, &pauses
	}

	DescribeTable("pauses and tries again after a denied or failed download",
		func(status int) {
			downloader, downloads, pauses := serveDownload(status, http.StatusOK)

			Expect(downloader.DownloadPluginWithContext(context.Background(), "demo")).To(Succeed())
			Expect(*downloads).To(Equal(2))
			Expect(*pauses).To(Equal([]int{1}))
		},
		Entry("HTTP 403", http.StatusForbidden),
		Entry("HTTP 429", http.StatusTooManyRequests),
		Entry("HTTP 500", http.StatusInternalServerError),
		Entry("HTTP 503", http.StatusServiceUnavailable),
	)

	DescribeTable("fails with the HTTP status after three attempts",
		func(status int) {
			downloader, downloads, pauses := serveDownload(status)

			err := downloader.DownloadPluginWithContext(context.Background(), "demo")
			Expect(err).To(MatchError(ContainSubstring("download failed: HTTP %d %s", status, http.StatusText(status))))
			Expect(*downloads).To(Equal(3))
			Expect(*pauses).To(Equal([]int{1, 2}))
		},
		Entry("HTTP 403", http.StatusForbidden),
		Entry("HTTP 429", http.StatusTooManyRequests),
		Entry("HTTP 500", http.StatusInternalServerError),
		Entry("HTTP 503", http.StatusServiceUnavailable),
	)

	It("does not retry a 404", func() {
		downloads := 0
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path == "/api/v1/plugins/demo" {
				writeMetadata(w, checksum)
				return
			}
			downloads++
			http.NotFound(w, r)
		}))
		defer server.Close()

		err := newDownloader(server.URL).DownloadPluginWithContext(context.Background(), "demo")
		Expect(err).To(MatchError(ContainSubstring("download failed: HTTP 404")))
		Expect(downloads).To(Equal(1))
	})

	DescribeTable("refreshes metadata once when a release changes during download",
		func(validate bool) {
			if validate && runtime.GOOS == "windows" {
				Skip("the executable validation fixture uses a POSIX shell script")
			}
			payload = []byte("#!/bin/sh\nprintf '%s\\n' '{\"name\":\"demo\",\"version\":\"2.0.0\"}'\n")
			checksum = sha256Hex(payload)
			oldChecksum := sha256Hex([]byte("previous release"))
			metadataRequests, downloads := 0, 0
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch r.URL.Path {
				case "/api/v1/plugins/demo":
					metadataRequests++
					version, expected := "1.0.0", oldChecksum
					if metadataRequests > 1 {
						version, expected = "2.0.0", checksum
					}
					_ = json.NewEncoder(w).Encode(sdk.PluginMetadata{
						PluginInfo: sdk.PluginInfo{Name: "demo", Version: version},
						Binaries: map[string]sdk.PlatformBinary{
							platformKey: {URL: "https://example.invalid/demo", Checksum: expected, Size: int64(len(payload))},
						},
					})
				case "/api/v1/plugins/demo/download/" + platformKey:
					downloads++
					_, _ = w.Write(payload)
				default:
					http.NotFound(w, r)
				}
			}))
			defer server.Close()

			logger := &retryWarningLogger{}
			downloader := newDownloader(server.URL)
			downloader.SetLogger(logger)
			var err error
			if validate {
				err = downloader.DownloadValidatedPluginWithContext(context.Background(), "demo")
			} else {
				err = downloader.DownloadPluginWithContext(context.Background(), "demo")
			}
			Expect(err).NotTo(HaveOccurred())
			Expect(metadataRequests).To(Equal(2))
			Expect(downloads).To(Equal(2))
			Expect(logger.warnings).To(HaveLen(1))
			Expect(logger.warnings[0]).To(ContainSubstring("Plugin demo checksum mismatch"))
			Expect(logger.warnings[0]).To(ContainSubstring("expected " + oldChecksum[:12]))
			Expect(logger.warnings[0]).To(ContainSubstring("actual " + checksum[:12]))
			Expect(logger.warnings[0]).To(ContainSubstring("retrying once with fresh registry metadata"))
			installed, err := os.ReadFile(filepath.Join(pluginDir, executableName("demo")))
			Expect(err).NotTo(HaveOccurred())
			Expect(installed).To(Equal(payload))
			data, err := os.ReadFile(filepath.Join(pluginDir, ".devex-plugin-demo.install.json"))
			Expect(err).NotTo(HaveOccurred())
			var record sdk.InstallRecord
			Expect(json.Unmarshal(data, &record)).To(Succeed())
			Expect(record.Version).To(Equal("2.0.0"))
			Expect(record.PayloadChecksum).To(Equal(checksum))
			files, err := filepath.Glob(filepath.Join(pluginDir, ".devex-plugin-*-download-*"))
			Expect(err).NotTo(HaveOccurred())
			Expect(files).To(BeEmpty())
		},
		Entry("for ordinary downloads", false),
		Entry("for executable-validated downloads", true),
	)

	It("fails after one metadata refresh when the checksum still mismatches and preserves the installed binary", func() {
		downloads, metadataRequests := 0, 0
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch r.URL.Path {
			case "/api/v1/plugins/demo":
				metadataRequests++
				writeMetadata(w, fmt.Sprintf("%x", sha256.Sum256([]byte("different payload"))))
			case "/api/v1/plugins/demo/download/" + platformKey:
				downloads++
				_, _ = w.Write(payload)
			default:
				http.NotFound(w, r)
			}
		}))
		defer server.Close()

		path := filepath.Join(pluginDir, executableName("demo"))
		previous := []byte("previous installed binary")
		Expect(os.WriteFile(path, previous, 0755)).To(Succeed())
		err := newDownloader(server.URL).DownloadPluginWithContext(context.Background(), "demo")
		Expect(err).To(MatchError(ContainSubstring("checksum verification failed")))
		Expect(metadataRequests).To(Equal(2))
		Expect(downloads).To(Equal(2))
		installed, err := os.ReadFile(path)
		Expect(err).NotTo(HaveOccurred())
		Expect(installed).To(Equal(previous))
		files, err := filepath.Glob(filepath.Join(pluginDir, ".devex-plugin-*-download-*"))
		Expect(err).NotTo(HaveOccurred())
		Expect(files).To(BeEmpty())
	})

	It("stops retrying when the context is canceled", func() {
		downloads := 0
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path == "/api/v1/plugins/demo" {
				writeMetadata(w, checksum)
				return
			}
			downloads++
			w.WriteHeader(http.StatusInternalServerError)
		}))
		defer server.Close()

		ctx, cancel := context.WithCancel(context.Background())
		downloader := newDownloader(server.URL)
		downloader.SetRetryBackoff(func(ctx context.Context, _ int, _ time.Duration) error {
			cancel()
			return ctx.Err()
		})
		err := downloader.DownloadPluginWithContext(ctx, "demo")
		Expect(errors.Is(err, context.Canceled)).To(BeTrue())
		Expect(downloads).To(Equal(1))
	})

	It("honors and caps Retry-After for a 429 response", func() {
		downloads := 0
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch r.URL.Path {
			case "/api/v1/plugins/demo":
				writeMetadata(w, checksum)
			case "/api/v1/plugins/demo/download/" + platformKey:
				downloads++
				if downloads == 1 {
					w.Header().Set("Retry-After", "10")
					w.WriteHeader(http.StatusTooManyRequests)
					return
				}
				_, _ = w.Write(payload)
			default:
				http.NotFound(w, r)
			}
		}))
		defer server.Close()

		var retryAfter time.Duration
		downloader := newDownloader(server.URL)
		downloader.SetRetryBackoff(func(_ context.Context, attempt int, delay time.Duration) error {
			Expect(attempt).To(Equal(1))
			retryAfter = delay
			return nil
		})
		Expect(downloader.DownloadPluginWithContext(context.Background(), "demo")).To(Succeed())
		Expect(downloads).To(Equal(2))
		Expect(retryAfter).To(Equal(time.Second))
	})

	It("retries registry metadata after a transient 500", func() {
		requests := 0
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			requests++
			if requests == 1 {
				w.WriteHeader(http.StatusInternalServerError)
				return
			}
			_ = json.NewEncoder(w).Encode(sdk.PluginRegistry{Plugins: map[string]sdk.PluginMetadata{
				"demo": {PluginInfo: sdk.PluginInfo{Name: "demo", Version: "1.0.0"}},
			}})
		}))
		defer server.Close()

		plugins, err := newDownloader(server.URL).GetAvailablePlugins(context.Background())
		Expect(err).NotTo(HaveOccurred())
		Expect(plugins).To(HaveKey("demo"))
		Expect(requests).To(Equal(2))
	})

	It("reports an unreachable registry once with offline guidance", func() {
		server := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
		registryURL := server.URL
		server.Close()

		logger := &retryWarningLogger{}
		downloader := newDownloader(registryURL)
		downloader.SetLogger(logger)
		retries := 0
		downloader.SetRetryBackoff(func(context.Context, int, time.Duration) error {
			retries++
			return nil
		})
		err := downloader.DownloadRequiredPluginsWithContext(context.Background(), []string{"demo", "other"})
		Expect(err).To(HaveOccurred())
		Expect(err.Error()).To(ContainSubstring("plugin registry is unreachable"))
		Expect(err.Error()).To(ContainSubstring("check your network connection"))
		Expect(err.Error()).To(ContainSubstring("retry"))
		Expect(err.Error()).To(ContainSubstring("--offline"))
		var unavailableErr *sdk.RegistryUnavailableError
		Expect(errors.As(err, &unavailableErr)).To(BeTrue())
		Expect(retries).To(Equal(2))
		Expect(logger.warnings).To(HaveLen(1))
	})

	Describe("X-DevEx-CI request header", func() {
		unsetEnv := func(key string) {
			prev, existed := os.LookupEnv(key)
			Expect(os.Unsetenv(key)).To(Succeed())
			DeferCleanup(func() {
				if existed {
					_ = os.Setenv(key, prev)
				} else {
					_ = os.Unsetenv(key)
				}
			})
		}

		BeforeEach(func() {
			unsetEnv("DEVEX_REGISTRY_CI")
			unsetEnv("CI")
		})

		downloadAndCaptureHeader := func() (string, string) {
			var metadataHeader, downloadHeader string
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch r.URL.Path {
				case "/api/v1/plugins/demo":
					metadataHeader = r.Header.Get("X-DevEx-CI")
					writeMetadata(w, checksum)
				case "/api/v1/plugins/demo/download/" + platformKey:
					downloadHeader = r.Header.Get("X-DevEx-CI")
					_, _ = w.Write(payload)
				default:
					http.NotFound(w, r)
				}
			}))
			defer server.Close()

			Expect(newDownloader(server.URL).DownloadPluginWithContext(context.Background(), "demo")).To(Succeed())
			return metadataHeader, downloadHeader
		}

		DescribeTable("sends X-DevEx-CI: 1 when CI environment markers are set",
			func(envKey, envValue string) {
				GinkgoT().Setenv(envKey, envValue)
				metadataHeader, downloadHeader := downloadAndCaptureHeader()
				Expect(metadataHeader).To(Equal("1"))
				Expect(downloadHeader).To(Equal("1"))
			},
			Entry("DEVEX_REGISTRY_CI=1", "DEVEX_REGISTRY_CI", "1"),
			Entry("DEVEX_REGISTRY_CI=true", "DEVEX_REGISTRY_CI", "true"),
			Entry("DEVEX_REGISTRY_CI=TRUE", "DEVEX_REGISTRY_CI", "TRUE"),
			Entry("CI=true", "CI", "true"),
			Entry("CI=TRUE", "CI", "TRUE"),
		)

		It("omits X-DevEx-CI when DEVEX_REGISTRY_CI and CI are unset", func() {
			metadataHeader, downloadHeader := downloadAndCaptureHeader()
			Expect(metadataHeader).To(BeEmpty())
			Expect(downloadHeader).To(BeEmpty())
		})

		It("omits X-DevEx-CI when markers are false or 0", func() {
			GinkgoT().Setenv("DEVEX_REGISTRY_CI", "0")
			GinkgoT().Setenv("CI", "false")
			metadataHeader, downloadHeader := downloadAndCaptureHeader()
			Expect(metadataHeader).To(BeEmpty())
			Expect(downloadHeader).To(BeEmpty())
		})
	})
})
