package main

import (
	"context"
	"net/http"
	"net/http/httptest"
	"net/url"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

var _ = Describe("Download address regressions", func() {
	DescribeTable("rejects private literal addresses", func(host string) {
		Expect(NewAppimagePlugin().validateURL("https://" + host + "/x")).To(HaveOccurred())
	}, Entry("private", "172.24.2.3"), Entry("mapped", "[::ffff:127.0.0.1]"), Entry("link local", "169.254.1.1"))
	DescribeTable("checks connections while allowing a loopback proxy", func(source string) {
		proxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path == "/redirect.AppImage" {
				http.Redirect(w, r, "https://localhost.:1/opaque", http.StatusFound)
				return
			}
			w.Header().Set("Content-Type", "application/octet-stream")
			_, _ = w.Write([]byte("fixture"))
		}))
		DeferCleanup(proxy.Close)
		u, err := url.Parse(proxy.URL)
		Expect(err).NotTo(HaveOccurred())
		old := http.DefaultTransport
		DeferCleanup(func() { http.DefaultTransport = old })
		http.DefaultTransport = &http.Transport{Proxy: func(r *http.Request) (*url.URL, error) {
			if r.URL.Hostname() == "vendor.test" {
				return u, nil
			}
			return nil, nil
		}}
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		client := NewAppimagePlugin().urlClient(time.Second)
		fetch := func(source string) error {
			req, err := http.NewRequestWithContext(ctx, http.MethodGet, source, nil)
			Expect(err).NotTo(HaveOccurred())
			resp, err := client.Do(req)
			if resp != nil {
				_ = resp.Body.Close()
			}
			return err
		}
		Expect(fetch("http://vendor.test/tool.AppImage")).To(Succeed())
		Expect(fetch(source)).To(MatchError(ContainSubstring("private IP")))
	}, Entry("direct", "https://localhost.:1/tool.AppImage"), Entry("redirect", "http://vendor.test/redirect.AppImage"))
})
