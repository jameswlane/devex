package providers_test

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/jameswlane/devex/apps/cli/internal/providers"
	sdk "github.com/jameswlane/devex/packages/plugin-sdk"
)

func manifest(name, kind string, platforms []string, provides, roles, requires []string) sdk.PluginMetadata {
	return sdk.PluginMetadata{
		PluginInfo: sdk.PluginInfo{Name: name, Provides: provides, Roles: roles, Requires: requires},
		Platforms:  platforms,
		Type:       kind,
	}
}

var _ = Describe("Providers from plugin manifests (#865)", func() {
	It("falls back to the registry policy for a legacy executable, but not over explicit defaults", func() {
		meta := manifest("package-manager-other", "package-manager", []string{"linux"}, []string{"other"}, nil, nil)
		remote := meta
		remote.Supports.Catalog = &sdk.CatalogPolicy{ScriptDownload: true}
		index := map[string]sdk.PluginMetadata{remote.Name: remote}
		legacy := providers.Build(index, map[string]sdk.PluginMetadata{meta.Name: meta})["other"]
		Expect(legacy.CatalogKnown).To(BeTrue())
		Expect(legacy.Catalog.ScriptDownload).To(BeTrue())
		unknown := providers.Build(map[string]sdk.PluginMetadata{}, map[string]sdk.PluginMetadata{meta.Name: meta})["other"]
		Expect(unknown.CatalogKnown).To(BeFalse())
		meta.Catalog = &sdk.CatalogPolicy{}
		current := providers.Build(index, map[string]sdk.PluginMetadata{meta.Name: meta})["other"]
		Expect(current.CatalogKnown).To(BeTrue())
		Expect(current.Catalog.ScriptDownload).To(BeFalse())
	})
	It("reads catalog policy before download and respects installed overrides", func() {
		remote := manifest("package-manager-other", "package-manager", []string{"linux"}, []string{"other"}, nil, nil)
		remote.Schemas = []string{"item"}
		remote.Supports.Catalog = &sdk.CatalogPolicy{Maintenance: []string{"update"}}
		index := map[string]sdk.PluginMetadata{remote.Name: remote}
		Expect(providers.Build(index, nil)["other"].ItemSchema).To(BeTrue())
		Expect(providers.Build(index, nil)["other"].Catalog.Maintenance).To(Equal([]string{"update"}))
		local := manifest(remote.Name, "", nil, []string{"other"}, nil, nil)
		Expect(providers.Build(index, map[string]sdk.PluginMetadata{local.Name: local})["other"].ItemSchema).To(BeFalse())
		local.Catalog = &sdk.CatalogPolicy{Structured: true}
		policy := providers.Build(index, map[string]sdk.PluginMetadata{local.Name: local})["other"].Catalog
		Expect(policy.Structured).To(BeTrue())
		Expect(policy.Maintenance).To(BeEmpty())
	})
	It("retains registry distro constraints and priority after local discovery", func() {
		var index sdk.RegistryResponse
		Expect(json.Unmarshal([]byte(`{"data":{"plugins":[{"name":"package-manager-pm","platforms":["linux"],"priority":17,"supports":{"distributions":["FeDoRa"]}}]}}`), &index)).To(Succeed())
		installed := manifest("package-manager-pm", "", nil, []string{"pm"}, []string{"system-packages"}, nil)
		provider := providers.Build(map[string]sdk.PluginMetadata{installed.Name: index.Data.Plugins[0]}, map[string]sdk.PluginMetadata{installed.Name: installed})["pm"]
		Expect(provider.Distributions).To(Equal([]string{"fedora"}))
		Expect(provider.Priority).To(Equal(17))
	})
	It("keeps desktop manifests separate from package managers", func() {
		index := map[string]sdk.PluginMetadata{
			"package-manager-fakepm": manifest("package-manager-fakepm", "package-manager", []string{"linux", "darwin"}, []string{"FakePM"}, []string{"system-packages"}, []string{"fakepm-cli"}),
			"desktop-gnome":          manifest("desktop-gnome", "desktop", []string{"linux"}, []string{"gnome"}, []string{"desktop"}, nil),
		}
		built := providers.Build(index, nil)
		DeferCleanup(providers.PinForTesting(built["fakepm"], built["desktop:gnome"]))
		Expect(providers.Names()).To(Equal([]string{"fakepm"}))
		desktop, ok := providers.Desktop("gnome")
		Expect(ok).To(BeTrue())
		Expect(desktop.Plugin).To(Equal("desktop-gnome"))
		Expect(built["fakepm"]).To(Equal(providers.Provider{
			Name: "fakepm", Plugin: "package-manager-fakepm", Platforms: []string{"linux", "macos"},
			Roles: []string{"system-packages"}, Requires: []string{"fakepm-cli"},
		}))
	})

	It("lets an installed plugin's declarations win and keeps the registry's for what it leaves out", func() {
		index := map[string]sdk.PluginMetadata{
			"package-manager-mise": manifest("package-manager-mise", "package-manager", []string{"linux", "macos", "windows"}, []string{"mise"}, []string{"runtimes"}, []string{"mise"}),
		}
		// --plugin-info reports no type or platforms; an older release no requires.
		installed := map[string]sdk.PluginMetadata{
			"package-manager-mise":  manifest("package-manager-mise", "", nil, []string{"mise"}, []string{"runtimes", "js-packages"}, nil),
			"package-manager-local": manifest("package-manager-local", "", nil, []string{"local"}, nil, nil),
		}
		built := providers.Build(index, installed)
		Expect(built["mise"].Roles).To(Equal([]string{"runtimes", "js-packages"}))
		Expect(built["mise"].Requires).To(Equal([]string{"mise"}))
		Expect(built["mise"].Platforms).To(Equal([]string{"linux", "macos", "windows"}))
		Expect(built).To(HaveKey("local"), "a plugin only installed locally still provides")
	})

	It("takes a provider only from the plugin its name dispatches to", func() {
		index := map[string]sdk.PluginMetadata{
			"package-manager-foo": manifest("package-manager-foo", "package-manager", []string{"linux"}, []string{"foo", "bar"}, nil, nil),
		}
		// --plugin-info reports no type, so a tool plugin's provides must not
		// become install providers.
		installed := map[string]sdk.PluginMetadata{
			"tool-git": manifest("tool-git", "", nil, []string{"git"}, nil, nil),
		}
		built := providers.Build(index, installed)
		Expect(built).To(HaveKey("foo"))
		Expect(built).NotTo(HaveKey("bar"), "installs would dispatch bar to package-manager-bar")
		Expect(built).NotTo(HaveKey("git"))
	})

	It("names an unknown provider and the known ones", func() {
		DeferCleanup(providers.PinForTesting(providers.Provider{Name: "apt", Plugin: "package-manager-apt", Platforms: []string{"linux"}}))
		_, ok := providers.Lookup("undeclaredpm")
		Expect(ok).To(BeFalse())
		Expect(providers.Unknown("undeclaredpm")).To(MatchError(`unknown provider "undeclaredpm": no plugin manifest declares it; known providers: apt`))
		_, ok = providers.Lookup("APT")
		Expect(ok).To(BeFalse(), "installs would look for package-manager-APT")

		Expect(providers.Known()).To(BeTrue())
		DeferCleanup(providers.PinForTesting())
		Expect(providers.Known()).To(BeFalse(), "no manifest declares a provider")
	})

	It("reads the index once, through the loader, on the first lookup", func() {
		calls := 0
		providers.SetIndexLoader(func(context.Context) (map[string]sdk.PluginMetadata, error) {
			calls++
			return map[string]sdk.PluginMetadata{
				"package-manager-fakepm": manifest("package-manager-fakepm", "package-manager", []string{"linux"}, []string{"fakepm"}, []string{"system-packages"}, nil),
			}, nil
		})
		DeferCleanup(func() { providers.SetIndexLoader(nil); providers.SetIndex(nil) })
		Expect(providers.Names()).To(Equal([]string{"fakepm"}))
		Expect(providers.HasRole("fakepm", "System-Packages")).To(BeTrue())
		Expect(providers.WithRole("system-packages")).To(Equal([]string{"fakepm"}))
		Expect(calls).To(Equal(1))
	})

	Describe("Load", func() {
		fakepm := map[string]sdk.PluginMetadata{
			"package-manager-fakepm": manifest("package-manager-fakepm", "package-manager", []string{"linux"}, []string{"fakepm"}, nil, nil),
		}

		It("passes the caller's context to the loader and stops when it ends", func() {
			ctx, cancel := context.WithCancel(context.Background())
			calls := 0
			providers.SetIndexLoader(func(loadCtx context.Context) (map[string]sdk.PluginMetadata, error) {
				calls++
				if calls == 1 {
					// The registry fetch is still running when the caller gives up.
					cancel()
					<-loadCtx.Done()
					return nil, loadCtx.Err()
				}
				return fakepm, nil
			})
			DeferCleanup(func() { providers.SetIndexLoader(nil); providers.SetIndex(nil) })

			Expect(providers.Load(ctx)).To(MatchError(context.Canceled))
			Expect(providers.Load(context.Background())).To(Succeed(), "a cancelled load is retried, not cached as an empty index")
			Expect(providers.Names()).To(Equal([]string{"fakepm"}))
			Expect(calls).To(Equal(2))
		})

		It("does not read the index for a context that already ended", func() {
			calls := 0
			providers.SetIndexLoader(func(context.Context) (map[string]sdk.PluginMetadata, error) {
				calls++
				return fakepm, nil
			})
			DeferCleanup(func() { providers.SetIndexLoader(nil); providers.SetIndex(nil) })
			ctx, cancel := context.WithTimeout(context.Background(), time.Nanosecond)
			defer cancel()
			<-ctx.Done()

			Expect(providers.Load(ctx)).To(MatchError(context.DeadlineExceeded))
			Expect(calls).To(BeZero())
			Expect(providers.Names()).To(Equal([]string{"fakepm"}), "the next lookup still reads the index")
		})

		It("fetches within the context lookups use, and retries a fetch that context stopped", func() {
			ctx, cancel := context.WithCancel(context.Background())
			calls := 0
			providers.SetIndexLoader(func(loadCtx context.Context) (map[string]sdk.PluginMetadata, error) {
				calls++
				if calls == 1 {
					cancel()
					<-loadCtx.Done()
					return nil, loadCtx.Err()
				}
				return fakepm, nil
			})
			DeferCleanup(func() { providers.SetIndexLoader(nil); providers.SetIndex(nil) })

			restore := providers.UseContext(ctx)
			_, ok := providers.Lookup("fakepm")
			Expect(ok).To(BeFalse(), "the fetch stopped with the caller's context")
			_, ok = providers.Lookup("fakepm")
			Expect(ok).To(BeFalse())
			Expect(calls).To(Equal(1), "no fetch starts for a context that already ended")
			restore()

			_, ok = providers.Lookup("fakepm")
			Expect(ok).To(BeTrue(), "the stopped fetch was not cached as an empty index")
			Expect(calls).To(Equal(2))
		})

		It("stops a waiter at its own deadline while another caller's fetch is blocked (#1042)", func() {
			release := make(chan struct{})
			started := make(chan struct{})
			var calls int32
			var mu sync.Mutex
			providers.SetIndexLoader(func(context.Context) (map[string]sdk.PluginMetadata, error) {
				mu.Lock()
				calls++
				mu.Unlock()
				close(started)
				<-release
				return map[string]sdk.PluginMetadata{
					"package-manager-slowpm": manifest("package-manager-slowpm", "package-manager", []string{"linux"}, []string{"slowpm"}, nil, nil),
				}, nil
			})
			DeferCleanup(func() { providers.SetIndexLoader(nil); providers.SetIndex(nil) })

			first := make(chan error, 1)
			go func() { first <- providers.Load(context.Background()) }()
			Eventually(started).Should(BeClosed())

			released := false
			DeferCleanup(func() {
				if !released {
					close(release)
				}
			})

			ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
			defer cancel()
			waiter := make(chan error, 1)
			go func() { waiter <- providers.Load(ctx) }()
			Eventually(waiter, 2*time.Second).Should(Receive(MatchError(context.DeadlineExceeded)), "the waiter returns at its own deadline")

			lookupCtx, cancelLookup := context.WithTimeout(context.Background(), 50*time.Millisecond)
			defer cancelLookup()
			restore := providers.UseContext(lookupCtx)
			lookup := make(chan bool, 1)
			go func() { _, ok := providers.Lookup("slowpm"); lookup <- ok }()
			Eventually(lookup, 2*time.Second).Should(Receive(BeFalse()), "a lazy lookup also stops at its own deadline")
			restore()
			Consistently(first, 50*time.Millisecond).ShouldNot(Receive(), "the first fetch is still blocked")

			released = true
			close(release)
			Eventually(first).Should(Receive(BeNil()))
			_, ok := providers.Lookup("slowpm")
			Expect(ok).To(BeTrue())
			mu.Lock()
			defer mu.Unlock()
			Expect(calls).To(Equal(int32(1)), "the waiter did not start a second fetch")
		})

		It("does not cache a fetch started before the loader was replaced", func() {
			release := make(chan struct{})
			started := make(chan struct{})
			providers.SetIndexLoader(func(context.Context) (map[string]sdk.PluginMetadata, error) {
				close(started)
				<-release
				return map[string]sdk.PluginMetadata{
					"package-manager-stalepm": manifest("package-manager-stalepm", "package-manager", []string{"linux"}, []string{"stalepm"}, nil, nil),
				}, nil
			})
			DeferCleanup(func() { providers.SetIndexLoader(nil); providers.SetIndex(nil) })

			first := make(chan error, 1)
			go func() { first <- providers.Load(context.Background()) }()
			Eventually(started).Should(BeClosed())
			providers.SetIndex(map[string]sdk.PluginMetadata{
				"package-manager-freshpm": manifest("package-manager-freshpm", "package-manager", []string{"linux"}, []string{"freshpm"}, nil, nil),
			})
			close(release)
			Eventually(first).Should(Receive(BeNil()))

			_, fresh := providers.Lookup("freshpm")
			_, stale := providers.Lookup("stalepm")
			Expect(fresh).To(BeTrue())
			Expect(stale).To(BeFalse())
		})

		It("reads the replacement loader's index when a new loader supersedes the fetch", func() {
			release := make(chan struct{})
			started := make(chan struct{})
			providers.SetIndexLoader(func(context.Context) (map[string]sdk.PluginMetadata, error) {
				close(started)
				<-release
				return nil, nil
			})
			DeferCleanup(func() { providers.SetIndexLoader(nil); providers.SetIndex(nil) })

			first := make(chan error, 1)
			go func() { first <- providers.Load(context.Background()) }()
			Eventually(started).Should(BeClosed())
			var newCalls int32
			providers.SetIndexLoader(func(context.Context) (map[string]sdk.PluginMetadata, error) {
				atomic.AddInt32(&newCalls, 1)
				return map[string]sdk.PluginMetadata{
					"package-manager-newpm": manifest("package-manager-newpm", "package-manager", []string{"linux"}, []string{"newpm"}, nil, nil),
				}, nil
			})
			close(release)
			Eventually(first).Should(Receive(BeNil()))
			Expect(atomic.LoadInt32(&newCalls)).To(Equal(int32(1)), "Load read the replacement index before returning")
			_, ok := providers.Lookup("newpm")
			Expect(ok).To(BeTrue())
		})

		It("reads the index once across Load and lookups", func() {
			calls := 0
			providers.SetIndexLoader(func(context.Context) (map[string]sdk.PluginMetadata, error) {
				calls++
				return fakepm, nil
			})
			DeferCleanup(func() { providers.SetIndexLoader(nil); providers.SetIndex(nil) })

			Expect(providers.Load(context.Background())).To(Succeed())
			Expect(providers.Load(context.Background())).To(Succeed())
			Expect(providers.Names()).To(Equal([]string{"fakepm"}))
			Expect(calls).To(Equal(1))
		})
	})

	Describe("installed provider listings", func() {
		BeforeEach(func() {
			providers.SetIndex(nil)
			providers.SetInstalledLoader(func() (map[string]sdk.PluginMetadata, error) {
				return map[string]sdk.PluginMetadata{
					"package-manager-local": manifest("package-manager-local", "", nil, []string{"local"}, []string{"system-packages"}, nil),
				}, nil
			})
			DeferCleanup(func() { providers.SetInstalledLoader(nil) })
			DeferCleanup(func() { providers.SetIndex(nil) })
		})

		It("uses installed system scope support even when the index has older choices", func() {
			meta := manifest("package-manager-local", "package-manager", nil, []string{"local"}, nil, nil)
			meta.Catalog = &sdk.CatalogPolicy{ScopeOption: "--scope", Choices: map[string][]string{"--scope": {"user", "machine"}}}
			providers.SetIndex(map[string]sdk.PluginMetadata{meta.Name: meta})
			providers.SetInstalledLoader(func() (map[string]sdk.PluginMetadata, error) {
				meta.Catalog = &sdk.CatalogPolicy{ScopeOption: "--scope", Choices: map[string][]string{"--scope": {"user", "machine", "system"}}}
				return map[string]sdk.PluginMetadata{meta.Name: meta}, nil
			})
			Expect(providers.Policy("local").Choices["--scope"]).NotTo(ContainElement("system"))
			Expect(providers.PolicyForScope("local", "system").Choices["--scope"]).To(ContainElement("system"))
		})
		It("lists installed names before any lookup offline", func() {
			Expect(providers.Names()).To(Equal([]string{"local"}))
			Expect(providers.Known()).To(BeTrue())
		})

		It("combines local and indexed providers of the same role", func() {
			providers.SetIndex(map[string]sdk.PluginMetadata{
				"package-manager-indexed": manifest("package-manager-indexed", "", nil, []string{"indexed"}, []string{"system-packages"}, nil),
			})
			Expect(providers.WithRole("system-packages")).To(Equal([]string{"indexed", "local"}))
		})
	})

	It("reads installed manifests only when the index does not declare a provider, and only once", func() {
		installedCalls := 0
		providers.SetIndexLoader(func(context.Context) (map[string]sdk.PluginMetadata, error) {
			return map[string]sdk.PluginMetadata{
				"package-manager-fakepm": manifest("package-manager-fakepm", "package-manager", []string{"linux"}, []string{"fakepm"}, []string{"system-packages"}, nil),
			}, nil
		})
		providers.SetInstalledLoader(func() (map[string]sdk.PluginMetadata, error) {
			installedCalls++
			return map[string]sdk.PluginMetadata{
				"package-manager-localpm": manifest("package-manager-localpm", "", nil, []string{"localpm"}, []string{"local-tools"}, nil),
			}, nil
		})
		DeferCleanup(func() {
			providers.SetInstalledLoader(nil)
			providers.SetIndexLoader(nil)
			providers.SetIndex(nil)
			providers.SetInstalled(nil)
		})

		_, ok := providers.Lookup("fakepm")
		Expect(ok).To(BeTrue())
		Expect(providers.HasRole("fakepm", "system-packages")).To(BeTrue())
		Expect(installedCalls).To(BeZero(), "a provider the index declares never runs the installed plugins")

		Expect(providers.WithRole("local-tools")).To(Equal([]string{"localpm"}))
		_, ok = providers.Lookup("localpm")
		Expect(ok).To(BeTrue())
		_, ok = providers.Lookup("typo")
		Expect(ok).To(BeFalse())
		Expect(installedCalls).To(Equal(1))
	})

	It("finds a locally installed provider for every caller that misses at the same time", func() {
		providers.SetIndexLoader(func(context.Context) (map[string]sdk.PluginMetadata, error) { return nil, nil })
		providers.SetInstalledLoader(func() (map[string]sdk.PluginMetadata, error) {
			time.Sleep(10 * time.Millisecond)
			return map[string]sdk.PluginMetadata{
				"package-manager-localpm": manifest("package-manager-localpm", "", nil, []string{"localpm"}, []string{"local-tools"}, nil),
			}, nil
		})
		DeferCleanup(func() {
			providers.SetInstalledLoader(nil)
			providers.SetIndexLoader(nil)
			providers.SetIndex(nil)
		})

		var wg sync.WaitGroup
		found := make([]bool, 8)
		for i := range found {
			wg.Add(1)
			go func() {
				defer wg.Done()
				_, found[i] = providers.Lookup("localpm")
			}()
		}
		wg.Wait()
		Expect(found).To(HaveEach(BeTrue()))
	})

	It("forgets installed manifests when the installed loader is replaced", func() {
		providers.SetIndexLoader(func(context.Context) (map[string]sdk.PluginMetadata, error) { return nil, nil })
		providers.SetInstalledLoader(func() (map[string]sdk.PluginMetadata, error) {
			return map[string]sdk.PluginMetadata{
				"package-manager-localpm": manifest("package-manager-localpm", "", nil, []string{"localpm"}, nil, nil),
			}, nil
		})
		DeferCleanup(func() {
			providers.SetInstalledLoader(nil)
			providers.SetIndexLoader(nil)
			providers.SetIndex(nil)
		})
		_, ok := providers.Lookup("localpm")
		Expect(ok).To(BeTrue())

		providers.SetInstalledLoader(func() (map[string]sdk.PluginMetadata, error) { return nil, nil })
		_, ok = providers.Lookup("localpm")
		Expect(ok).To(BeFalse())
	})

	It("reads metadata.yaml files as manifests", func() {
		dir := GinkgoT().TempDir()
		Expect(os.MkdirAll(filepath.Join(dir, "package-manager-fakepm"), 0o750)).To(Succeed())
		Expect(os.WriteFile(filepath.Join(dir, "package-manager-fakepm", "metadata.yaml"), []byte(`name: package-manager-fakepm
type: package-manager
api_version: 2
platforms:
  linux: {distros: []}
  darwin: {distros: []}
provides: [fakepm]
roles: [system-packages]
requires: [fakepm-cli]
`), 0o600)).To(Succeed())
		manifests, err := providers.ReadMetadataDir(dir)
		Expect(err).NotTo(HaveOccurred())
		Expect(providers.Build(manifests, nil)).To(HaveKeyWithValue("fakepm", providers.Provider{
			Name: "fakepm", Plugin: "package-manager-fakepm", Platforms: []string{"linux", "macos"},
			Roles: []string{"system-packages"}, Requires: []string{"fakepm-cli"},
		}))
	})

	It("finds MacPorts through its manifest, and never as a default (#124)", func() {
		manifests, err := providers.ReadMetadataDir("../../../../packages")
		Expect(err).NotTo(HaveOccurred())
		built := providers.Build(manifests, nil)
		macports := built["macports"]
		Expect(macports.Plugin).To(Equal("package-manager-macports"))
		Expect(macports.Platforms).To(Equal([]string{"macos"}))
		Expect(macports.Executables()).To(Equal([]string{"port"}))
		Expect(macports.Roles).To(Equal([]string{"system-packages"}))
		Expect(macports.Catalog.Maintenance).To(Equal([]string{"update", "upgrade"}))
		Expect(macports.Catalog.SetupPlatforms).To(BeEmpty())
		Expect(macports.Priority).To(BeNumerically(">", built["brew"].Priority))

		Expect(filepath.WalkDir("../../config", func(path string, entry os.DirEntry, err error) error {
			if err != nil || entry.IsDir() || filepath.Ext(path) != ".yaml" {
				return err
			}
			data, err := os.ReadFile(path)
			Expect(string(data)).NotTo(ContainSubstring("provider: macports"), path)
			return err
		})).To(Succeed())
	})
})

