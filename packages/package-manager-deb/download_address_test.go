package main

import (
	"context"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

var _ = Describe("Download address regressions", func() {
	DescribeTable("checks connections while allowing a loopback proxy", func(source string) {
		proxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path == "/redirect.deb" {
				http.Redirect(w, r, "https://localhost.:1/opaque", http.StatusFound)
				return
			}
			w.Header().Set("Content-Type", "application/vnd.debian.binary-package")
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
		path := filepath.Join(GinkgoT().TempDir(), "tool.deb")
		Expect(os.WriteFile(path, nil, 0600)).To(Succeed())
		fetch := func(source string) error { return NewDebPlugin().downloadDebFile(ctx, source, path) }
		Expect(fetch("http://vendor.test/tool.deb")).To(Succeed())
		Expect(fetch(source)).To(MatchError(ContainSubstring("private IP")))
	}, Entry("direct", "https://localhost.:1/tool.deb"), Entry("redirect", "http://vendor.test/redirect.deb"))
})
