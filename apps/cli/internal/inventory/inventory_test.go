package inventory_test

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/jameswlane/devex/apps/cli/internal/installers"
	"github.com/jameswlane/devex/apps/cli/internal/inventory"
	"github.com/jameswlane/devex/apps/cli/internal/providers"
	"github.com/jameswlane/devex/apps/cli/internal/types"
	sdk "github.com/jameswlane/devex/packages/plugin-sdk"
)

type fakeRepo struct {
	apps        []string
	definitions map[string]types.CrossPlatformApp
	values      map[string]string // other keys, such as install receipts
}

func (f fakeRepo) Set(key, value string) error {
	f.values[key] = value
	return nil
}

func (f fakeRepo) ListApps() ([]types.AppConfig, error) {
	out := make([]types.AppConfig, 0, len(f.apps))
	for _, name := range f.apps {
		out = append(out, types.AppConfig{BaseConfig: types.BaseConfig{Name: name}})
	}
	return out, nil
}

func (f fakeRepo) Get(key string) (string, error) {
	if value, ok := f.values[key]; ok {
		return value, nil
	}
	if !strings.HasPrefix(key, "installed-app-definition:") {
		return "", errors.New("not found")
	}
	name := strings.TrimPrefix(key, "installed-app-definition:")
	app, ok := f.definitions[name]
	if !ok {
		return "", errors.New("not found")
	}
	data, err := json.Marshal(app)
	return string(data), err
}

func aptApp(name string, packages ...string) types.CrossPlatformApp {
	return types.CrossPlatformApp{Name: name, Install: []types.InstallOption{{
		Provider: "apt", Platforms: []string{"linux"},
		Config: map[string]any{"packages": packages},
	}}}
}