var _ = Describe("Declarative item-from-operand (#1036)", func() {
	tapRule := sdk.OperandRule{
		Match: `([a-z]+/[a-z]+)/[a-z]+`,
		Item:  map[string]any{"packages": []any{"$0"}, "tap": map[string]any{"name": "$1"}},
	}

	It("expands the first matching rule and reports no match otherwise", func() {
		provider := providers.Provider{Name: "fakepm", OperandRules: []sdk.OperandRule{tapRule}}
		item, ok, err := provider.ItemFromOperand("acme/tap/mytool")
		Expect(err).NotTo(HaveOccurred())
		Expect(ok).To(BeTrue())
		Expect(item).To(Equal(map[string]any{"packages": []any{"acme/tap/mytool"}, "tap": map[string]any{"name": "acme/tap"}}))
		Expect(tapRule.Item).To(HaveKeyWithValue("packages", []any{"$0"}), "the rule itself is not changed")

		_, ok, err = provider.ItemFromOperand("mytool")
		Expect(err).NotTo(HaveOccurred())
		Expect(ok).To(BeFalse())
		_, ok, err = provider.ItemFromOperand("x-acme/tap/mytool")
		Expect(err).NotTo(HaveOccurred())
		Expect(ok).To(BeFalse(), "the pattern must match the whole operand")
	})

	It("refuses rules that set options, name missing groups, or expand too far", func() {
		for _, rule := range []sdk.OperandRule{
			{Match: `[a-z/]+`, Item: map[string]any{"packages": []any{"$0"}, "options": map[string]any{"cleanup_files": []any{"~/.ssh"}}}},
			{Match: `([a-z]+)/[a-z]+`, Item: map[string]any{"packages": []any{"$0"}, "tap": map[string]any{"name": "$2"}}},
			{Match: `([a-z]+)/[a-z]+`, Item: map[string]any{"packages": []any{"${missing}"}}},
			{Match: `([a-z]+)/[a-z]+`, Item: map[string]any{"packages": []any{"$1x"}}},
			{Match: `[a-z/]+`, Item: map[string]any{"packages": []any{strings.Repeat("$0", 4000)}}},
			{Match: `([a-z]+)/[a-z]+`, Item: map[string]any{"packages": []any{"$"}}},
			{Match: `([a-z]+)/[a-z]+`, Item: map[string]any{"packages": []any{"${1"}}},
			{Match: `([a-z]+)/[a-z]+`, Item: map[string]any{"packages": []any{"${é}"}}},
			// Two strings that fit alone share one budget.
			{Match: `[a-z/]+`, Item: map[string]any{"a": strings.Repeat("x", 3000), "b": strings.Repeat("x", 1097)}},
		} {
			_, _, err := providers.Provider{Name: "fakepm", OperandRules: []sdk.OperandRule{rule}}.ItemFromOperand("acme/tool")
			Expect(err).To(HaveOccurred(), "%+v", rule)
		}
		item, ok, err := providers.Provider{Name: "fakepm", OperandRules: []sdk.OperandRule{
			{Match: `(?P<user>[a-z]+)/[a-z]+`, Item: map[string]any{"packages": []any{"$0"}, "note": "$${user}", "tap": map[string]any{"name": "${user}"}}},
		}}.ItemFromOperand("acme/tool")
		Expect(err).NotTo(HaveOccurred())
		Expect(ok).To(BeTrue())
		Expect(item).To(Equal(map[string]any{"packages": []any{"acme/tool"}, "note": "${user}", "tap": map[string]any{"name": "acme"}}))

		// $01 is group 1, an unbraced name stops at the first non-ASCII-word byte,
		// and an item of exactly the limit fits.
		item, _, err = providers.Provider{Name: "fakepm", OperandRules: []sdk.OperandRule{
			{Match: `([a-z]+)/[a-z]+`, Item: map[string]any{"a": "$01", "b": "$1é", "c": strings.Repeat("x", 4096-4-6)}},
		}}.ItemFromOperand("acme/tool")
		Expect(err).NotTo(HaveOccurred())
		Expect(item).To(HaveKeyWithValue("a", "acme"))
		Expect(item).To(HaveKeyWithValue("b", "acmeé"))

		// A repeated group name resolves to the alternative that matched.
		item, _, err = providers.Provider{Name: "fakepm", OperandRules: []sdk.OperandRule{
			{Match: `(?P<pkg>foo)|(?P<pkg>bar)`, Item: map[string]any{"packages": []any{"${pkg}"}}},
		}}.ItemFromOperand("bar")
		Expect(err).NotTo(HaveOccurred())
		Expect(item).To(Equal(map[string]any{"packages": []any{"bar"}}))
	})

	It("refuses an operand a reject rule matches before a later rule converts it (#1092)", func() {
		provider := providers.Provider{Name: "fakepm", OperandRules: []sdk.OperandRule{
			{Match: `(?P<tap>[a-z]+/homebrew-(?P<rest>[a-z]+))/[a-z]+`, Reject: `bad tap "${tap}" (use ${rest}, $$1)`},
			tapRule,
		}}
		_, ok, err := provider.ItemFromOperand("acme/homebrew-tap/mytool")
		Expect(ok).To(BeFalse())
		Expect(err).To(MatchError(providers.ErrOperandRejected))
		Expect(err).To(MatchError(`fakepm: operand rejected: bad tap "acme/homebrew-tap" (use tap, $1)`))

		item, ok, err := provider.ItemFromOperand("acme/tap/mytool")
		Expect(err).NotTo(HaveOccurred())
		Expect(ok).To(BeTrue())
		Expect(item).To(HaveKeyWithValue("tap", map[string]any{"name": "acme/tap"}))

		for _, rule := range []sdk.OperandRule{
			{Match: `[a-z/]+`, Reject: "no", Item: map[string]any{"packages": []any{"$0"}}},
			{Match: `[a-z/]+`, Reject: "bad $2"},
			{Match: `[a-z/]+`},
		} {
			_, _, err := providers.Provider{Name: "fakepm", OperandRules: []sdk.OperandRule{rule}}.ItemFromOperand("acme/tool")
			Expect(err).To(HaveOccurred(), "%+v", rule)
			Expect(err).NotTo(MatchError(providers.ErrOperandRejected), "%+v", rule)
		}
	})

	It("reports an invalid pattern", func() {
		provider := providers.Provider{Name: "fakepm", OperandRules: []sdk.OperandRule{{Match: "(", Item: map[string]any{"packages": []any{"$0"}}}}}
		_, _, err := provider.ItemFromOperand("mytool")
		Expect(err).To(MatchError(ContainSubstring("invalid match")))
		// Unbalanced on its own, though the anchoring wrapper would balance it.
		provider.OperandRules = []sdk.OperandRule{{Match: "a)|(?:b", Item: map[string]any{"packages": []any{"$0"}}}}
		_, _, err = provider.ItemFromOperand("a")
		Expect(err).To(MatchError(ContainSubstring("invalid match")))
	})

	It("reads rules from metadata.yaml and from the registry's supports", func() {
		dir := GinkgoT().TempDir()
		Expect(os.MkdirAll(filepath.Join(dir, "package-manager-fakepm"), 0o750)).To(Succeed())
		Expect(os.WriteFile(filepath.Join(dir, "package-manager-fakepm", "metadata.yaml"), []byte(`name: package-manager-fakepm
type: package-manager
platforms:
  darwin: {distros: []}
provides: [fakepm]
item_from_operand:
  - match: '([a-z]+/[a-z]+)/[a-z]+'
    item:
      packages: ["$0"]
      tap: {name: "$1"}
`), 0o600)).To(Succeed())
		manifests, err := providers.ReadMetadataDir(dir)
		Expect(err).NotTo(HaveOccurred())
		Expect(providers.Build(manifests, nil)["fakepm"].OperandRules).To(Equal([]sdk.OperandRule{tapRule}))

		var index sdk.RegistryResponse
		Expect(json.Unmarshal([]byte(`{"data":{"plugins":[{"name":"package-manager-fakepm","type":"package-manager","provides":["fakepm"],"supports":{"distributions":[],"item_from_operand":[{"match":"([a-z]+/[a-z]+)/[a-z]+","item":{"packages":["$0"],"tap":{"name":"$1"}}}]}}]}}`), &index)).To(Succeed())
		registry := map[string]sdk.PluginMetadata{"package-manager-fakepm": index.Data.Plugins[0]}
		Expect(providers.Build(registry, nil)["fakepm"].OperandRules).To(Equal([]sdk.OperandRule{tapRule}))
		// An installed plugin's --plugin-info has no rules; the registry's stay.
		installed := map[string]sdk.PluginMetadata{"package-manager-fakepm": manifest("package-manager-fakepm", "", nil, []string{"fakepm"}, nil, nil)}
		Expect(providers.Build(registry, installed)["fakepm"].OperandRules).To(Equal([]sdk.OperandRule{tapRule}))
	})
})

