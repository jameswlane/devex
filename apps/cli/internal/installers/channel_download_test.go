package installers

import (
	"context"
	"crypto/sha256"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"

	sdk "github.com/jameswlane/devex/packages/plugin-sdk"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"github.com/spf13/viper"
)

var _ = Describe("Channel download checks", func() {
	It("skips HTTP only for a usable cached artifact without a signature", func() {
		dir := GinkgoT().TempDir()
		DeferCleanup(sdk.SetArtifactDirsForTesting(dir, GinkgoT().TempDir()))
		DeferCleanup(viper.Reset)
		var requests atomic.Int32
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			requests.Add(1)
			w.WriteHeader(http.StatusGone)
		}))
		DeferCleanup(server.Close)
		data := []byte("cached release")
		digest := fmt.Sprintf("%x", sha256.Sum256(data))
		file := filepath.Join(dir, digest)
		Expect(os.WriteFile(file, data, 0600)).To(Succeed())
		download := sdk.PlannedDownload{URL: server.URL, Verification: sdk.ArtifactVerification{SHA256: digest}}
		check := func() error {
			return checkChannelDownloads(context.Background(), map[string]any{"url": server.URL}, []sdk.PlannedDownload{download})
		}
		Expect(check()).To(Succeed())
		Expect(requests.Load()).To(BeZero())
		viper.Set("no-cache", true)
		Expect(check()).To(HaveOccurred())
		viper.Set("no-cache", false)
		download.Verification.SignatureURL = server.URL + "/sig"
		Expect(check()).To(HaveOccurred())
		download.Verification.SignatureURL = ""
		Expect(os.WriteFile(file, nil, 0600)).To(Succeed())
		Expect(check()).To(HaveOccurred())
		Expect(file).To(BeAnExistingFile())
	})
	DescribeTable("probes configured files and falls back to one byte", func(head, get int, missing bool) {
		requests := make(chan *http.Request, 4)
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			requests <- r
			if r.Method == http.MethodHead {
				w.WriteHeader(head)
			} else {
				w.WriteHeader(get)
			}
		}))
		DeferCleanup(server.Close)
		raw := server.URL + "/file"
		config := map[string]any{"archive": raw}
		downloads := []sdk.PlannedDownload{{URL: server.URL + "/implicit"}, {URL: raw}}
		err := checkChannelDownloads(context.Background(), config, downloads)
		if missing {
			Expect(err).To(MatchError(ContainSubstring("HTTP")))
		} else {
			Expect(err).NotTo(HaveOccurred())
		}
		var req *http.Request
		Expect(requests).To(Receive(&req))
		Expect(req.Method).To(Equal(http.MethodHead))
		Expect(req.RequestURI).To(Equal("/file"))
		Expect(req.Header.Get("Authorization")).To(BeEmpty())
		if get != 0 {
			Expect(requests).To(Receive(&req))
			Expect(req.Method).To(Equal(http.MethodGet))
			Expect(req.RequestURI).To(Equal("/file"))
			Expect(req.Header.Get("Authorization")).To(BeEmpty())
			Expect(req.Header.Get("Range")).To(Equal("bytes=0-0"))
		}
		Expect(requests).To(BeEmpty())
		server.Close()
		Expect(checkChannelDownloads(context.Background(), config, downloads)).To(Succeed())
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		Expect(checkChannelDownloads(ctx, config, downloads)).To(MatchError(context.Canceled))
	}, Entry("gone", 410, 410, true), Entry("not found", 404, 404, true), Entry("HEAD answered with not found", 404, 206, false), Entry("HEAD forbidden", 403, 206, false), Entry("no HEAD", 405, 404, true), Entry("HEAD not implemented", 501, 410, true), Entry("temporary server failure", 503, 0, false))

	DescribeTable("checks the files that verify the download", func(missing, message string) {
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path == missing {
				w.WriteHeader(http.StatusNotFound)
			}
		}))
		DeferCleanup(server.Close)
		verification := sdk.ArtifactVerification{ChecksumURL: server.URL + "/SHA256SUMS", SignatureURL: server.URL + "/tool.sig"}
		config := map[string]any{"url": server.URL + "/tool", "verification": map[string]any{
			"checksum_url": verification.ChecksumURL, "signature_url": verification.SignatureURL,
		}}
		err := checkChannelDownloads(context.Background(), config, []sdk.PlannedDownload{{URL: server.URL + "/tool", Verification: verification}})
		if message == "" {
			Expect(err).NotTo(HaveOccurred())
			return
		}
		Expect(err).To(MatchError(ContainSubstring(message)))
	},
		Entry("all there", "", ""),
		Entry("checksum file", "/SHA256SUMS", "checksum file unavailable (HTTP 404 Not Found)"),
		Entry("signature", "/tool.sig", "signature unavailable (HTTP 404 Not Found)"),
	)

	It("finds a missing verification file while the download's server is slow", func() {
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path == "/tool" {
				<-r.Context().Done()
				return
			}
			w.WriteHeader(http.StatusNotFound)
		}))
		DeferCleanup(server.Close)
		config := map[string]any{"url": server.URL + "/tool", "checksum_url": server.URL + "/SHA256SUMS"}
		Expect(checkChannelDownloads(context.Background(), config, []sdk.PlannedDownload{{
			URL: server.URL + "/tool", Verification: sdk.ArtifactVerification{ChecksumURL: server.URL + "/SHA256SUMS"},
		}})).To(MatchError(ContainSubstring("checksum file unavailable")))
	})

	It("doesn't judge a URL that needs its credentials or query", func() {
		server := httptest.NewServer(http.NotFoundHandler())
		DeferCleanup(server.Close)
		for _, raw := range []string{strings.Replace(server.URL, "://", "://user:pass@", 1) + "/file", server.URL + "/file?name=tool"} {
			Expect(checkChannelDownloads(context.Background(), map[string]any{"url": raw}, []sdk.PlannedDownload{{URL: raw}})).To(Succeed())
		}
	})
})
