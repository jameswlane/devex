package installers

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"

	sdk "github.com/jameswlane/devex/packages/plugin-sdk"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

var _ = Describe("Channel download checks", func() {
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

	It("doesn't judge a URL that needs its credentials or query", func() {
		server := httptest.NewServer(http.NotFoundHandler())
		DeferCleanup(server.Close)
		for _, raw := range []string{strings.Replace(server.URL, "://", "://user:pass@", 1) + "/file", server.URL + "/file?name=tool"} {
			Expect(checkChannelDownloads(context.Background(), map[string]any{"url": raw}, []sdk.PlannedDownload{{URL: raw}})).To(Succeed())
		}
	})
})