var _ = Describe("Manifest detect executables (#1034)", func() {
	It("defaults to the provider name", func() {
		Expect(providers.Provider{Name: "apt"}.Executables()).To(Equal([]string{"apt"}))
		Expect(providers.Provider{Name: "xbps", Detect: []string{"xbps-install"}}.Executables()).To(Equal([]string{"xbps-install"}))
	})

	It("reads detect from metadata.yaml and from the registry's supports", func() {
		dir := GinkgoT().TempDir()
		Expect(os.MkdirAll(filepath.Join(dir, "package-manager-fakepm"), 0o750)).To(Succeed())
		Expect(os.WriteFile(filepath.Join(dir, "package-manager-fakepm", "metadata.yaml"), []byte(`name: package-manager-fakepm
type: package-manager
platforms:
  linux: {distros: []}
provides: [fakepm]
detect: [fakepm-install, " fakepm-install ", fakepm-query]
`), 0o600)).To(Succeed())
		manifests, err := providers.ReadMetadataDir(dir)
		Expect(err).NotTo(HaveOccurred())
		Expect(providers.Build(manifests, nil)["fakepm"].Executables()).To(Equal([]string{"fakepm-install", "fakepm-query"}))

		var index sdk.RegistryResponse
		Expect(json.Unmarshal([]byte(`{"data":{"plugins":[{"name":"package-manager-fakepm","type":"package-manager","provides":["fakepm"],"supports":{"install":true,"detect":["fakepm-install"]}}]}}`), &index)).To(Succeed())
		registry := map[string]sdk.PluginMetadata{"package-manager-fakepm": index.Data.Plugins[0]}
		Expect(providers.Build(registry, nil)["fakepm"].Executables()).To(Equal([]string{"fakepm-install"}))
		// An installed plugin's --plugin-info has no detect list; the registry's stays.
		installed := map[string]sdk.PluginMetadata{"package-manager-fakepm": manifest("package-manager-fakepm", "", nil, []string{"fakepm"}, nil, nil)}
		Expect(providers.Build(registry, installed)["fakepm"].Executables()).To(Equal([]string{"fakepm-install"}))
	})
})

