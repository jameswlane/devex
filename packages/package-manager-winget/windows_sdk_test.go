package main_test

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"time"

	main "github.com/jameswlane/devex/packages/package-manager-winget"
	sdk "github.com/jameswlane/devex/packages/plugin-sdk"
	"github.com/jameswlane/devex/packages/plugin-sdk/sdktest"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

const (
	sdkID   = "Microsoft.VisualStudio.Component.Windows11SDK.26100"
	version = "10.0.26100"
	catalog = `{"info":{},"packages":[
		{"type":"Component","id":"Microsoft.VisualStudio.Component.Windows11SDK.26100"},
		{"type":"Component","id":"Microsoft.VisualStudio.Component.Windows10SDK.19041","outOfSupport":true},
		{"type":"Component","id":"Microsoft.VisualStudio.Component.Windows11SDK.22621"},
		{"type":"Other","id":"Microsoft.VisualStudio.Component.Windows11SDK.22000"}],"extra":[] }`
)

func sdkRequest(command, product string, v any, ids ...string) sdk.Request {
	vs := map[string]any{"windows_sdk": v}
	if len(ids) > 0 {
		vs["components"] = ids
	}
	return sdktest.NewRequest(command).Scope("system").Item(map[string]any{
		"id": "Studio", "packages": []string{product}, "visual_studio": vs,
	}).Build()
}

func fakeChannel(mode string) *atomic.Int32 {
	hits := &atomic.Int32{}
	var server *httptest.Server
	server = httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		if r.URL.Path == "/catalog" {
			if mode == "invalid" {
				fmt.Fprint(w, catalog+"!")
				return
			}
			if mode == "slow catalog" {
				fmt.Fprint(w, catalog[:40])
				_ = http.NewResponseController(w).Flush()
				<-r.Context().Done()
				return
			}
			if mode == "large catalog" {
				w.Header().Set("Content-Length", "67108865")
			}
			fmt.Fprint(w, "\ufeff"+catalog)
			return
		}
		url, plain := server.URL+"/catalog", strings.Replace(server.URL, "https:", "http:", 1)
		switch mode {
		case "insecure":
			url = plain
		case "redirect":
			http.Redirect(w, r, plain, http.StatusFound)
			return
		case "large":
			fmt.Fprint(w, strings.Repeat(" ", 1<<20))
		case "unavailable":
			w.WriteHeader(http.StatusBadGateway)
			return
		case "18":
			if r.URL.Path != "/18" {
				w.WriteHeader(http.StatusNotFound)
				return
			}
		}
		fmt.Fprintf(w, "\ufeff"+`{"channelItems":[{"type":"Manifest","id":"Microsoft.VisualStudio.Manifests.VisualStudio","payloads":[{"url":%q}]}]}`, url)
	}))
	DeferCleanup(server.Close)
	DeferCleanup(main.UseStudioChannel(server.Client(), server.URL))
	return hits
}

var _ = Describe("Windows SDK selection", func() {
	var plugin *main.WingetPlugin
	BeforeEach(func() {
		GinkgoT().Setenv("PATH", GinkgoT().TempDir())
		DeferCleanup(main.UseInstallerDirectory(GinkgoT().TempDir()))
		plugin = main.NewWingetPlugin()
	})
	for _, bad := range []any{"", "10.0.1234", "10.0.261000", "11.0.26100", "10.0.26100.1", "10.0.26100 ", 26100, nil} {
		It(fmt.Sprintf("rejects %v", bad), func() {
			_, err := plugin.ExecuteRequest(context.Background(), sdkRequest(sdk.CommandIsInstalled, buildTools, bad), nil)
			Expect(err).To(MatchError(ContainSubstring(version)))
		})
	}
	It("detects duplicate component IDs", func() {
		_, err := plugin.ExecuteRequest(context.Background(), sdkRequest(sdk.CommandIsInstalled, buildTools, version, strings.ToUpper(sdkID)), nil)
		Expect(err).To(MatchError(ContainSubstring("duplicate Visual Studio ID")))
	})
	DescribeTable("maps an SDK alone to one component", func(v, id string, unsupported bool) {
		hits := fakeChannel("18")
		req := sdkRequest(sdk.CommandInstall, "Microsoft.VisualStudio.Community", v)
		desc, err := sdktest.DescribeProvider(context.Background(), plugin, req)
		Expect(err).NotTo(HaveOccurred())
		Expect(hits.Load()).To(Equal(int32(2)))
		Expect(desc.Actions[0].Detail).To(HaveSuffix("--add " + id + `"`))
		Expect(desc.Notes).To(ContainElement("Windows SDK: " + v))
		Expect(strings.Contains(strings.Join(desc.Notes, " "), "out of support")).To(Equal(unsupported))
	}, Entry("Kits folder", version+".0", sdkID, false), Entry("Windows 10", "10.0.19041", "Microsoft.VisualStudio.Component.Windows10SDK.19041", true))
	DescribeTable("fails before adding a retired SDK", func(dry bool) {
		fakeChannel("")
		req := sdkRequest(sdk.CommandInstall, buildTools, "10.0.22000")
		req.Options.DryRun = dry
		_, err := plugin.ExecuteRequest(context.Background(), req, nil)
		Expect(err).To(MatchError(ContainSubstring("Windows SDK 10.0.22000 is no longer offered for Visual Studio 2022. Offered: 10.0.19041 (out of support), 10.0.22621, 10.0.26100")))
	}, Entry("dry run", true), Entry("real request", false))
	DescribeTable("keeps the plan and warns", func(mode, reason string) {
		hits := fakeChannel(mode)
		if mode == "slow catalog" {
			DeferCleanup(main.UseStudioTimeout(time.Second))
		}
		req := sdkRequest(sdk.CommandInstall, buildTools, version)
		req.Options.Offline = mode == "offline"
		desc, err := sdktest.DescribeProvider(context.Background(), plugin, req)
		Expect(err).NotTo(HaveOccurred())
		Expect(desc.Notes).To(ContainElement(ContainSubstring("Could not check whether Microsoft still offers Windows SDK " + version + ": " + reason)))
		Expect(desc.Actions[0].Detail).To(ContainSubstring(sdkID))
		if req.Options.Offline {
			Expect(hits.Load()).To(BeZero())
		}
	},
		Entry("offline", "offline", "offline mode"),
		Entry("unavailable", "unavailable", "HTTP 502"),
		Entry("large", "large", "response too large"),
		Entry("large catalog", "large catalog", "response too large"),
		Entry("slow catalog", "slow catalog", "context deadline exceeded"),
		Entry("insecure", "insecure", "expected an HTTPS URL"),
		Entry("redirect", "redirect", "request failed"),
		Entry("invalid", "invalid", "invalid response"),
	)
})
