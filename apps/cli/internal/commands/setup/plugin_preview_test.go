package setup

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/jameswlane/devex/apps/cli/internal/bootstrap"
	"github.com/jameswlane/devex/apps/cli/internal/commands/installpreview"
	"github.com/jameswlane/devex/apps/cli/internal/pluginschema"
	"github.com/jameswlane/devex/apps/cli/internal/testhelper"
	"github.com/jameswlane/devex/apps/cli/internal/types"
	sdk "github.com/jameswlane/devex/packages/plugin-sdk"
	"github.com/spf13/viper"
)

type previewSchemaSource struct{}

func describeStudioItem(name string, req sdk.Request) (sdk.Description, error) {
	Expect(name).To(Equal("package-manager-winget"))
	Expect(req.Options.Scope).To(Equal("system"))
	Expect(req.Items[0]).To(MatchJSON(`{"id":"IDE","packages":["Microsoft.VisualStudio.Community"],"visual_studio":{"components":["android"]}}`))
	return sdk.Description{Notes: []string{"setup.exe modify --add android", "A restart may be needed."}}, nil
}

func (previewSchemaSource) InstalledPlugins(context.Context) map[string]sdk.PluginMetadata {
	return map[string]sdk.PluginMetadata{"tool-demo": {PluginInfo: sdk.PluginInfo{Name: "tool-demo", Version: "1.0.0"}}}
}

func (previewSchemaSource) RunInstalledPlugin(context.Context, string, sdk.Request, sdk.PluginRunOptions) (sdk.Response, error) {
	schema := json.RawMessage(`{"properties":{"settings":{"type":"object","properties":{"token":{"type":"string","x-devex-secret":true}}}}}`)
	return sdk.Response{Results: []sdk.Result{{Item: "schema", Data: schema}}}, nil
}