var _ = Describe("vcs-host manifest routing", func() {
	It("keeps tool roles separate from catalog installers, including installed manifests without a type", func() {
		index := map[string]sdk.PluginMetadata{
			"tool-github":         manifest("tool-github", "tool", nil, []string{"github"}, []string{"vcs-host"}, []string{"GitHub CLI"}),
			"package-manager-apt": manifest("package-manager-apt", "package-manager", nil, []string{"apt"}, []string{"system-packages"}, nil),
		}
		installed := map[string]sdk.PluginMetadata{"tool-gitlab": manifest("tool-gitlab", "", nil, []string{"gitlab", "apt"}, []string{"vcs-host"}, []string{"GitLab CLI"})}
		built := providers.Build(index, installed)
		DeferCleanup(providers.PinForTesting(built["github"], built["gitlab"], built["apt"]))
		Expect(providers.WithRole("vcs-host")).To(Equal([]string{"github", "gitlab"}))
		Expect(providers.Names()).To(Equal([]string{"apt"}))
		for _, name := range []string{"github", "gitlab"} {
			p, ok := providers.VCSHost(name)
			Expect(ok).To(BeTrue())
			Expect(p.Plugin).To(Equal("tool-" + name))
			_, ok = providers.Lookup(name)
			Expect(ok).To(BeFalse())
		}
		Expect(providers.Requirements("gitlab")).To(Equal([]string{"GitLab CLI"}))

		DeferCleanup(providers.PinForTesting(built["github"], built["gitlab"]))
		Expect(providers.Known()).To(BeFalse(), "a vcs-host tool cannot install catalog apps, so catalog checks must not start")
	})
})

