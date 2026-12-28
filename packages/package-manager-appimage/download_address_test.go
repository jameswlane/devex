package main

import (
	"bytes"
	"context"
	"net"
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
		resolveToLoopback()
		proxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path == "/redirect.AppImage" {
				http.Redirect(w, r, "https://internal.vendor.test:1/opaque", http.StatusFound)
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
	}, Entry("direct", "https://internal.vendor.test:1/tool.AppImage"), Entry("redirect", "http://vendor.test/redirect.AppImage"))
})

// resolveToLoopback answers every IPv4 lookup with 127.0.0.1, so the specs
// don't depend on how the host's resolver treats special names.
func resolveToLoopback() {
	server, err := net.ListenPacket("udp4", "127.0.0.1:0")
	Expect(err).NotTo(HaveOccurred())
	DeferCleanup(server.Close)
	go func() {
		query := make([]byte, 1500)
		for {
			n, client, err := server.ReadFrom(query)
			if err != nil {
				return
			}
			if n < 12 {
				continue
			}
			nameEnd := bytes.IndexByte(query[12:n], 0)
			if nameEnd < 0 || 12+nameEnd+5 > n {
				continue
			}
			question := query[12 : 12+nameEnd+5]
			isA := question[nameEnd+2] == 1
			// Header: the query's ID, a successful recursive reply, one question.
			reply := append([]byte{query[0], query[1], 0x81, 0x80, 0, 1, 0, 0, 0, 0, 0, 0}, question...)
			if isA {
				reply[7] = 1
				// Answer: the question's name, type A, class IN, TTL 0, 127.0.0.1.
				reply = append(reply, 0xc0, 12, 0, 1, 0, 1, 0, 0, 0, 0, 0, 4, 127, 0, 0, 1)
			}
			_, _ = server.WriteTo(reply, client)
		}
	}()
	old := net.DefaultResolver
	DeferCleanup(func() { net.DefaultResolver = old })
	net.DefaultResolver = &net.Resolver{PreferGo: true, Dial: func(ctx context.Context, _, _ string) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, "udp4", server.LocalAddr().String())
	}}
}