var _ = Describe("Plugin step previews on the Confirmation screen", func() {
	var (
		model   *SetupModel
		calls   []pluginStep
		ensured []pluginStep
		reply   func(pluginStep) (sdk.Description, error)
	)

	step := pluginStep{plugin: "package-manager-docker", command: "ensure-installed"}
	dockerItem := func() planItem {
		s := step
		return planItem{app: types.CrossPlatformApp{Name: "docker"}, group: planDependency, reason: "databases: PostgreSQL", pluginStep: &s}
	}
	dockerDescription := sdk.Description{
		SchemaVersion: sdk.DescriptionSchemaVersion,
		Plugin:        "package-manager-docker",
		Command:       "ensure-installed",
		Actions: []sdk.PlannedAction{
			{Kind: sdk.ActionRepository, Target: "https://download.docker.com/linux/ubuntu noble stable", Scope: sdk.ScopeSystem},
			{Kind: sdk.ActionPackage, Target: "docker-ce", Scope: sdk.ScopeSystem},
			{Kind: sdk.ActionService, Target: "docker", Scope: sdk.ScopeSystem, Detail: "enable and start"},
			{Kind: sdk.ActionGroup, Target: "docker", Scope: sdk.ScopeSystem, Detail: "add you to the group"},
			{Kind: sdk.ActionFile, Target: "/home/dev/.bashrc", Scope: sdk.ScopeUser, Detail: "append activation"},
		},
		Downloads: []sdk.PlannedDownload{{
			URL:          "https://download.docker.com/linux/ubuntu/gpg",
			Verification: sdk.ArtifactVerification{Policy: "required", SHA256: "1500c1f5"},
		}},
		Notes: []string{"Log out and back in for the docker group"},
	}

	defaultDescribePluginStep := describePluginStep

	BeforeEach(func() {
		calls = nil
		reply = func(pluginStep) (sdk.Description, error) { return dockerDescription, nil }
		original := describePluginStep
		describePluginStep = func(_ context.Context, _ *bootstrap.PluginBootstrap, s pluginStep) (sdk.Description, error) {
			calls = append(calls, s)
			return reply(s)
		}
		DeferCleanup(func() { describePluginStep = original })
		originalEnsure := ensurePreviewPlugin
		ensured = nil
		ensurePreviewPlugin = func(_ context.Context, _ *bootstrap.PluginBootstrap, s pluginStep) error {
			ensured = append(ensured, s)
			return nil
		}
		DeferCleanup(func() { ensurePreviewPlugin = originalEnsure })
		model = &SetupModel{}
	})

	It("keeps legacy winget fields in the ordinary setup plan", func() {
		DeferCleanup(types.PinCatalogOSForTesting("windows"))
		cfg := types.ProviderConfig([]string{"Git.Git", "jqlang.jq"}, map[string]any{"flags": []string{"--scope=user"}})
		cfg["scope"] = "user"
		cfg["query"] = "git"
		app := types.CrossPlatformApp{Name: "Tools", Install: []types.InstallOption{{Provider: "winget", Config: cfg}}}
		lines := model.planItemDetails(planItem{app: app})
		Expect(lines).To(ContainElement(And(ContainSubstring("Git.Git"), ContainSubstring("jqlang.jq"), ContainSubstring("--scope=user"))))
	})
	It("shows the Visual Studio modification in setup and preserves offline mode", func() {
		previous := viper.Get("offline")
		viper.Set("offline", true)
		DeferCleanup(func() { viper.Set("offline", previous) })
		DeferCleanup(types.PinCatalogOSForTesting("windows"))
		opt := types.InstallOption{Provider: "winget", Scope: "system", Config: map[string]any{"packages": []string{"Microsoft.VisualStudio.Community"}, "visual_studio": map[string]any{"components": []string{"android"}}}}
		app := types.CrossPlatformApp{Name: "IDE", Install: []types.InstallOption{opt}}
		item := planItem{app: app}
		Expect(model.planItemDetails(item)).To(ContainElement(ContainSubstring("android")))
		plugins := testhelper.NewWingetSource(GinkgoT().TempDir(), true)
		plugins.Describe = func(name string, req sdk.Request) (sdk.Description, error) {
			Expect(req.Options.Offline).To(BeTrue())
			return describeStudioItem(name, req)
		}
		model.selections.pluginPreviews = map[string]pluginPreview{wingetPreviewKey(app): previewWinget(context.Background(), plugins, app)}
		Expect(model.planItemDetails(item)).To(ContainElement(ContainSubstring("setup.exe modify --add android")))
		model.selections.pluginPreviews[wingetPreviewKey(app)] = previewWinget(context.Background(), testhelper.NewWingetSource(GinkgoT().TempDir(), false), app)
		Expect(model.planItemDetails(item)).To(ContainElement(ContainSubstring("devex plugin update package-manager-winget")))
		plugins.Describe = func(string, sdk.Request) (sdk.Description, error) {
			return sdk.Description{}, errors.New("vswhere failed")
		}
		model.selections.pluginPreviews[wingetPreviewKey(app)] = previewWinget(context.Background(), plugins, app)
		Expect(model.planItemDetails(item)).To(ContainElement(ContainSubstring("vswhere failed")))
	})

	It("says why a vendor's installer needs an administrator", func() {
		original := describeStated
		DeferCleanup(func() { describeStated = original })
		ensurePreviewPlugin = func(context.Context, *bootstrap.PluginBootstrap, pluginStep) error { return nil }
		DeferCleanup(types.PinCatalogOSForTesting("macos"))
		app := types.CrossPlatformApp{Name: "Docker", Install: []types.InstallOption{{Provider: types.InstallMethodVendor, Scope: "user", Config: map[string]any{"url": "https://vendor.test/Docker.dmg", "publisher": "9BNSXJN65R"}}}}
		item := planItem{app: app}
		describeStated = func(_ context.Context, _ *bootstrap.PluginBootstrap, _ string, req sdk.Request) (sdk.Description, error) {
			Expect(req.Options.Scope).To(Equal("user"))
			return sdk.Description{Notes: []string{"Docker needs administrator rights: you can't write to /Applications."}}, nil
		}
		model.selections.pluginPreviews = computePluginPreviews(context.Background(), &bootstrap.PluginBootstrap{}, "", []planItem{item}, nil, nil)
		Expect(model.planItemDetails(item)).To(ContainElement(ContainSubstring("you can't write to /Applications")))
		describeStated = func(context.Context, *bootstrap.PluginBootstrap, string, sdk.Request) (sdk.Description, error) {
			return sdk.Description{}, errors.New("no answer")
		}
		model.selections.pluginPreviews = computePluginPreviews(context.Background(), &bootstrap.PluginBootstrap{}, "", []planItem{item}, nil, nil)
		Expect(model.planItemDetails(item)).To(ContainElement(ContainSubstring("couldn't check whether this needs administrator rights: no answer")))
	})

	It("says in words which Windows features change", func() {
		original := describeStated
		DeferCleanup(func() { describeStated = original })
		ensurePreviewPlugin = func(context.Context, *bootstrap.PluginBootstrap, pluginStep) error { return nil }
		DeferCleanup(types.PinCatalogOSForTesting("windows"))
		app := types.CrossPlatformApp{Name: "WSL", Description: "Installs no distribution.", Install: []types.InstallOption{{Provider: types.InstallMethodWindowsFeature, Config: map[string]any{"wsl": true}}}}
		item := planItem{app: app}
		Expect(model.planItemDetails(item)).To(Equal([]string{"      Installs no distribution."}))
		describeStated = func(_ context.Context, _ *bootstrap.PluginBootstrap, plugin string, _ sdk.Request) (sdk.Description, error) {
			Expect(plugin).To(Equal("package-manager-windows-feature"))
			return sdk.Description{
				Actions: []sdk.PlannedAction{{Target: "VirtualMachinePlatform", Detail: "turn on this Windows feature"}},
				Notes:   []string{"This needs administrator rights."},
			}, nil
		}
		model.selections.pluginPreviews = computePluginPreviews(context.Background(), &bootstrap.PluginBootstrap{}, "", []planItem{item}, nil, nil)
		Expect(model.planItemDetails(item)).To(Equal([]string{
			"      VirtualMachinePlatform: turn on this Windows feature", "      Note: This needs administrator rights."}))
	})

	It("blocks malformed plugin commands at setup preflight", func() {
		app := types.CrossPlatformApp{Name: "broken-tool", Install: []types.InstallOption{{
			Provider: "plugin", Config: types.ProviderConfig(nil, map[string]any{"command": `tool-demo install "unfinished`}),
		}}}
		item := model.withPluginStep(planItem{app: app})
		Expect(joinPlanChannelErrors([]planItem{item})).To(MatchError(And(ContainSubstring(app.Name), ContainSubstring("unclosed quote"))))
	})

	DescribeTable("keeps quoted plugin secrets out of previews", func(available bool) {
		s := pluginStep{plugin: "tool-demo", command: "install", args: []string{"--token=first second", "--label=two words"}}
		ctx := context.Background()
		shown := displayCommandWith(ctx, model.pluginBootstrap, s)
		if available {
			store := pluginschema.NewStore(GinkgoT().TempDir(), previewSchemaSource{})
			_, err := store.Load(ctx, s.plugin)
			Expect(err).NotTo(HaveOccurred())
			shown = pluginschema.NewChecker(store).RedactKnownSecrets(ctx, s.commandLine())
		}
		Expect(shown).To(Equal("tool-demo install --token=[redacted] '--label=two words'"))
	}, Entry("schema available", true), Entry("schema unavailable", false))

	It("installs or updates the step's plugin before previewing it, except in a dry run", func() {
		item := dockerItem()
		item.pluginStep.minVersion = "0.1.9"
		model.refreshPluginPreviews(context.Background(), []planItem{item})
		Expect(ensured).To(Equal([]pluginStep{*item.pluginStep}))
		Expect(calls).To(HaveLen(1))

		ensured = nil
		ensurePreviewPlugin = func(context.Context, *bootstrap.PluginBootstrap, pluginStep) error {
			return errors.New("plugin package-manager-docker 0.1.8 is older than the required 0.1.9")
		}
		calls = nil
		model.refreshPluginPreviews(context.Background(), []planItem{item})
		Expect(calls).To(BeEmpty())
		Expect(model.planItemDetails(item)).To(Equal([]string{
			"      plugin: Run package-manager-docker ensure-installed — not previewed (the plugin could not be installed or updated: plugin package-manager-docker 0.1.8 is older than the required 0.1.9)",
		}))

		ensurePreviewPlugin = func(_ context.Context, _ *bootstrap.PluginBootstrap, s pluginStep) error {
			ensured = append(ensured, s)
			return nil
		}
		ensured = nil
		viper.Set("dry-run", true)
		DeferCleanup(viper.Set, "dry-run", false)
		model.refreshPluginPreviews(context.Background(), []planItem{item})
		Expect(ensured).To(BeEmpty())
	})

	It("lists every change the plugin describes, with downloads, scope and notes", func() {
		model.refreshPluginPreviews(context.Background(), []planItem{dockerItem()})

		Expect(model.planItemDetails(dockerItem())).To(Equal([]string{
			"      plugin: package-manager-docker ensure-installed",
			"      Download: https://download.docker.com/linux/ubuntu/gpg (verified by sha256 1500c1f5)",
			"      Repository: https://download.docker.com/linux/ubuntu noble stable (system, needs sudo)",
			"      Package: docker-ce (system, needs sudo)",
			"      Service: docker — enable and start (system, needs sudo)",
			"      Group: docker — add you to the group (system, needs sudo)",
			"      File: /home/dev/.bashrc — append activation (user)",
			"      Note: Log out and back in for the docker group",
		}))
	})

	It("shows signature verification the way catalog entries carry it", func() {
		Expect(describeVerification(sdk.PlannedDownload{Verification: sdk.MiseInstallVerification()})).To(Equal("verified by signature from key " + sdk.MiseReleaseKeyFingerprint))
		Expect(describeVerification(sdk.PlannedDownload{Verification: sdk.ArtifactVerification{ChecksumURL: "https://me:secret@vendor.test/SHA256SUMS?token=secret"}})).To(Equal("verified by checksum file https://vendor.test/SHA256SUMS"))
		Expect(describeVerification(sdk.PlannedDownload{Detail: "must have a trusted RPM signature", Verification: sdk.ArtifactVerification{SHA256: "abc"}})).To(Equal("verified by sha256 abc, must have a trusted RPM signature"))
		Expect(describeVerification(sdk.PlannedDownload{})).To(Equal("not verified"))
		Expect(describeVerification(sdk.PlannedDownload{Detail: "pinned to commit 6010fb6"})).To(Equal("pinned to commit 6010fb6"))
	})

	It("says when the plugin would change nothing", func() {
		reply = func(pluginStep) (sdk.Description, error) {
			return sdk.Description{SchemaVersion: 1, Plugin: step.plugin, Command: step.command, AlreadySatisfied: true}, nil
		}
		model.refreshPluginPreviews(context.Background(), []planItem{dockerItem()})
		Expect(model.planItemDetails(dockerItem())).To(Equal([]string{"      plugin: package-manager-docker ensure-installed — nothing to change"}))
	})

	expire := func() {
		original := installpreview.WithTimeout
		DeferCleanup(func() { installpreview.WithTimeout = original })
		installpreview.WithTimeout = func(ctx context.Context, _ time.Duration) (context.Context, context.CancelFunc) {
			return context.WithTimeout(ctx, 0)
		}
	}
	It("reuses a partial module preview without a second lookup (#1791)", func() {
		item := dockerItem()
		prior := pluginPreview{description: &sdk.Description{Partial: true}}
		model.refreshWithPreviews(context.Background(), []planItem{item}, map[string]pluginPreview{item.app.Name: prior})
		Expect(calls).To(BeEmpty())
		Expect(model.selections.pluginPreviews[item.pluginStep.key()].description).To(Equal(prior.description))
	})

	It("keeps a real error at the deadline (#1791)", func() {
		expire()
		reply = func(pluginStep) (sdk.Description, error) { return sdk.Description{}, errPluginsNotReady }
		Expect(describePluginStepWith(context.Background(), nil, "", step).notReady).To(BeTrue())
	})
	It("hides every flag value of a step whose preview was stopped (#1791)", func() {
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		licensed := pluginStep{plugin: "tool-shell", command: "setup", args: []string{"--license=abc-123"}}
		preview := previewPluginStepWith(ctx, nil, "", licensed)
		shown := strings.Join(renderPluginPreview(licensed, preview), "\n")
		Expect(shown).To(ContainSubstring("--license="))
		Expect(shown).NotTo(ContainSubstring("abc-123"))
	})
	It("stops on an expired parent (#1791)", func() {
		ctx, cancel := context.WithTimeout(context.Background(), 0)
		defer cancel()
		calls = nil
		preview := describePluginStepWith(ctx, nil, "", step)
		Expect(calls).To(BeEmpty())
		Expect(preview.reason).To(ContainSubstring(context.DeadlineExceeded.Error()))
	})

	DescribeTable("falls back to one line marked as not previewed",
		func(err error, reason string) {
			if errors.Is(err, context.DeadlineExceeded) {
				expire()
			}
			reply = func(pluginStep) (sdk.Description, error) { return sdk.Description{}, err }
			model.refreshPluginPreviews(context.Background(), []planItem{dockerItem()})
			Expect(model.planItemDetails(dockerItem())).To(Equal([]string{
				"      plugin: Run package-manager-docker ensure-installed — not previewed (" + reason + ")",
			}))
		},
		Entry("plugin without describe support", sdk.ErrDescribeUnsupported, "the plugin can't preview this step"),
		Entry("plugins not bootstrapped yet", errPluginsNotReady, "plugins are not installed yet"),
		Entry("slow plugin", context.DeadlineExceeded, "the plugin did not answer within 10s. Try again"),
		Entry("broken plugin", errors.New("invalid description JSON"), "the preview failed: invalid description JSON"),
	)

	It("allows time for a partial PowerShell module preview (#1791)", func() {
		expire()
		reply = func(pluginStep) (sdk.Description, error) { return sdk.Description{}, context.DeadlineExceeded }
		preview := describePluginStepWith(context.Background(), nil, "", pluginStep{plugin: "tool-shell", command: "powershell-modules"})
		Expect(preview.reason).To(Equal("the plugin did not answer within 30s. Try again"))
		Expect(preview.failed).To(BeFalse())
	})

	It("keeps plugin text and failure reasons on one safe line", func() {
		reply = func(pluginStep) (sdk.Description, error) {
			return sdk.Description{}, errors.New("describe failed: exit status 1: Error: boom\nsecond line\n")
		}
		model.refreshPluginPreviews(context.Background(), []planItem{dockerItem()})
		Expect(model.planItemDetails(dockerItem())).To(Equal([]string{
			"      plugin: Run package-manager-docker ensure-installed — not previewed (the preview failed: describe failed: exit status 1: Error: boom)",
		}))

		reply = func(pluginStep) (sdk.Description, error) {
			return sdk.Description{SchemaVersion: 1, Plugin: step.plugin, Command: step.command,
				Actions: []sdk.PlannedAction{{Kind: sdk.ActionFile, Target: "/tmp/x\x1b[2J\nfake", Scope: sdk.ScopeUser}},
				Notes:   []string{"log out\rnow"}}, nil
		}
		model.refreshPluginPreviews(context.Background(), []planItem{dockerItem()})
		Expect(model.planItemDetails(dockerItem())).To(Equal([]string{
			"      plugin: package-manager-docker ensure-installed",
			"      File: /tmp/x [2J fake (user)",
			"      Note: log out now",
		}))
	})

	It("marks a step as not previewed when plugins are not bootstrapped", func() {
		describePluginStep = defaultDescribePluginStep
		model.refreshPluginPreviews(context.Background(), []planItem{dockerItem()})
		Expect(model.planItemDetails(dockerItem())[0]).To(ContainSubstring("not previewed (plugins are not installed yet)"))
	})

	It("describes each step once and skips steps that will not run", func() {
		installed := dockerItem()
		installed.app.Name = "mise"
		installed.pluginStep = &pluginStep{plugin: "package-manager-mise", command: "ensure-installed"}
		blocked := dockerItem()
		blocked.app.Name = "other"
		blocked.pluginStep = &pluginStep{plugin: "other", command: "ensure-installed"}
		blocked.channelErr = errors.New("bad channel")
		model.selections.alreadyInstalled = map[string]bool{"mise": true}

		model.refreshPluginPreviews(context.Background(), []planItem{dockerItem(), dockerItem(), installed, blocked})
		Expect(calls).To(Equal([]pluginStep{step}))
	})

	It("shows the plugin's description instead of the catalog install method", func() {
		item := dockerItem()
		model.refreshPluginPreviews(context.Background(), []planItem{item})
		item.app.Install = []types.InstallOption{{Provider: "apt", Platforms: []string{"linux"}, Config: map[string]any{"packages": []string{"docker.io"}}}}
		details := model.planItemDetails(item)
		Expect(details).NotTo(ContainElement(ContainSubstring("apt: docker.io")))
		Expect(details).To(ContainElement("      Package: docker-ce (system, needs sudo)"))
	})

	It("hides likely secrets in the plan when no bootstrap is available while keeping execution values intact", func() {
		secretStep := pluginStep{
			plugin:  "package-manager-docker",
			command: "ensure-installed",
			args:    []string{"--add-user", "--env=TOKEN=s3cr3t"},
		}
		item := planItem{
			app:        types.CrossPlatformApp{Name: "docker"},
			group:      planDependency,
			reason:     "databases: PostgreSQL",
			pluginStep: &secretStep,
		}

		model.refreshPluginPreviews(context.Background(), []planItem{item})
		details := model.planItemDetails(item)
		Expect(details[0]).To(ContainSubstring("--env=[redacted]"))
		Expect(details[0]).To(ContainSubstring("--add-user"))
		Expect(details[0]).NotTo(ContainSubstring("s3cr3t"))
		Expect(calls).To(Equal([]pluginStep{secretStep}))
	})

	It("hides likely secrets for a plugin step that was never previewed", func() {
		secretStep := pluginStep{
			plugin:  "package-manager-docker",
			command: "ensure-installed",
			args:    []string{"--add-user", "--env=TOKEN=s3cr3t"},
		}
		item := planItem{
			app:        types.CrossPlatformApp{Name: "docker"},
			group:      planDependency,
			reason:     "databases: PostgreSQL",
			pluginStep: &secretStep,
		}

		details := model.planItemDetails(item)
		Expect(details[0]).To(ContainSubstring("--env=[redacted]"))
		Expect(details[0]).To(ContainSubstring("--add-user"))
		Expect(details[0]).NotTo(ContainSubstring("s3cr3t"))
	})
})
