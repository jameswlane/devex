package catalog

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/jameswlane/devex/apps/cli/internal/types"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

func TestCatalog(t *testing.T) { RegisterFailHandler(Fail); RunSpecs(t, "Registry catalog") }

var _ = Describe("Registry catalog", func() {
	var fixture []byte
	var server *httptest.Server
	var client *Client
	BeforeEach(func() {
		var err error
		fixture, err = os.ReadFile("testdata/applications.json")
		Expect(err).NotTo(HaveOccurred())
		server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { _, _ = w.Write(fixture) }))
		client = NewClient(server.URL)
	})
	AfterEach(func() { server.Close() })
	It("maps a recorded registry response, keeping install options and platform constraints", func() {
		apps, _, _, err := client.List(context.Background(), Filters{}, "")
		Expect(err).NotTo(HaveOccurred())
		Expect(apps).To(HaveLen(2))
		Expect(apps[0].Name).To(Equal("Eza"))
		Expect(apps[0].Category).To(Equal("System Utilities"))
		Expect(apps[0].Install).NotTo(BeEmpty())
		pacman := apps[0].Install[0]
		Expect(pacman.Provider).To(Equal("pacman"))
		Expect(pacman.Packages()).To(Equal([]string{"eza"}))
		Expect(pacman.Platforms).To(ContainElement("arch"))
		Expect(apps[1].Name).To(Equal("GitHub CLI"))
		Expect(apps[1].Install[0].Platforms).To(ContainElement("fedora@>=41"))
	})
	It("reads the recorded detail response by escaped name", func() {
		detail, err := os.ReadFile("testdata/application.json")
		Expect(err).NotTo(HaveOccurred())
		server.Config.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			Expect(r.URL.Path).To(Equal("/api/v1/applications/git"))
			_, _ = w.Write(detail)
		})
		app, err := client.Get(context.Background(), "git")
		Expect(err).NotTo(HaveOccurred())
		Expect(app.Install).To(HaveLen(1))
		Expect(app.Install[0].Provider).To(Equal("apt"))
		Expect(app.Install[0].Packages()).To(Equal([]string{"git"}))
	})
	It("keeps v2 install options, sources, depends_on, and hooks", func() {
		a := Application{Name: "tool", DesktopEnvironments: []string{"gnome"}, Platforms: map[string]json.RawMessage{
			"depends_on": json.RawMessage(`["curl"]`),
			"install": json.RawMessage(`[
				{
					"provider": "apt",
					"platforms": ["debian", "ubuntu"],
					"official": true,
					"hooks": {
						"pre_install": [{"command": "prepare-tool", "shell": "bash", "sleep": 2}],
						"post_install": [{"command": "tool init", "shell_init": {"PowerShell": "tool init pwsh", "bash": "eval \"$(tool init bash)\""}, "path": ["~/.tool/bin"]}]
					},
					"apt": {
						"packages": ["tool"],
						"sources": [{"name": "tool", "uri": "https://example.invalid", "suites": ["stable"], "components": ["main"], "key_url": "https://example.invalid/key.gpg", "key_fingerprint": "7F38BBB59D064DBCB3D84D725612B36462313325"}],
						"options": {
							"uninstall_command": "tool"
						}
					}
				},
				{
					"provider": "dnf",
					"platforms": ["fedora"],
					"dnf": {"packages": ["tool"]}
				}
			]`),
		}}
		app, err := Map(a)
		Expect(err).NotTo(HaveOccurred())
		Expect(app.DesktopEnvironments).To(Equal([]string{"gnome"}))
		Expect(app.DependsOn).To(Equal([]string{"curl"}))
		Expect(app.Install).To(HaveLen(2))
		Expect(app.Install[0].Provider).To(Equal("apt"))
		Expect(app.Install[0].Official).To(BeTrue())
		Expect(app.Install[0].UninstallCommand()).To(Equal("tool"))
		Expect(app.Install[0].HasProviderSources()).To(BeTrue())
		Expect(app.Install[0].Hooks.PreInstall).To(Equal([]types.InstallCommand{{Command: "prepare-tool", Shell: "bash", Sleep: 2}}))
		Expect(app.Install[0].Hooks.PostInstall).To(Equal([]types.InstallCommand{{
			Command:   "tool init",
			ShellInit: map[string]string{"PowerShell": "tool init pwsh", "bash": `eval "$(tool init bash)"`},
			Path:      []string{"~/.tool/bin"},
		}}))
		Expect(app.Install[1].Provider).To(Equal("dnf"))
		Expect(app.Install[1].Platforms).To(Equal([]string{"fedora"}))
	})
	It("decodes universal options with omitted platforms and keeps them installable", func() {
		var a Application
		Expect(json.Unmarshal([]byte(`{"name":"universal-tool","description":"Cross-platform tool","category":"Development","platforms":{"install":[{"provider":"mise","hooks":{"post_install":[{"command":"universal-tool --version"}]},"mise":{"packages":["universal-tool@latest"]}}]}}`), &a)).To(Succeed())
		app, err := Map(a)
		Expect(err).NotTo(HaveOccurred())
		Expect(app.Install).To(HaveLen(1))
		Expect(app.Install[0].Provider).To(Equal("mise"))
		merged := WithBundled([]types.CrossPlatformApp{{Name: "git", Install: []types.InstallOption{{Provider: "apt", Platforms: []string{"linux"}, Config: map[string]any{"packages": []string{"git"}}}}}}, []types.CrossPlatformApp{app})
		Expect(merged).To(HaveLen(2))
		opt := merged[1].SelectedOption()
		Expect(opt.Provider).To(Equal("mise"))
		Expect(opt.InstallCommand()).To(Equal("universal-tool@latest"))
		Expect(opt.Hooks.PostInstall).To(Equal([]types.InstallCommand{{Command: "universal-tool --version"}}))
	})
	It("rejects a malformed install list", func() {
		_, err := Map(Application{Name: "tool", Platforms: map[string]json.RawMessage{"install": json.RawMessage(`"apt"`)}})
		Expect(err).To(HaveOccurred())
	})
	Describe("WithBundled", func() {
		bundled := []types.CrossPlatformApp{
			{Name: "git", DependsOn: []string{"ca-certificates"}, Install: []types.InstallOption{{Provider: "apt", Platforms: []string{"linux"}, Config: map[string]any{"packages": []string{"git"}}}}},
			{Name: "Docker", Install: []types.InstallOption{{Provider: "apt", Platforms: []string{"linux"}, Config: map[string]any{"packages": []string{"docker-ce"}}}}},
		}
		It("keeps every bundled definition when the registry is partial or lossy", func() {
			registry := []types.CrossPlatformApp{{Name: "GIT", Install: []types.InstallOption{{Provider: "dnf", Platforms: []string{"fedora"}, Config: map[string]any{"packages": []string{"git"}}}}}}
			merged := WithBundled(bundled, registry)
			Expect(merged).To(Equal(bundled))
		})
		It("adds installable registry applications the binary does not ship", func() {
			registry := []types.CrossPlatformApp{
				{Name: "newtool", Install: []types.InstallOption{{Provider: "apt", Platforms: []string{"linux"}, Config: map[string]any{"packages": []string{"newtool"}}}}},
				{Name: "empty"},
				{Name: "alt-only", Install: []types.InstallOption{{Provider: "dnf", Platforms: []string{"fedora"}, Config: map[string]any{"packages": []string{"alt"}}}}},
			}
			merged := WithBundled(bundled, registry)
			names := make([]string, 0, len(merged))
			for _, app := range merged {
				names = append(names, app.Name)
			}
			Expect(names).To(Equal([]string{"git", "Docker", "newtool", "alt-only"}))
		})
		It("returns the bundled applications when the registry is empty", func() {
			Expect(WithBundled(bundled, nil)).To(Equal(bundled))
		})
	})
	It("paginates and forwards search, category, and platform filters", func() {
		calls := 0
		server.Config.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			calls++
			Expect(r.URL.Query().Get("search")).To(Equal("git"))
			Expect(r.URL.Query().Get("category")).To(Equal("development"))
			Expect(r.URL.Query().Get("platform")).To(Equal("linux"))
			var response map[string]any
			Expect(json.Unmarshal(fixture, &response)).To(Succeed())
			pagination := response["pagination"].(map[string]any)
			pagination["page"] = calls
			pagination["hasNext"] = calls == 1
			Expect(json.NewEncoder(w).Encode(response)).To(Succeed())
		})
		apps, tag, _, err := client.List(context.Background(), Filters{Search: "git", Category: "development", Platform: "linux"}, "")
		Expect(err).NotTo(HaveOccurred())
		Expect(apps).To(HaveLen(4))
		Expect(calls).To(Equal(2))
		Expect(tag).To(BeEmpty())
	})
	It("returns typed HTTP status errors", func() {
		server.Config.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(503) })
		_, _, _, err := client.List(context.Background(), Filters{}, "")
		var apiErr *APIError
		Expect(errors.As(err, &apiErr)).To(BeTrue())
		Expect(apiErr.Status).To(Equal(503))
	})
	It("rejects malformed contracts rather than caching empty catalogs", func() {
		fixture = []byte(`{"applications":[]}`)
		_, _, _, err := client.List(context.Background(), Filters{}, "")
		Expect(err).To(HaveOccurred())
	})
	It("honors timeout and caller cancellation", func() {
		server.Config.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { <-r.Context().Done() })
		client.HTTP.Timeout = 10 * time.Millisecond
		_, _, _, err := client.List(context.Background(), Filters{}, "")
		Expect(err).To(HaveOccurred())
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		_, _, _, err = client.List(ctx, Filters{}, "")
		Expect(errors.Is(err, context.Canceled)).To(BeTrue())
	})
	It("uses TTL then ETag revalidation, and falls back to stale cache offline", func() {
		calls := 0
		server.Config.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			calls++
			if r.Header.Get("If-None-Match") == `"v1"` {
				w.WriteHeader(304)
				return
			}
			w.Header().Set("ETag", `"v1"`)
			_, _ = w.Write(fixture)
		})
		store := Store{Client: client, Dir: GinkgoT().TempDir(), TTL: time.Hour}
		Expect(store.Load(context.Background(), nil).Source).To(Equal("registry"))
		Expect(store.Load(context.Background(), nil).Source).To(Equal("cache"))
		Expect(calls).To(Equal(1))
		store.TTL = 0
		Expect(store.Load(context.Background(), nil).Source).To(Equal("cache (revalidated)"))
		Expect(calls).To(Equal(2))
		store.Offline = true
		result := store.Load(context.Background(), nil)
		Expect(result.Source).To(Equal("cache (stale)"))
		Expect(result.Apps).To(HaveLen(2))
		Expect(calls).To(Equal(2))
	})
	It("uses stale cache on 5xx and bundled data without cache", func() {
		store := Store{Client: client, Dir: GinkgoT().TempDir()}
		Expect(store.Load(context.Background(), nil).Source).To(Equal("registry"))
		server.Config.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(500) })
		result := store.Load(context.Background(), nil)
		Expect(result.Source).To(Equal("cache (stale)"))
		Expect(result.Warning).To(HaveOccurred())
		store.Dir = GinkgoT().TempDir()
		result = store.Load(context.Background(), []types.CrossPlatformApp{{Name: "bundled"}})
		Expect(result.Source).To(Equal("bundled"))
		Expect(result.Apps[0].Name).To(Equal("bundled"))
		store.Offline = true
		Expect(store.Load(context.Background(), nil).Source).To(Equal("bundled"))
	})
	It("returns a typed 404 for missing detail entries", func() {
		server.Config.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(404) })
		_, err := client.Get(context.Background(), "missing")
		var apiErr *APIError
		Expect(errors.As(err, &apiErr)).To(BeTrue())
		Expect(apiErr.Status).To(Equal(404))
	})
	It("does not replace a complete cache with a failed continuation page", func() {
		store := Store{Client: client, Dir: GinkgoT().TempDir()}
		Expect(store.Load(context.Background(), nil).Source).To(Equal("registry"))
		server.Config.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Query().Get("page") == "2" {
				w.WriteHeader(503)
				return
			}
			_, _ = w.Write(bytes.ReplaceAll(fixture, []byte(`"hasNext": false`), []byte(`"hasNext": true`)))
		})
		result := store.Load(context.Background(), nil)
		Expect(result.Source).To(Equal("cache (stale)"))
		Expect(result.Apps).To(HaveLen(2))
		Expect(result.Warning).To(HaveOccurred())
	})
	It("isolates registry caches and tolerates unwritable cache storage", func() {
		dir := GinkgoT().TempDir()
		store := Store{Client: client, Dir: dir}
		Expect(store.Load(context.Background(), nil).Source).To(Equal("registry"))
		store.Client = NewClient("http://127.0.0.1:1")
		store.Offline = true
		Expect(store.Load(context.Background(), nil).Source).To(Equal("bundled"))
		file := filepath.Join(dir, "file")
		Expect(os.WriteFile(file, []byte("file"), 0600)).To(Succeed())
		store.Client = client
		store.Dir = file
		store.Offline = false
		result := store.Load(context.Background(), nil)
		Expect(result.Source).To(Equal("registry"))
		Expect(result.Warning).To(HaveOccurred())
	})
})