var _ = Describe("Inventory", func() {
	// The fixtures model Linux catalog entries; pin them so macOS hosts agree with CI.
	BeforeEach(func() { DeferCleanup(types.PinCatalogOSForTesting("linux")) })

	var (
		repo    fakeRepo
		options inventory.Options
		native  map[string]string // installed package -> version
	)

	BeforeEach(func() {
		native = map[string]string{"git": "1:2.43.0-1", "curl": "8.5.0-2"}
		repo = fakeRepo{apps: []string{"git", "curl-tools", "gone", "legacy"}, definitions: map[string]types.CrossPlatformApp{
			"git":        aptApp("git", "git"),
			"curl-tools": aptApp("curl-tools", "curl", "jq"),
			"gone":       aptApp("gone", "gone-pkg"),
		}, values: map[string]string{}}
		machineID := filepath.Join(GinkgoT().TempDir(), "machine-id")
		Expect(os.WriteFile(machineID, []byte("0123456789abcdef0123456789abcdef\n"), 0o600)).To(Succeed())
		options = inventory.Options{
			DevexVersion:  "1.2.3",
			MachineIDPath: machineID,
			Now:           func() time.Time { return time.Date(2026, 11, 11, 0, 0, 0, 0, time.UTC) },
			Query: func(_ context.Context, manager, pkg string) (bool, string, error) {
				if manager != "apt" {
					return false, "", inventory.ErrUnsupported
				}
				version, ok := native[pkg]
				return ok, version, nil
			},
		}
	})

	It("checks the recorded flatpak scope (#1619)", func() {
		repo.apps = []string{"Editor"}
		repo.definitions["editor"] = types.CrossPlatformApp{Name: "Editor", Install: []types.InstallOption{{
			Provider: "flatpak", Scope: "user", Config: types.ProviderConfig([]string{"org.example.Editor"}, nil),
		}}}
		options.Query = inventory.NativeQuery
		DeferCleanup(installers.SetProviderRequestRunnerForTesting(func(_ context.Context, _ string, req sdk.Request) (sdk.Response, error) {
			Expect(req.Options.Scope).To(Equal("user"))
			return sdk.Response{Results: []sdk.Result{{Item: "org.example.Editor", Status: sdk.StatusInstalled}}}, nil
		}))
		result, err := inventory.Build(context.Background(), repo, options)
		Expect(err).NotTo(HaveOccurred())
		Expect(result.Items[0].State).To(Equal("installed"))
	})

	It("reports installed versions, missing software and records without definitions", func() {
		native["jq"] = "1.7.1-3"
		result, err := inventory.Build(context.Background(), repo, options)
		Expect(err).NotTo(HaveOccurred())
		Expect(result.SchemaVersion).To(Equal("devex.inventory/v1"))
		Expect(result.Items).To(HaveLen(4))
		byName := map[string]inventory.Item{}
		for _, item := range result.Items {
			byName[item.Name] = item
		}
		Expect(byName["git"]).To(SatisfyAll(HaveField("State", "installed"), HaveField("Version", "1:2.43.0-1"), HaveField("Manager", "apt"), HaveField("ManagedBy", "devex")))
		Expect(byName["curl-tools"].Version).To(Equal("8.5.0-2, 1.7.1-3"))
		Expect(byName["gone"].State).To(Equal("missing"))
		Expect(byName["legacy"]).To(SatisfyAll(HaveField("State", "unknown"), HaveField("Definition", false)))
		Expect(result.Drift).To(ConsistOf(
			HaveField("Kind", "missing"),
			HaveField("Kind", "no_definition"),
		))
	})

	It("reports changed software: a package removed since install makes the app missing", func() {
		delete(native, "git")
		result, err := inventory.Build(context.Background(), repo, options)
		Expect(err).NotTo(HaveOccurred())
		Expect(result.Drift).To(ContainElement(SatisfyAll(HaveField("App", "git"), HaveField("Kind", "missing"))))
	})

	Context("with install receipts", func() {
		var recordOptions inventory.RecordOptions

		BeforeEach(func() {
			recordOptions = inventory.RecordOptions{Query: options.Query, Now: options.Now, MachineIDPath: options.MachineIDPath}
			Expect(inventory.Record(context.Background(), repo, repo.definitions["git"], recordOptions)).To(Succeed())
		})

		find := func(result inventory.Inventory, name string) inventory.Item {
			for _, item := range result.Items {
				if item.Name == name {
					return item
				}
			}
			Fail("no item " + name)
			return inventory.Item{}
		}

		It("records the installed identifiers, version, manager, host and owner", func() {
			var receipt inventory.Receipt
			Expect(json.Unmarshal([]byte(repo.values[inventory.ReceiptKey("git")]), &receipt)).To(Succeed())
			Expect(receipt).To(SatisfyAll(
				HaveField("Manager", "apt"), HaveField("Packages", []string{"git"}), HaveField("Version", "1:2.43.0-1"),
				HaveField("ManagedBy", "devex"), HaveField("InstalledAt", options.Now()),
			))
			result, err := inventory.Build(context.Background(), repo, options)
			Expect(err).NotTo(HaveOccurred())
			Expect(receipt.MachineID).To(Equal(result.Machine.ID))
			item := find(result, "git")
			Expect(item.RecordedVersion).To(Equal("1:2.43.0-1"))
			Expect(item.InstalledAt).To(HaveValue(Equal(options.Now())))
			Expect(result.Drift).NotTo(ContainElement(HaveField("App", "git")))
		})

		It("reports a version changed outside DevEx", func() {
			native["git"] = "1:2.45.1-1"
			result, err := inventory.Build(context.Background(), repo, options)
			Expect(err).NotTo(HaveOccurred())
			Expect(find(result, "git")).To(SatisfyAll(HaveField("Version", "1:2.45.1-1"), HaveField("RecordedVersion", "1:2.43.0-1")))
			Expect(result.Drift).To(ContainElement(SatisfyAll(HaveField("App", "git"), HaveField("Kind", "changed"), HaveField("Detail", ContainSubstring("now reports 1:2.45.1-1")))))
		})

		It("reports records copied from another machine", func() {
			other := filepath.Join(GinkgoT().TempDir(), "machine-id")
			Expect(os.WriteFile(other, []byte("fedcba9876543210fedcba9876543210\n"), 0o600)).To(Succeed())
			options.MachineIDPath = other
			result, err := inventory.Build(context.Background(), repo, options)
			Expect(err).NotTo(HaveOccurred())
			Expect(result.Drift).To(ContainElement(SatisfyAll(HaveField("App", "git"), HaveField("Kind", "host_changed"))))
		})

		It("records no version for a manager it cannot query, and reports no change", func() {
			mise := types.CrossPlatformApp{Name: "node", Install: []types.InstallOption{{Provider: "mise", Platforms: []string{"linux"}, Config: map[string]any{"tools": []any{map[string]any{"tool": "node", "version": "22"}}}}}}
			Expect(inventory.Record(context.Background(), repo, mise, recordOptions)).To(Succeed())
			Expect(repo.values[inventory.ReceiptKey("node")]).To(SatisfyAll(ContainSubstring(`"manager":"mise"`), Not(ContainSubstring(`"version"`))))
		})
	})

	Context("with unmanaged software", func() {
		BeforeEach(func() {
			native["htop"] = "3.3.0-4"
			options.Catalog = func() []types.CrossPlatformApp {
				return []types.CrossPlatformApp{
					aptApp("Git", "git"), // tracked under another case: not unmanaged
					aptApp("htop", "htop"),
					aptApp("absent", "absent-pkg"),
					{Name: "node", Install: []types.InstallOption{{Provider: "mise", Platforms: []string{"linux"}, Config: map[string]any{"tools": []any{map[string]any{"tool": "node"}}}}}},
				}
			}
		})

		It("lists only catalog software verified installed outside DevEx", func() {
			result, err := inventory.Build(context.Background(), repo, options)
			Expect(err).NotTo(HaveOccurred())
			Expect(result.Items).To(ContainElement(SatisfyAll(HaveField("Name", "htop"), HaveField("ManagedBy", "none"), HaveField("Version", "3.3.0-4"), HaveField("State", "installed"))))
			Expect(result.Items).To(HaveLen(5))
			unmanaged := []string{}
			for _, drift := range result.Drift {
				if drift.Kind == "unmanaged" {
					unmanaged = append(unmanaged, drift.App)
				}
			}
			Expect(unmanaged).To(Equal([]string{"htop"}))
		})

		It("does not look for it unless asked", func() {
			options.Catalog = nil
			result, err := inventory.Build(context.Background(), repo, options)
			Expect(err).NotTo(HaveOccurred())
			Expect(result.Items).NotTo(ContainElement(HaveField("Name", "htop")))
		})
	})

	It("checks records without a definition against the current catalog", func() {
		options.Resolve = func(name string) (types.CrossPlatformApp, bool) {
			if name == "legacy" {
				return aptApp("legacy", "git"), true
			}
			return types.CrossPlatformApp{}, false
		}
		result, err := inventory.Build(context.Background(), repo, options)
		Expect(err).NotTo(HaveOccurred())
		for _, item := range result.Items {
			if item.Name == "legacy" {
				Expect(item.State).To(Equal("installed"))
				Expect(item.Definition).To(BeFalse())
			}
		}
		Expect(result.Drift).To(ContainElement(HaveField("Detail", ContainSubstring("current catalog definition"))))
	})

	It("marks managers it cannot query as unknown, not missing", func() {
		repo.definitions["git"] = types.CrossPlatformApp{Name: "git", Install: []types.InstallOption{{Provider: "mise", Platforms: []string{"linux"}, Config: map[string]any{"tools": []any{map[string]any{"tool": "go"}}}}}}
		result, err := inventory.Build(context.Background(), repo, options)
		Expect(err).NotTo(HaveOccurred())
		Expect(result.Items[1]).To(SatisfyAll(HaveField("Name", "git"), HaveField("State", "unknown"), HaveField("Detail", ContainSubstring("not queried"))))
	})

	It("identifies the machine by a salted hash and omits the hostname by default", func() {
		result, err := inventory.Build(context.Background(), repo, options)
		Expect(err).NotTo(HaveOccurred())
		Expect(result.Machine.ID).To(HaveLen(16))
		Expect(result.Machine.ID).NotTo(ContainSubstring("0123456789abcdef"))
		Expect(result.Machine.Hostname).To(BeEmpty())
		data, err := json.Marshal(result)
		Expect(err).NotTo(HaveOccurred())
		Expect(string(data)).NotTo(ContainSubstring("0123456789abcdef0123"))

		options.IncludeHostname = true
		result, err = inventory.Build(context.Background(), repo, options)
		Expect(err).NotTo(HaveOccurred())
		Expect(result.Machine.Hostname).NotTo(BeEmpty())
	})

	It("reports an empty inventory with a stable shape", func() {
		result, err := inventory.Build(context.Background(), fakeRepo{}, options)
		Expect(err).NotTo(HaveOccurred())
		data, err := json.Marshal(result)
		Expect(err).NotTo(HaveOccurred())
		Expect(string(data)).To(ContainSubstring(`"items":[]`))
		Expect(string(data)).To(ContainSubstring(`"drift":[]`))
	})

	It("stops on cancellation", func() {
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		_, err := inventory.Build(ctx, repo, options)
		Expect(err).To(MatchError(context.Canceled))
	})

	Context("when a query is canceled", func() {
		It("fails instead of exporting when the final query is canceled", func() {
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			repo = fakeRepo{apps: []string{"git"}, definitions: map[string]types.CrossPlatformApp{"git": aptApp("git", "git")}}
			options.Query = func(ctx context.Context, _, _ string) (bool, string, error) {
				cancel()
				return false, "", ctx.Err()
			}
			_, err := inventory.Build(ctx, repo, options)
			Expect(err).To(MatchError(context.Canceled))
		})

		It("fails even when a canceled query reports the package as absent", func() {
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			repo = fakeRepo{apps: []string{"git"}, definitions: map[string]types.CrossPlatformApp{"git": aptApp("git", "git")}}
			options.Query = func(context.Context, string, string) (bool, string, error) {
				cancel()
				return false, "", nil
			}
			_, err := inventory.Build(ctx, repo, options)
			Expect(err).To(MatchError(context.Canceled))
		})
	})

	Context("with legacy install commands", func() {
		var queried []string

		build := func(app types.CrossPlatformApp) inventory.Item {
			queried = nil
			options.Query = func(_ context.Context, _, pkg string) (bool, string, error) {
				queried = append(queried, pkg)
				return true, "1.0", nil
			}
			repo = fakeRepo{apps: []string{app.Name}, definitions: map[string]types.CrossPlatformApp{app.Name: app}}
			result, err := inventory.Build(context.Background(), repo, options)
			Expect(err).NotTo(HaveOccurred())
			Expect(result.Items).To(HaveLen(1))
			return result.Items[0]
		}

		It("reports a missing manifest separately from an unsupported query", func() {
			DeferCleanup(providers.PinForTesting())
			item := build(types.CrossPlatformApp{Name: "example", Install: []types.InstallOption{{Provider: "missing", Platforms: []string{"linux"}, Config: map[string]any{"packages": []string{"tool"}}}}})
			Expect(item.Detail).To(ContainSubstring("plugin_unavailable"))
			Expect(queried).To(BeEmpty())
		})
		It("queries third-party package identifiers only when inventory is declared", func() {
			provider := providers.Provider{Name: "other", Platforms: []string{"linux"}}
			app := types.CrossPlatformApp{Name: "example", Install: []types.InstallOption{{Provider: "other", Platforms: []string{"linux"}, Config: map[string]any{"packages": []string{"tool"}}}}}
			DeferCleanup(providers.PinForTesting(provider))
			build(app)
			Expect(queried).To(BeEmpty())
			provider.CatalogKnown = true
			provider.Catalog.Inventory = true
			DeferCleanup(providers.PinForTesting(provider))
			Expect(build(app).State).To(Equal("installed"))
			Expect(queried).To(Equal([]string{"tool"}))
		})

		It("queries only the application ID of a flatpak package", func() {
			item := build(types.CrossPlatformApp{Name: "zen", Install: []types.InstallOption{{Provider: "flatpak", Platforms: []string{"linux"}, Config: map[string]any{"packages": []string{"app.zen_browser.zen"}}}}})
			Expect(queried).To(Equal([]string{"app.zen_browser.zen"}))
			Expect(item).To(SatisfyAll(HaveField("State", "installed"), HaveField("Packages", []string{"app.zen_browser.zen"})))
		})

		It("uses structured packages and never queries snap flags", func() {
			item := build(types.CrossPlatformApp{Name: "neovim", Install: []types.InstallOption{{Provider: "snap", Platforms: []string{"linux"}, Config: map[string]any{"packages": []string{"nvim"}, "options": map[string]any{"flags": []string{"--classic", "--channel=stable"}}}}}})
			Expect(queried).To(Equal([]string{"nvim"}))
			Expect(item.State).To(Equal("installed"))
		})

		It("queries all structured packages", func() {
			build(types.CrossPlatformApp{Name: "tools", Install: []types.InstallOption{{Provider: "apt", Platforms: []string{"linux"}, Config: map[string]any{"packages": []string{"git", "curl"}}}}})
			Expect(queried).To(Equal([]string{"git", "curl"}))
		})

		It("uses structured packages and never queries their options", func() {
			build(types.CrossPlatformApp{Name: "code", Install: []types.InstallOption{{Provider: "snap", Platforms: []string{"linux"}, Config: map[string]any{"packages": []string{"code"}, "options": map[string]any{"flags": []string{"--classic"}}}}}})
			Expect(queried).To(Equal([]string{"code"}))
		})

		It("reports a command it cannot read as unknown without querying fragments", func() {
			item := build(types.CrossPlatformApp{Name: "odd", Install: []types.InstallOption{{Provider: "apt", Platforms: []string{"linux"}, Config: map[string]any{"packages": []string{"git && make install"}}}}})
			Expect(queried).To(BeEmpty())
			Expect(item).To(SatisfyAll(HaveField("State", "unknown"), HaveField("Detail", ContainSubstring("cannot read package identifiers"))))
		})
	})

	Context("with deb artifacts", func() {
		var queried []string

		BeforeEach(func() {
			queried = nil
			// Everything is absent natively: a queried artifact would be missing.
			options.Query = func(_ context.Context, _, pkg string) (bool, string, error) {
				queried = append(queried, pkg)
				return false, "", nil
			}
		})

		DescribeTable("never reports a downloaded package file as missing",
			func(method, command string) {
				repo = fakeRepo{apps: []string{"artifact"}, definitions: map[string]types.CrossPlatformApp{
					"artifact": {Name: "artifact", Install: []types.InstallOption{{Provider: method, Platforms: []string{"linux"}, Config: map[string]any{"packages": []string{command}}}}},
				}}
				result, err := inventory.Build(context.Background(), repo, options)
				Expect(err).NotTo(HaveOccurred())
				Expect(queried).To(BeEmpty())
				Expect(result.Items[0]).To(SatisfyAll(HaveField("State", "unknown"), HaveField("Detail", ContainSubstring("not an installed package name"))))
				Expect(result.Drift).To(BeEmpty())
			},
			Entry("a deb URL", "deb", "https://proton.me/download/pass/linux/proton-pass_1.23.1_amd64.deb"),
			Entry("a deb file name", "deb", "ulauncher_5.15.7_all.deb"),
			Entry("a local deb installed with apt", "apt", "./tool_1.0_amd64.deb"),
		)

		It("queries the package name of a deb downloaded from url", func() {
			repo = fakeRepo{apps: []string{"fastfetch"}, definitions: map[string]types.CrossPlatformApp{
				"fastfetch": {Name: "fastfetch", Install: []types.InstallOption{{
					Provider: "deb", Platforms: []string{"linux"},
					Config: map[string]any{"packages": []string{"fastfetch"}, "url": "https://example.invalid/fastfetch.deb"},
				}}},
			}}
			result, err := inventory.Build(context.Background(), repo, options)
			Expect(err).NotTo(HaveOccurred())
			Expect(queried).To(Equal([]string{"fastfetch"}))
			Expect(result.Items[0].State).To(Equal("missing"))
		})
	})
})

