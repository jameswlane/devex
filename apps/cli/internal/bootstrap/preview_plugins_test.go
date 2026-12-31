package bootstrap

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/user"
	"runtime"
	"strings"
	"sync/atomic"
	"time"

	"github.com/jameswlane/devex/apps/cli/internal/testhelper"
	sdk "github.com/jameswlane/devex/packages/plugin-sdk"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

var _ = Describe("Plugins for a dry run behind sudo (#1570)", func() {
	const (
		name   = "tool-preview"
		plugin = "#!/bin/sh\necho '{\"name\":\"tool-preview\",\"version\":\"1.0.0\",\"api_version\":2,\"supports_describe\":true}'\n"
	)
	var (
		home     string
		elevated sdk.PrivilegeResolver
		// unprepared counts requests made before the cache folder existed.
		unprepared atomic.Int32
	)

	BeforeEach(func() {
		if runtime.GOOS == "windows" || os.Getuid() == 0 {
			Skip("needs a Unix user other than root to stand in for the invoking user")
		}
		home = GinkgoT().TempDir()
		unprepared.Store(0)
		testhelper.SetProfileEnv(GinkgoT(), home)
		previews := sdk.PathsForHome(home).PluginPreviews()
		// The invoking user is the one running the specs, who may own the files.
		elevated = sdk.NewPrivilegeResolver()
		elevated.Elevated = true
		elevated.Getenv = func(key string) string { return map[string]string{"SUDO_USER": "invoker"}[key] }
		elevated.LookupUser = func(string) (*user.User, error) {
			return &user.User{Username: "invoker", Uid: fmt.Sprint(os.Getuid()), Gid: fmt.Sprint(os.Getgid()), HomeDir: home}, nil
		}

		var registry *httptest.Server
		registry = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if _, err := os.Stat(previews); err != nil {
				unprepared.Add(1)
			}
			if strings.Contains(r.URL.Path, "download") || r.URL.Path == "/binary" {
				http.ServeContent(w, r, "", time.Time{}, strings.NewReader(plugin))
				return
			}
			_ = json.NewEncoder(w).Encode(sdk.PluginMetadata{
				PluginInfo: sdk.PluginInfo{Name: name, Version: "1.0.0"},
				Binaries: map[string]sdk.PlatformBinary{runtime.GOOS + "-" + runtime.GOARCH: {
					URL: registry.URL + "/binary", Checksum: fmt.Sprintf("%x", sha256.Sum256([]byte(plugin))), Size: int64(len(plugin)),
				}},
			})
		}))
		DeferCleanup(registry.Close)
		GinkgoT().Setenv("DEVEX_PLUGIN_REGISTRY_URL", registry.URL)
	})

	DescribeTable("ignores an installed plugin with an obsolete API", func(fetch bool) {
		dir := sdk.PathsForHome(home).Plugins()
		Expect(os.MkdirAll(dir, 0700)).To(Succeed())
		old := strings.Replace(plugin, `"api_version":2`, `"api_version":1`, 1)
		root, err := os.OpenRoot(dir)
		Expect(err).NotTo(HaveOccurred())
		DeferCleanup(root.Close)
		Expect(root.WriteFile("devex-plugin-"+name, []byte(old), 0700)).To(Succeed())
		plugins, err := newPreviewPlugins(elevated, fetch)
		Expect(err).NotTo(HaveOccurred())
		plugins.Prepare(context.Background(), map[string][]string{name: {""}})
		meta, err := plugins.Metadata(name, "")
		if !fetch {
			Expect(err).To(MatchError(ErrPluginNotInstalled))
			return
		}
		Expect(err).NotTo(HaveOccurred())
		Expect(meta.APIVersion).To(Equal(sdk.APIVersion))
		Expect(meta.Path).To(HavePrefix(sdk.PathsForHome(home).PluginPreviews()))
	}, Entry("with a replacement", true), Entry("without fetching", false))

	It("fetches a missing plugin into the invoking user's cache", func() {
		plugins, err := newPreviewPlugins(elevated, true)
		Expect(err).NotTo(HaveOccurred())
		plugins.Prepare(context.Background(), map[string][]string{name: {""}})
		metadata, err := plugins.Metadata(name, "")
		Expect(err).NotTo(HaveOccurred())
		Expect(metadata.Path).To(HavePrefix(sdk.PathsForHome(home).PluginPreviews()))
		Expect(sdk.PathsForHome(home).Plugins()).NotTo(BeADirectory())
	})

	// Downloads that run side by side would otherwise see the folder while it
	// still belongs to root, and refuse it.
	It("hands the cache folder to the invoking user before any download starts", func() {
		plugins, err := newPreviewPlugins(elevated, true)
		Expect(err).NotTo(HaveOccurred())
		plugins.Prepare(context.Background(), map[string][]string{name: {""}})
		_, err = plugins.Metadata(name, "")
		Expect(err).NotTo(HaveOccurred())
		Expect(unprepared.Load()).To(BeZero())
	})
})