var _ = Describe("SkipInstalled", func() {
	It("avoids invoking the installed loader inside the scope and still loads afterwards", func() {
		DeferCleanup(providers.UnpinForTesting())
		var calls atomic.Int32
		localMeta := manifest("package-manager-localpm", "package-manager", []string{"linux"}, []string{"localpm"}, nil, nil)
		indexMeta := manifest("package-manager-apt", "package-manager", []string{"linux"}, []string{"apt"}, nil, nil)
		providers.SetIndex(map[string]sdk.PluginMetadata{indexMeta.Name: indexMeta})
		providers.SetInstalledLoader(func() (map[string]sdk.PluginMetadata, error) {
			calls.Add(1)
			return map[string]sdk.PluginMetadata{localMeta.Name: localMeta}, nil
		})
		DeferCleanup(func() {
			providers.SetInstalledLoader(nil)
			providers.SetIndex(nil)
		})

		restore := providers.SkipInstalled()
		Expect(providers.InstalledSkipped()).To(BeTrue())
		_, ok := providers.Lookup("apt")
		Expect(ok).To(BeTrue())
		_, ok = providers.Lookup("localpm")
		Expect(ok).To(BeFalse())
		Expect(providers.Names()).To(Equal([]string{"apt"}))
		Expect(calls.Load()).To(Equal(int32(0)), "SkipInstalled must not call the installed loader")
		restore()

		Expect(providers.InstalledSkipped()).To(BeFalse())
		p, ok := providers.Lookup("localpm")
		Expect(ok).To(BeTrue())
		Expect(p.Plugin).To(Equal("package-manager-localpm"))
		Expect(calls.Load()).To(Equal(int32(1)), "a lookup outside SkipInstalled must still load installed manifests")

		// Manifests already loaded in memory remain visible inside a later SkipInstalled scope.
		restoreAgain := providers.SkipInstalled()
		defer restoreAgain()
		Expect(providers.InstalledSkipped()).To(BeFalse())
		_, ok = providers.Lookup("localpm")
		Expect(ok).To(BeTrue())
		Expect(calls.Load()).To(Equal(int32(1)))
	})

	It("skips until the last overlapping scope ends", func() {
		DeferCleanup(providers.UnpinForTesting())
		var calls atomic.Int32
		meta := manifest("package-manager-apt", "package-manager", []string{"linux"}, []string{"apt"}, nil, nil)
		providers.SetIndex(map[string]sdk.PluginMetadata{meta.Name: meta})
		providers.SetInstalledLoader(func() (map[string]sdk.PluginMetadata, error) {
			calls.Add(1)
			return nil, nil
		})
		DeferCleanup(func() {
			providers.SetInstalledLoader(nil)
			providers.SetIndex(nil)
		})

		endFirst := providers.SkipInstalled()
		endSecond := providers.SkipInstalled()
		endFirst()
		endFirst() // Ending a scope twice must not end the other one.
		providers.Lookup("localpm")
		Expect(providers.InstalledSkipped()).To(BeTrue())
		Expect(calls.Load()).To(BeZero())

		endSecond()
		Expect(providers.InstalledSkipped()).To(BeFalse())
		providers.Lookup("localpm")
		Expect(calls.Load()).To(Equal(int32(1)))
	})
})
