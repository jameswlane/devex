package main

import (
	"context"
	"errors"
	"net/http"
	"net/netip"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"

	sdk "github.com/jameswlane/devex/packages/plugin-sdk"
	"github.com/jameswlane/devex/packages/plugin-sdk/sdktest"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

var environmentProxy = curlProxy

// Keep every script and archive spec independent of host DNS and proxies.
var _ = BeforeEach(func() {
	previous, proxy := lookupIP, curlProxy
	DeferCleanup(func() { lookupIP, curlProxy = previous, proxy })
	curlProxy = func(*http.Request) (*url.URL, error) { return nil, nil }
	lookupIP = func(context.Context, string, string) ([]netip.Addr, error) {
		return []netip.Addr{netip.MustParseAddr("203.0.113.1")}, nil
	}
})

var _ = Describe("Download address regressions", func() {
	const source = "https://vendor.test/setup"
	var recorder *sdktest.Recorder
	var dest string
	BeforeEach(func() {
		recorder = sdktest.NewRecorder(GinkgoT(), "curl")
		dest = filepath.Join(GinkgoT().TempDir(), "download")
		command := sdk.NewCommandContext
		DeferCleanup(func() { sdk.NewCommandContext = command })
		lookupIP = func(_ context.Context, _, host string) ([]netip.Addr, error) {
			ips := []netip.Addr{netip.MustParseAddr("203.0.113.1"), netip.MustParseAddr("2001:db8::1")}
			if host == "private.test" {
				ips = append(ips, netip.MustParseAddr("127.0.0.1"))
			}
			return ips, nil
		}
		sdk.NewCommandContext = func(ctx context.Context, name string, args ...string) *exec.Cmd {
			if name == "curl" {
				i := slices.Index(args, "-o")
				if i >= 0 {
					Expect(os.WriteFile(args[i+1], []byte("body for "+args[len(args)-1]), 0600)).To(Succeed())
				}
			}
			return command(ctx, name, args...)
		}
	})
	It("refuses mixed DNS answers before running curl", func() {
		Expect(downloadArtifact(context.Background(), "https://private.test/install", dest)).To(HaveOccurred())
		Expect(recorder.Calls("curl")).To(BeEmpty())
	})
	It("checks redirect DNS and discards the redirect body", func() {
		recorder.Fallback("curl", sdktest.Response{Stdout: "302 https://private.test/tool"})
		Expect(downloadArtifact(context.Background(), source, dest)).To(HaveOccurred())
		Expect(recorder.Calls("curl")).To(HaveLen(1))
		Expect(dest).NotTo(BeAnExistingFile())
	})
	It("uses the proxy without resolving or pinning", func() {
		curlProxy = http.ProxyURL(&url.URL{Scheme: "http", Host: "127.0.0.1:3128"})
		lookupIP = func(context.Context, string, string) ([]netip.Addr, error) {
			Fail("proxy resolves the destination")
			return nil, nil
		}
		recorder.Fallback("curl", sdktest.Response{Stdout: "200 "})
		Expect(downloadArtifact(context.Background(), source, dest)).To(Succeed())
		args := recorder.Calls("curl")[0].Args
		Expect(args).To(ContainElement("--no-location"))
		Expect(args).NotTo(ContainElement("--resolve"))
	})
	It("honours ALL_PROXY and NO_PROXY and never reads the curlrc", func() {
		for _, name := range []string{"https_proxy", "HTTPS_PROXY", "all_proxy", "no_proxy", "NO_PROXY"} {
			GinkgoT().Setenv(name, "")
		}
		GinkgoT().Setenv("ALL_PROXY", "socks5h://127.0.0.1:1080")
		curlProxy = environmentProxy
		recorder.Fallback("curl", sdktest.Response{Stdout: "200 "})
		Expect(downloadArtifact(context.Background(), source, dest)).To(Succeed())
		GinkgoT().Setenv("NO_PROXY", "vendor.test")
		Expect(downloadArtifact(context.Background(), source, dest)).To(Succeed())
		calls := recorder.Calls("curl")
		Expect(calls).To(HaveLen(2))
		Expect(calls[0].Args).NotTo(ContainElement("--resolve"))
		Expect(calls[1].Args).To(ContainElements("--resolve", "--noproxy", "*"))
		for _, call := range calls {
			Expect(call.Args[0]).To(Equal("-q"))
		}
	})
	DescribeTable("refuses names curl reads as an address", func(host string) {
		Expect(NewCurlpipePlugin().ValidateScriptURL("https://" + host + "/x")).To(HaveOccurred())
	}, Entry("decimal", "2130706433"), Entry("short", "127.1"), Entry("octal", "0177.0.0.1"), Entry("hex", "0x7f000001"),
		Entry("leading zero", "127.0.0.08"), Entry("trailing dot", "localhost."))
	It("connects to a public literal without a pin", func() {
		recorder.Fallback("curl", sdktest.Response{Stdout: "200 "})
		Expect(downloadArtifact(context.Background(), "https://[2001:db8::1]/x", dest)).To(Succeed())
		Expect(recorder.Calls("curl")[0].Args).NotTo(ContainElement("--resolve"))
	})
	It("pins both hops and previews only the opaque final response", func() {
		target := "https://storage.test:444/token?a=1&b=2"
		original := sdk.NewCommandContext
		sdk.NewCommandContext = func(ctx context.Context, name string, args ...string) *exec.Cmd {
			if name == "curl" {
				status := "302 " + target
				if args[len(args)-1] == target {
					status = "200 "
				}
				recorder.Fallback("curl", sdktest.Response{Stdout: status})
			}
			return original(ctx, name, args...)
		}
		body, err := NewCurlpipePlugin().DownloadScriptToString(context.Background(), source)
		Expect(err).NotTo(HaveOccurred())
		Expect(body).To(Equal("body for " + target))
		calls := recorder.Calls("curl")
		Expect(calls).To(HaveLen(2))
		for i, host := range []string{"vendor.test:443", "storage.test:444"} {
			Expect(strings.Join(calls[i].Args, " ")).To(ContainSubstring("--resolve " + host + ":203.0.113.1,[2001:db8::1]"))
		}
	})
	It("never prints a refused redirect in preview", func() {
		recorder.Fallback("curl", sdktest.Response{Stdout: "302 https://172.28.1.1/tool"})
		var err error
		output := sdktest.CaptureStdout(GinkgoT(), func() { err = NewCurlpipePlugin().downloadScript(context.Background(), source) })
		Expect(err).To(HaveOccurred())
		Expect(output).To(BeEmpty())
	})
	It("preserves curl errors and removes partial content", func() {
		recorder.Fallback("curl", sdktest.Response{ExitCode: 28, Stderr: "timed out"})
		err := downloadArtifact(context.Background(), source, dest)
		Expect(err).To(MatchError(ContainSubstring("timed out")))
		var exit *exec.ExitError
		Expect(err).To(HaveOccurred())
		Expect(errors.As(err, &exit)).To(BeTrue())
		Expect(exit.ExitCode()).To(Equal(28))
		Expect(dest).NotTo(BeAnExistingFile())
	})
	It("stops after ten redirects", func() {
		recorder.Fallback("curl", sdktest.Response{Stdout: "302 " + source})
		Expect(downloadArtifact(context.Background(), source, dest)).To(HaveOccurred())
		Expect(recorder.Calls("curl")).To(HaveLen(11))
		Expect(dest).NotTo(BeAnExistingFile())
	})
})