var _ = Describe("NativeQuery", func() {
	It("queries a third-party provider and distinguishes absent, installed and unknown", func() {
		DeferCleanup(types.PinCatalogOSForTesting("linux"))
		DeferCleanup(providers.PinForTesting(providers.Provider{Name: "other", CatalogKnown: true, Catalog: sdk.CatalogPolicy{Inventory: true}}))
		result := sdk.Result{Item: "pkg", Status: sdk.StatusInstalled, Version: "3.1"}
		DeferCleanup(installers.SetProviderRequestRunnerForTesting(func(_ context.Context, name string, req sdk.Request) (sdk.Response, error) {
			Expect(name).To(Equal("other"))
			Expect(req.Command).To(Equal(sdk.CommandIsInstalled))
			return sdk.Response{Results: []sdk.Result{result}}, nil
		}))
		ctx := context.Background()
		present, version, err := inventory.NativeQuery(ctx, "other", "pkg")
		Expect(err).NotTo(HaveOccurred())
		Expect(present).To(BeTrue())
		Expect(version).To(Equal("3.1"))
		result.Status = sdk.StatusNotInstalled
		present, _, err = inventory.NativeQuery(ctx, "other", "pkg")
		Expect(err).NotTo(HaveOccurred())
		Expect(present).To(BeFalse())
		result.Item = "unrelated"
		_, _, err = inventory.NativeQuery(ctx, "other", "pkg")
		Expect(err).To(HaveOccurred())
		_, _, err = inventory.NativeQuery(ctx, "other", "-bad")
		Expect(err).To(HaveOccurred())
		canceled, cancel := context.WithCancel(ctx)
		cancel()
		_, _, err = inventory.NativeQuery(canceled, "other", "pkg")
		Expect(err).To(MatchError(context.Canceled))
	})
})
