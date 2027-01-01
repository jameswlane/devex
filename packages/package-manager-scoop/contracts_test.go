package main_test

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
	"runtime"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	main "github.com/jameswlane/devex/packages/package-manager-scoop"
	sdk "github.com/jameswlane/devex/packages/plugin-sdk"
	"github.com/jameswlane/devex/packages/plugin-sdk/sdktest"
)

type fakeCall struct {
	Args              []string `json:"args"`
	GitTerminalPrompt string   `json:"git_terminal_prompt"`
	GCMInteractive    string   `json:"gcm_interactive"`
}

type fakeScript struct {
	Args     []string `json:"args"`
	ExitCode int      `json:"exit_code"`
	Stdout   string   `json:"stdout,omitempty"`
	Stderr   string   `json:"stderr,omitempty"`
	Once     bool     `json:"once,omitempty"`
}

func scoopReq(command string, settings any, items ...main.ScoopItem) sdk.Request {
	b := sdktest.NewRequest(command)
	if settings != nil {
		b.Settings(settings)
	}
	for _, item := range items {
		b.Item(item)
	}
	return b.Build()
}

func scoopItems(refs ...string) []main.ScoopItem {
	out := make([]main.ScoopItem, 0, len(refs))
	for _, ref := range refs {
		out = append(out, main.ScoopItem{PackagesItem: sdk.PackagesItem{ID: ref, Packages: []string{ref}}})
	}
	return out
}

func exportJSON(buckets []map[string]any, apps []map[string]any) string {
	data, err := json.Marshal(map[string]any{
		"buckets": buckets,
		"apps":    apps,
	})
	Expect(err).NotTo(HaveOccurred())
	return string(data) + "\n"
}

var _ = Describe("Scoop plugin contracts", Ordered, func() {
	var (
		fakeBinDir string
		stateDir   string
		elevated   bool
		plugin     *main.ScoopPlugin
	)

	BeforeAll(func() {
		root, err := os.MkdirTemp("", "devex-scoop-contracts-*")
		Expect(err).NotTo(HaveOccurred())
		DeferCleanup(func() { _ = os.RemoveAll(root) })

		fakeBinDir = filepath.Join(root, "bin")
		Expect(os.MkdirAll(fakeBinDir, 0o700)).To(Succeed())

		exeName := "scoop"
		if runtime.GOOS == "windows" {
			exeName = "scoop.exe"
		}
		fakeExe := filepath.Join(fakeBinDir, exeName)
		build := exec.Command("go", "build", "-o", fakeExe, "./testdata/fakescoop")
		out, err := build.CombinedOutput()
		Expect(err).NotTo(HaveOccurred(), "build fakescoop: %s", string(out))
	})

	BeforeEach(func() {
		elevated = false
		stateDir = GinkgoT().TempDir()

		GinkgoT().Setenv("PATH", fakeBinDir)
		GinkgoT().Setenv("DEVEX_FAKE_SCOOP_DIR", stateDir)
		GinkgoT().Setenv(sdk.UnattendedEnv, "")
		GinkgoT().Setenv("CI", "")

		origResolver := sdk.NewPrivilegeResolver
		origAdapter := sdk.DefaultPrivilegeAdapter
		DeferCleanup(func() {
			sdk.NewPrivilegeResolver = origResolver
			sdk.DefaultPrivilegeAdapter = origAdapter
		})

		sdk.NewPrivilegeResolver = func() sdk.PrivilegeResolver {
			return sdk.PrivilegeResolver{
				Elevated:    elevated,
				CurrentUser: user.Current,
				LookupUser:  user.Lookup,
				Getenv:      os.Getenv,
			}
		}
		sdk.DefaultPrivilegeAdapter = sdk.NewWindowsPrivilegeAdapter(func() (bool, error) {
			return elevated, nil
		})

		plugin = main.NewScoopPlugin()
	})

	addScript := func(entry fakeScript) {
		GinkgoHelper()
		root, err := os.OpenRoot(stateDir)
		Expect(err).NotTo(HaveOccurred())
		defer func() { _ = root.Close() }()
		current := make([]fakeScript, 0, 1)
		if raw, err := root.ReadFile("script.json"); err == nil {
			Expect(json.Unmarshal(raw, &current)).To(Succeed())
		}
		current = append(current, entry)
		data, err := json.Marshal(current)
		Expect(err).NotTo(HaveOccurred())
		Expect(root.WriteFile("script.json", data, 0o600)).To(Succeed())
	}

	readCalls := func() []fakeCall {
		GinkgoHelper()
		data, err := fs.ReadFile(os.DirFS(stateDir), "calls.jsonl")
		if os.IsNotExist(err) {
			return nil
		}
		Expect(err).NotTo(HaveOccurred())
		var recorded []fakeCall
		scanner := bufio.NewScanner(bytes.NewReader(data))
		for scanner.Scan() {
			var rec fakeCall
			Expect(json.Unmarshal(scanner.Bytes(), &rec)).To(Succeed())
			recorded = append(recorded, rec)
		}
		Expect(scanner.Err()).NotTo(HaveOccurred())
		return recorded
	}

	callArgs := func() [][]string {
		calls := readCalls()
		out := make([][]string, 0, len(calls))
		for _, c := range calls {
			out = append(out, c.Args)
		}
		return out
	}

	Describe("manifest and privilege contract", func() {
		It("advertises user scope on every command with no ScopePrivileges", func() {
			info := plugin.Info()
			Expect(info.APIVersion).To(Equal(sdk.APIVersion))
			Expect(info.Name).To(Equal("package-manager-scoop"))
			Expect(info.Provides).To(Equal([]string{"scoop"}))
			Expect(info.Roles).To(Equal([]string{"system-packages"}))
			Expect(info.Schemas).To(Equal([]string{"item", "settings"}))
			Expect(info.SupportsDescribe).To(BeTrue())
			Expect(sdktest.CommandNames(info)).To(ConsistOf(
				sdk.CommandEnsureInstalled,
				sdk.CommandInstall,
				sdk.CommandUninstall,
				sdk.CommandIsInstalled,
				"update",
				sdk.CommandUpgrade,
				"search",
				sdk.CommandList,
			))
			for _, cmd := range info.Commands {
				Expect(cmd.Privilege).NotTo(BeNil(), cmd.Name)
				Expect(cmd.Privilege.Scope).To(Equal(sdk.ScopeUser), cmd.Name)
				Expect(cmd.ScopePrivileges).To(BeEmpty(), cmd.Name)
				req := scoopReq(cmd.Name, nil, scoopItems("jq")...)
				req.Options.Scope = "system"
				Expect(sdk.PluginOperationPrivilege(info, req).Scope).To(Equal(sdk.ScopeUser), cmd.Name)
			}
		})
	})

	Describe("scope, options, elevation, and missing Scoop", func() {
		DescribeTable("refuses system/machine/global scope and unsupported options before running Scoop",
			func(req sdk.Request, wantErr string) {
				_, err := plugin.ExecuteRequest(context.Background(), req, nil)
				Expect(err).To(MatchError(ContainSubstring(wantErr)))
				Expect(readCalls()).To(BeEmpty())
			},
			Entry("request option system", func() sdk.Request {
				r := scoopReq(sdk.CommandInstall, nil, scoopItems("jq")...)
				r.Options.Scope = "system"
				return r
			}(), "administrator terminal"),
			Entry("request option machine", func() sdk.Request {
				r := scoopReq(sdk.CommandInstall, nil, scoopItems("jq")...)
				r.Options.Scope = "machine"
				return r
			}(), "changes every user's apps"),
			Entry("request option global", func() sdk.Request {
				r := scoopReq(sdk.CommandInstall, nil, scoopItems("jq")...)
				r.Options.Scope = "global"
				return r
			}(), "only as the current user"),
			Entry("settings scope system", scoopReq(sdk.CommandInstall, main.ScoopSettings{Scope: "system"}, scoopItems("jq")...), "administrator terminal"),
			Entry("raw settings global flag", func() sdk.Request {
				r := scoopReq(sdk.CommandInstall, map[string]any{"global": true}, scoopItems("jq")...)
				r.Options.StrictSettings = true
				return r
			}(), "only as the current user"),
			Entry("item scope machine", scoopReq(sdk.CommandInstall, nil, main.ScoopItem{
				PackagesItem: sdk.PackagesItem{ID: "jq", Packages: []string{"jq"}},
				Scope:        "machine",
			}), "administrator terminal"),
			Entry("item options scope global", scoopReq(sdk.CommandInstall, nil, main.ScoopItem{
				PackagesItem: sdk.PackagesItem{ID: "jq", Packages: []string{"jq"}, Options: map[string]any{"scope": "global"}},
			}), "only as the current user"),
			Entry("item options global flag", scoopReq(sdk.CommandInstall, nil, main.ScoopItem{
				PackagesItem: sdk.PackagesItem{ID: "jq", Packages: []string{"jq"}, Options: map[string]any{"global": true}},
			}), "only as the current user"),
			Entry("smuggled native flag", scoopReq(sdk.CommandInstall, nil, main.ScoopItem{
				PackagesItem: sdk.PackagesItem{ID: "jq", Packages: []string{"jq"}, Options: map[string]any{"skip-hash-check": true}},
			}), `unsupported Scoop option "skip-hash-check"`),
		)

		It("refuses an elevated terminal with a Scoop-specific AuthorizationRequired error", func() {
			elevated = true
			for _, req := range []sdk.Request{
				scoopReq(sdk.CommandInstall, nil, scoopItems("jq")...),
				scoopReq(sdk.CommandIsInstalled, nil, scoopItems("jq")...),
				scoopReq(sdk.CommandUninstall, nil, scoopItems("jq")...),
				scoopReq("update", nil),
				scoopReq(sdk.CommandUpgrade, nil, scoopItems("jq")...),
				scoopReq("search", nil, scoopItems("jq")...),
				scoopReq(sdk.CommandList, nil),
			} {
				_, err := plugin.ExecuteRequest(context.Background(), req, nil)
				var auth *sdk.AuthorizationError
				Expect(errors.As(err, &auth)).To(BeTrue(), "%s: got %v", req.Command, err)
				Expect(auth.Kind).To(Equal(sdk.AuthorizationRequired), req.Command)
				Expect(err).To(MatchError(And(
					ContainSubstring("current user's profile"),
					ContainSubstring("normal, non-administrator terminal"),
				)), req.Command)
			}
			Expect(readCalls()).To(BeEmpty())
		})

		It("fails with install instructions when Scoop is missing, while dry-run and describe still work", func() {
			GinkgoT().Setenv("PATH", GinkgoT().TempDir())
			for _, req := range []sdk.Request{
				scoopReq(sdk.CommandInstall, nil, scoopItems("jq")...),
				scoopReq(sdk.CommandEnsureInstalled, nil, scoopItems("jq")...),
				scoopReq(sdk.CommandUninstall, nil, scoopItems("jq")...),
				scoopReq(sdk.CommandIsInstalled, nil, scoopItems("jq")...),
				scoopReq("update", nil),
				scoopReq(sdk.CommandUpgrade, nil, scoopItems("jq")...),
				scoopReq("search", nil, scoopItems("jq")...),
				scoopReq(sdk.CommandList, nil),
			} {
				_, err := plugin.ExecuteRequest(context.Background(), req, nil)
				Expect(err).To(MatchError(And(
					ContainSubstring("Set-ExecutionPolicy -ExecutionPolicy RemoteSigned -Scope CurrentUser"),
					ContainSubstring("Invoke-RestMethod -Uri https://get.scoop.sh | Invoke-Expression"),
					ContainSubstring("new terminal"),
				)), req.Command)
			}

			settings := main.ScoopSettings{Buckets: []main.ScoopBucket{{Name: "extras"}}}
			dryReq := scoopReq(sdk.CommandInstall, settings, scoopItems("extras/lazygit", "jq")...)
			dryReq.Options.DryRun = true
			dryResp, err := sdktest.RunProvider(context.Background(), plugin, dryReq)
			Expect(err).NotTo(HaveOccurred())
			Expect(dryResp.Results).To(HaveLen(2))
			Expect(dryResp.Results[0].Status).To(Equal(sdk.StatusPlanned))
			Expect(dryResp.Results[0].Changes).To(Equal([]sdk.Change{
				{Kind: "repository", Action: "add", Name: "extras", Detail: map[string]any{"url": "https://github.com/ScoopInstaller/Extras"}},
				{Kind: "package", Action: "install", Name: "extras/lazygit"},
			}))
			Expect(dryResp.Results[1].Item).To(Equal("jq"))
			Expect(dryResp.Results[1].Changes).To(Equal([]sdk.Change{
				{Kind: "package", Action: "install", Name: "main/jq"},
			}))

			desc, err := sdktest.DescribeProvider(context.Background(), plugin, scoopReq(sdk.CommandInstall, settings, scoopItems("extras/lazygit", "jq")...))
			Expect(err).NotTo(HaveOccurred())
			Expect(desc.Validate()).To(Succeed())
			Expect(desc.Actions).To(Equal([]sdk.PlannedAction{
				{Kind: sdk.ActionRepository, Target: "https://github.com/ScoopInstaller/Extras", Scope: sdk.ScopeUser, Detail: "bucket extras"},
				{Kind: sdk.ActionPackage, Target: "extras/lazygit", Scope: sdk.ScopeUser, Detail: "Install Scoop package extras/lazygit"},
				{Kind: sdk.ActionPackage, Target: "main/jq", Scope: sdk.ScopeUser, Detail: "Install Scoop package main/jq"},
			}))
			Expect(desc.Downloads).To(Equal([]sdk.PlannedDownload{
				{URL: "https://github.com/ScoopInstaller/Extras", Detail: "bucket extras"},
				{URL: "https://github.com/ScoopInstaller/Main", Detail: "bucket main"},
			}))

			for _, cmd := range []sdk.Request{scoopReq("update", nil), scoopReq(sdk.CommandUpgrade, nil, scoopItems("jq")...)} {
				d, err := sdktest.DescribeProvider(context.Background(), plugin, cmd)
				Expect(err).NotTo(HaveOccurred())
				Expect(d.Downloads).To(Equal([]sdk.PlannedDownload{
					{URL: "https://github.com/ScoopInstaller/Main", Detail: "bucket main"},
				}))
			}
		})

		It("lists all declared buckets in describe when terminal is elevated", func() {
			elevated = true
			settings := main.ScoopSettings{Buckets: []main.ScoopBucket{
				{Name: "extras"},
				{Name: "custom", URL: "https://example.com/team/scoop-bucket"},
			}}
			desc, err := sdktest.DescribeProvider(context.Background(), plugin, scoopReq(sdk.CommandEnsureInstalled, settings, scoopItems("extras/lazygit")...))
			Expect(err).NotTo(HaveOccurred())
			Expect(desc.Downloads).To(HaveLen(2))
			Expect(desc.Actions[0]).To(Equal(sdk.PlannedAction{
				Kind: sdk.ActionRepository, Target: "https://github.com/ScoopInstaller/Extras", Scope: sdk.ScopeUser, Detail: "bucket extras",
			}))
			Expect(desc.Actions[1]).To(Equal(sdk.PlannedAction{
				Kind: sdk.ActionRepository, Target: "https://example.com/team/scoop-bucket", Scope: sdk.ScopeUser, Detail: "bucket custom",
			}))
		})
	})

	Describe("buckets, install, ensure-installed, and source policy descriptions", func() {
		It("adds missing buckets with explicit URLs, installs bare names as main/<app>, sets git env, and verifies via export", func() {
			addScript(fakeScript{
				Args:   []string{"export"},
				Stdout: exportJSON([]map[string]any{{"Name": "main", "Source": "https://github.com/ScoopInstaller/Main"}}, nil),
				Once:   true,
			})
			addScript(fakeScript{
				Args: []string{"export"},
				Stdout: exportJSON([]map[string]any{
					{"Name": "main", "Source": "https://github.com/ScoopInstaller/Main"},
					{"Name": "extras", "Source": "https://github.com/ScoopInstaller/Extras"},
				}, nil),
				Once: true,
			})
			addScript(fakeScript{
				Args: []string{"export"},
				Stdout: exportJSON([]map[string]any{
					{"Name": "main", "Source": "https://github.com/ScoopInstaller/Main"},
					{"Name": "extras", "Source": "https://github.com/ScoopInstaller/Extras"},
				}, []map[string]any{
					{"Name": "lazygit", "Version": "0.45.0", "Source": "extras", "Info": ""},
				}),
				Once: true,
			})
			addScript(fakeScript{
				Args: []string{"export"},
				Stdout: exportJSON([]map[string]any{
					{"Name": "main", "Source": "https://github.com/ScoopInstaller/Main"},
					{"Name": "extras", "Source": "https://github.com/ScoopInstaller/Extras"},
				}, []map[string]any{
					{"Name": "lazygit", "Version": "0.45.0", "Source": "extras", "Info": ""},
					{"Name": "jq", "Version": "1.7.1", "Source": "main", "Info": ""},
				}),
				Once: true,
			})
			settings := main.ScoopSettings{Buckets: []main.ScoopBucket{{Name: "main"}, {Name: "extras"}}}
			resp, err := sdktest.RunProvider(context.Background(), plugin, scoopReq(sdk.CommandInstall, settings, scoopItems("extras/lazygit", "jq")...))
			Expect(err).NotTo(HaveOccurred())
			Expect(resp.Results).To(HaveLen(2))
			Expect(resp.Results[0].Item).To(Equal("extras/lazygit"))
			Expect(resp.Results[0].Status).To(Equal(sdk.StatusInstalled))
			Expect(resp.Results[0].Changes).To(Equal([]sdk.Change{
				{Kind: "repository", Action: "added", Name: "extras", Detail: map[string]any{"url": "https://github.com/ScoopInstaller/Extras"}},
				{Kind: "package", Action: "installed", Name: "extras/lazygit", Version: "0.45.0"},
			}))
			Expect(resp.Results[1].Item).To(Equal("jq"))
			Expect(resp.Results[1].Status).To(Equal(sdk.StatusInstalled))
			Expect(resp.Results[1].Changes).To(Equal([]sdk.Change{
				{Kind: "package", Action: "installed", Name: "jq", Version: "1.7.1"},
			}))

			calls := readCalls()
			Expect(callArgs()).To(Equal([][]string{
				{"export"},
				{"bucket", "add", "extras", "https://github.com/ScoopInstaller/Extras"},
				{"export"},
				{"install", "--no-update-scoop", "extras/lazygit"},
				{"export"},
				{"install", "--no-update-scoop", "main/jq"},
				{"export"},
			}))
			for _, c := range calls {
				Expect(c.GitTerminalPrompt).To(Equal("0"))
				Expect(c.GCMInteractive).To(Equal("never"))
			}
		})

		It("reports already-present bucket remotes in Downloads for install, update, and upgrade, skipping SSH remotes", func() {
			// Install from hand-added bucket + local-path main + SSH bucket skipped.
			addScript(fakeScript{
				Args: []string{"export"},
				Stdout: exportJSON([]map[string]any{
					{"Name": "main", "Source": `~\scoop\buckets\main`},
					{"Name": "hand", "Source": "https://hand.example/scoop-hand"},
					{"Name": "private", "Source": "git@github.com:org/private-bucket.git"},
				}, nil),
			})

			descInstall, err := sdktest.DescribeProvider(context.Background(), plugin, scoopReq(sdk.CommandInstall, nil, scoopItems("hand/tool", "jq", "private/app")...))
			Expect(err).NotTo(HaveOccurred())
			Expect(descInstall.Validate()).To(Succeed())
			// No ActionRepository (buckets are already present), only ActionPackage.
			Expect(descInstall.Actions).To(Equal([]sdk.PlannedAction{
				{Kind: sdk.ActionPackage, Target: "hand/tool", Scope: sdk.ScopeUser, Detail: "Install Scoop package hand/tool"},
				{Kind: sdk.ActionPackage, Target: "main/jq", Scope: sdk.ScopeUser, Detail: "Install Scoop package main/jq"},
				{Kind: sdk.ActionPackage, Target: "private/app", Scope: sdk.ScopeUser, Detail: "Install Scoop package private/app"},
			}))
			Expect(descInstall.Downloads).To(Equal([]sdk.PlannedDownload{
				{URL: "https://hand.example/scoop-hand", Detail: "bucket hand"},
				{URL: "https://github.com/ScoopInstaller/Main", Detail: "bucket main"},
			}))

			// update and upgrade include all present http(s) buckets plus main's known URL
			// because main is a local non-git folder that Scoop will convert to a clone.
			descUpdate, err := sdktest.DescribeProvider(context.Background(), plugin, scoopReq("update", nil))
			Expect(err).NotTo(HaveOccurred())
			Expect(descUpdate.Actions).To(Equal([]sdk.PlannedAction{
				{Kind: sdk.ActionRepository, Target: "scoop", Scope: sdk.ScopeUser, Detail: "Update Scoop and configured buckets"},
			}))
			Expect(descUpdate.Downloads).To(Equal([]sdk.PlannedDownload{
				{URL: "https://hand.example/scoop-hand", Detail: "bucket hand"},
				{URL: "https://github.com/ScoopInstaller/Main", Detail: "bucket main"},
			}))

			descUpgrade, err := sdktest.DescribeProvider(context.Background(), plugin, scoopReq(sdk.CommandUpgrade, nil, scoopItems("jq")...))
			Expect(err).NotTo(HaveOccurred())
			Expect(descUpgrade.Actions).To(Equal([]sdk.PlannedAction{
				{Kind: sdk.ActionPackage, Target: "jq", Scope: sdk.ScopeUser, Detail: "Upgrade Scoop package jq"},
			}))
			Expect(descUpgrade.Downloads).To(Equal([]sdk.PlannedDownload{
				{URL: "https://hand.example/scoop-hand", Detail: "bucket hand"},
				{URL: "https://github.com/ScoopInstaller/Main", Detail: "bucket main"},
			}))
		})

		It("skips adding buckets and native install when a bare package is already installed from any bucket", func() {
			addScript(fakeScript{
				Args: []string{"export"},
				Stdout: exportJSON(
					[]map[string]any{{"Name": "extras", "Source": "https://github.com/ScoopInstaller/Extras"}},
					[]map[string]any{{"Name": "jq", "Version": "1.7.1", "Source": "extras", "Info": ""}},
				),
			})
			settings := main.ScoopSettings{Buckets: []main.ScoopBucket{{Name: "versions"}}}
			resp, err := sdktest.RunProvider(context.Background(), plugin, scoopReq(sdk.CommandEnsureInstalled, settings, scoopItems("jq")...))
			Expect(err).NotTo(HaveOccurred())
			Expect(resp.Results).To(Equal([]sdk.Result{{Item: "jq", Status: sdk.StatusAlreadyInstalled}}))
			Expect(callArgs()).To(Equal([][]string{{"export"}}))

			desc, err := sdktest.DescribeProvider(context.Background(), plugin, scoopReq(sdk.CommandInstall, settings, scoopItems("jq")...))
			Expect(err).NotTo(HaveOccurred())
			Expect(desc.AlreadySatisfied).To(BeTrue())
			Expect(desc.Actions).To(BeEmpty())
			Expect(desc.Downloads).To(BeEmpty())
		})

		It("refuses conflicting remote bucket, local-path custom bucket, undeclared bucket/app, and missing undeclared main", func() {
			// Conflicting remote
			addScript(fakeScript{
				Args:   []string{"export"},
				Stdout: exportJSON([]map[string]any{{"Name": "main", "Source": "https://github.com/ScoopInstaller/Main"}, {"Name": "extras", "Source": "https://example.com/other/extras"}}, nil),
				Once:   true,
			})
			_, err := plugin.ExecuteRequest(context.Background(), scoopReq(sdk.CommandInstall, main.ScoopSettings{
				Buckets: []main.ScoopBucket{{Name: "extras"}},
			}, scoopItems("jq")...), nil)
			Expect(err).To(MatchError(And(
				ContainSubstring("https://example.com/other/extras"),
				ContainSubstring("https://github.com/ScoopInstaller/Extras"),
			)))

			// Local path for a custom bucket, or for a known bucket declared with a fork's URL -> refused
			for name, url := range map[string]string{"custom": "https://example.com/custom/bucket", "main": "https://example.com/fork/main"} {
				addScript(fakeScript{
					Args:   []string{"export"},
					Stdout: exportJSON([]map[string]any{{"Name": "main", "Source": `~\scoop\buckets\main`}, {"Name": "custom", "Source": `~\scoop\buckets\custom`}}, nil),
					Once:   true,
				})
				_, err = plugin.ExecuteRequest(context.Background(), scoopReq(sdk.CommandInstall, main.ScoopSettings{
					Buckets: []main.ScoopBucket{{Name: name, URL: url}},
				}, scoopItems("jq")...), nil)
				Expect(err).To(MatchError(ContainSubstring("local source")), name)
			}

			// Local path for known bucket declared without URL -> accepted
			addScript(fakeScript{
				Args:   []string{"export"},
				Stdout: exportJSON([]map[string]any{{"Name": "main", "Source": `~\scoop\buckets\main`}}, nil),
				Once:   true,
			})
			addScript(fakeScript{
				Args: []string{"export"},
				Stdout: exportJSON(
					[]map[string]any{{"Name": "main", "Source": `~\scoop\buckets\main`}},
					[]map[string]any{{"Name": "jq", "Version": "1.7.1", "Source": "main", "Info": ""}},
				),
				Once: true,
			})
			_, err = sdktest.RunProvider(context.Background(), plugin, scoopReq(sdk.CommandInstall, main.ScoopSettings{
				Buckets: []main.ScoopBucket{{Name: "main"}},
			}, scoopItems("jq")...))
			Expect(err).NotTo(HaveOccurred())

			// Undeclared and absent bucket/app -> refused
			addScript(fakeScript{
				Args:   []string{"export"},
				Stdout: exportJSON([]map[string]any{{"Name": "main", "Source": "https://github.com/ScoopInstaller/Main"}}, nil),
				Once:   true,
			})
			_, err = plugin.ExecuteRequest(context.Background(), scoopReq(sdk.CommandInstall, nil, scoopItems("extras/lazygit")...), nil)
			Expect(err).To(MatchError(ContainSubstring("plugins.package-manager-scoop.buckets")))

			// Bare app when main is absent and undeclared -> refused with declare-it error
			addScript(fakeScript{
				Args:   []string{"export"},
				Stdout: exportJSON([]map[string]any{{"Name": "extras", "Source": "https://github.com/ScoopInstaller/Extras"}}, nil),
				Once:   true,
			})
			_, err = plugin.ExecuteRequest(context.Background(), scoopReq(sdk.CommandInstall, nil, scoopItems("jq")...), nil)
			Expect(err).To(MatchError(And(
				ContainSubstring(`"main"`),
				ContainSubstring("plugins.package-manager-scoop.buckets"),
			)))
		})

		It("fails when bucket add exits 0 without appearing in export, and preserves exit code on nonzero bucket add", func() {
			addScript(fakeScript{Args: []string{"export"}, Stdout: exportJSON([]map[string]any{{"Name": "main", "Source": "https://github.com/ScoopInstaller/Main"}}, nil), Once: true})
			addScript(fakeScript{Args: []string{"export"}, Stdout: exportJSON([]map[string]any{{"Name": "main", "Source": "https://github.com/ScoopInstaller/Main"}}, nil), Once: true})
			_, err := plugin.ExecuteRequest(context.Background(), scoopReq(sdk.CommandInstall, main.ScoopSettings{
				Buckets: []main.ScoopBucket{{Name: "extras"}},
			}, scoopItems("jq")...), nil)
			Expect(err).To(MatchError(ContainSubstring("not listed in scoop export")))

			addScript(fakeScript{Args: []string{"export"}, Stdout: exportJSON([]map[string]any{{"Name": "main", "Source": "https://github.com/ScoopInstaller/Main"}}, nil), Once: true})
			addScript(fakeScript{Args: []string{"bucket", "add", "extras", "https://github.com/ScoopInstaller/Extras"}, ExitCode: 2, Once: true})
			addScript(fakeScript{Args: []string{"export"}, Stdout: exportJSON([]map[string]any{{"Name": "main", "Source": "https://github.com/ScoopInstaller/Main"}}, nil), Once: true})
			_, err = plugin.ExecuteRequest(context.Background(), scoopReq(sdk.CommandInstall, main.ScoopSettings{
				Buckets: []main.ScoopBucket{{Name: "extras"}},
			}, scoopItems("jq")...), nil)
			var exitErr *exec.ExitError
			Expect(errors.As(err, &exitErr)).To(BeTrue())
			Expect(exitErr.ExitCode()).To(Equal(2))
		})

		DescribeTable("fails on exit-0 install anomalies and preserves nonzero install exit status",
			func(beforeApps, afterApps []map[string]any, installExit int, ref, installArg, wantErr string) {
				addScript(fakeScript{Args: []string{"export"}, Stdout: exportJSON(
					[]map[string]any{
						{"Name": "main", "Source": "https://github.com/ScoopInstaller/Main"},
						{"Name": "extras", "Source": "https://github.com/ScoopInstaller/Extras"},
					}, beforeApps), Once: true})
				if installExit != 0 {
					addScript(fakeScript{Args: []string{"install", "--no-update-scoop", installArg}, ExitCode: installExit, Once: true})
				}
				addScript(fakeScript{Args: []string{"export"}, Stdout: exportJSON(
					[]map[string]any{
						{"Name": "main", "Source": "https://github.com/ScoopInstaller/Main"},
						{"Name": "extras", "Source": "https://github.com/ScoopInstaller/Extras"},
					}, afterApps), Once: true})

				_, err := plugin.ExecuteRequest(context.Background(), scoopReq(sdk.CommandInstall, nil, scoopItems(ref)...), nil)
				Expect(err).To(MatchError(ContainSubstring(wantErr)))
				if installExit != 0 {
					var exitErr *exec.ExitError
					Expect(errors.As(err, &exitErr)).To(BeTrue())
					Expect(exitErr.ExitCode()).To(Equal(installExit))
				}
			},
			Entry("exit 0 but app absent (unsupported arch)", nil, nil, 0, "jq", "main/jq", "not listed as installed"),
			Entry("exit 0 but only Global install present", nil, []map[string]any{{"Name": "jq", "Version": "1.7.1", "Source": "main", "Info": "Global install"}}, 0, "jq", "main/jq", "not listed as installed"),
			Entry("exit 0 with Install failed", nil, []map[string]any{{"Name": "jq", "Version": "1.7.1", "Source": "main", "Info": "Install failed"}}, 0, "jq", "main/jq", "Install failed"),
			Entry("exit 0 bare name installed from non-main bucket", nil, []map[string]any{{"Name": "jq", "Version": "1.7.1", "Source": "extras", "Info": ""}}, 0, "jq", "main/jq", `bucket "extras" instead of "main"`),
			Entry("exit 0 qualified name installed from wrong bucket", nil, []map[string]any{{"Name": "lazygit", "Version": "0.45.0", "Source": "main", "Info": ""}}, 0, "extras/lazygit", "extras/lazygit", `bucket "main" instead of "extras"`),
			Entry("already installed from another bucket", []map[string]any{{"Name": "lazygit", "Version": "0.45.0", "Source": "main", "Info": ""}}, nil, 0, "extras/lazygit", "extras/lazygit", `already installed from bucket "main"`),
			Entry("native nonzero exit preserves exit code", nil, []map[string]any{{"Name": "jq", "Version": "1.7.1", "Source": "main", "Info": ""}}, 7, "jq", "main/jq", "exit status 7"),
		)
	})

	Describe("uninstall and is-installed", func() {
		It("uninstalls bare app name without --purge and verifies removal", func() {
			addScript(fakeScript{Args: []string{"export"}, Stdout: exportJSON(nil, []map[string]any{
				{"Name": "lazygit", "Version": "0.45.0", "Source": "extras", "Info": ""},
			}), Once: true})
			addScript(fakeScript{Args: []string{"export"}, Stdout: exportJSON(nil, nil), Once: true})

			resp, err := sdktest.RunProvider(context.Background(), plugin, scoopReq(sdk.CommandUninstall, nil, scoopItems("extras/lazygit")...))
			Expect(err).NotTo(HaveOccurred())
			Expect(resp.Results).To(HaveLen(1))
			Expect(resp.Results[0].Status).To(Equal(sdk.StatusRemoved))
			Expect(callArgs()).To(Equal([][]string{{"export"}, {"uninstall", "lazygit"}, {"export"}}))
		})

		It("reports StatusNotInstalled when uninstalling an absent package without running scoop uninstall", func() {
			addScript(fakeScript{Args: []string{"export"}, Stdout: exportJSON(nil, nil), Once: true})
			resp, err := sdktest.RunProvider(context.Background(), plugin, scoopReq(sdk.CommandUninstall, nil, scoopItems("jq")...))
			Expect(err).NotTo(HaveOccurred())
			Expect(resp.Results).To(Equal([]sdk.Result{{Item: "jq", Status: sdk.StatusNotInstalled}}))
			Expect(callArgs()).To(Equal([][]string{{"export"}}))
		})

		It("removes a failed install by its bucket name although Scoop lists no bucket for it", func() {
			addScript(fakeScript{Args: []string{"export"}, Stdout: exportJSON(nil, []map[string]any{{"Name": "lazygit", "Version": "0.44.0", "Info": "Install failed"}}), Once: true})
			addScript(fakeScript{Args: []string{"export"}, Stdout: exportJSON(nil, nil), Once: true})
			resp, err := sdktest.RunProvider(context.Background(), plugin, scoopReq(sdk.CommandUninstall, nil, scoopItems("extras/lazygit")...))
			Expect(err).NotTo(HaveOccurred())
			Expect(resp.Results[0].Status).To(Equal(sdk.StatusRemoved))
			Expect(callArgs()).To(ContainElement(Equal([]string{"uninstall", "lazygit"})))
		})

		DescribeTable("fails uninstall on exit-0 leftover, global-only, or bucket mismatch",
			func(beforeApps, afterApps []map[string]any, ref, wantErr string) {
				addScript(fakeScript{Args: []string{"export"}, Stdout: exportJSON(nil, beforeApps), Once: true})
				if afterApps != nil {
					addScript(fakeScript{Args: []string{"export"}, Stdout: exportJSON(nil, afterApps), Once: true})
				}
				_, err := plugin.ExecuteRequest(context.Background(), scoopReq(sdk.CommandUninstall, nil, scoopItems(ref)...), nil)
				Expect(err).To(MatchError(ContainSubstring(wantErr)))
			},
			Entry("exit 0 but app still installed (running process / access denied)",
				[]map[string]any{{"Name": "jq", "Version": "1.7.1", "Source": "main", "Info": ""}},
				[]map[string]any{{"Name": "jq", "Version": "1.7.1", "Source": "main", "Info": ""}},
				"jq", "still listed as installed"),
			Entry("installed globally only",
				[]map[string]any{{"Name": "jq", "Version": "1.7.1", "Source": "main", "Info": "Global install"}},
				nil, "jq", "installed globally"),
			Entry("installed from another bucket",
				[]map[string]any{{"Name": "jq", "Version": "1.7.1", "Source": "main", "Info": ""}},
				nil, "extras/jq", `bucket "main", not requested bucket "extras"`),
		)

		It("evaluates is-installed per package from one scoop export call", func() {
			addScript(fakeScript{Args: []string{"export"}, Stdout: exportJSON(nil, []map[string]any{
				{"Name": "jq", "Version": "1.7.1", "Source": "main", "Info": ""},
				{"Name": "broken", "Version": "1.0", "Source": "main", "Info": "Install failed"},
				{"Name": "glob", "Version": "1.0", "Source": "main", "Info": "Global install"},
			}), Once: true})
			resp, err := sdktest.RunProvider(context.Background(), plugin, scoopReq(
				sdk.CommandIsInstalled, nil, scoopItems("jq", "extras/jq", "broken", "glob", "missing")...,
			))
			Expect(err).NotTo(HaveOccurred())
			Expect(resp.Results).To(Equal([]sdk.Result{
				{Item: "jq", Status: sdk.StatusInstalled},
				{Item: "extras/jq", Status: sdk.StatusNotInstalled},
				{Item: "broken", Status: sdk.StatusNotInstalled},
				{Item: "glob", Status: sdk.StatusNotInstalled},
				{Item: "missing", Status: sdk.StatusNotInstalled},
			}))
			Expect(callArgs()).To(Equal([][]string{{"export"}}))
		})
	})

	Describe("update, upgrade, search, list, and cancellation", func() {
		It("runs scoop update with no args, rejects packages and --offline, streams output, and allows plain local non-git buckets", func() {
			_, err := plugin.ExecuteRequest(context.Background(), scoopReq("update", nil, scoopItems("jq")...), nil)
			Expect(err).To(MatchError(ContainSubstring("use upgrade")))

			offReq := scoopReq("update", nil)
			offReq.Options.Offline = true
			_, err = plugin.ExecuteRequest(context.Background(), offReq, nil)
			Expect(err).To(MatchError(ContainSubstring("--offline")))
			Expect(readCalls()).To(BeEmpty())

			addScript(fakeScript{
				Args:   []string{"update"},
				Stdout: "Updating Scoop...\nUpdating Buckets...\n'localbucket' is not a git repository. Skipped.\nScoop was updated successfully!\n",
				Once:   true,
			})
			out := sdktest.CaptureStdout(GinkgoT(), func() {
				resp, err := sdktest.RunProvider(context.Background(), plugin, scoopReq("update", nil))
				Expect(err).NotTo(HaveOccurred())
				Expect(resp.Results).To(Equal([]sdk.Result{{Item: "scoop", Status: sdk.StatusUpgraded}}))
			})
			Expect(out).To(ContainSubstring("Scoop was updated successfully!"))
		})

		DescribeTable("treats Scoop update exit-0 stale-list messages as failures across stdout and stderr",
			func(stdout, stderr, want string) {
				addScript(fakeScript{Args: []string{"update"}, Stdout: stdout, Stderr: stderr, Once: true})
				_, err := plugin.ExecuteRequest(context.Background(), scoopReq("update", nil), nil)
				Expect(err).To(MatchError(ContainSubstring(want)))
			},
			Entry("uncommitted changes", "WARN  Uncommitted changes detected. Update aborted.\n", "", "Update aborted"),
			Entry("missing main bucket", "ERROR 'main' bucket not found.\n", "", "'main' bucket not found"),
			Entry("failed to remove local main", "Failed to remove local 'main' bucket.\n", "", "Failed to remove local 'main' bucket"),
			Entry("failed to add remote main", "Failed to add remote 'main' bucket.\n", "", "Failed to add remote 'main' bucket"),
			Entry("git pull fatal on stderr", "Updating Buckets...\nScoop was updated successfully!\n", "fatal: unable to access 'https://github.com/ScoopInstaller/Main/': Could not resolve host\n", "fatal: unable to access"),
			Entry("bucket branch without upstream", "Scoop was updated successfully!\n", "There is no tracking information for the current branch.\nPlease specify which branch you want to merge with.\n", "no tracking information"),
			Entry("bucket on a detached commit", "Scoop was updated successfully!\n", "You are not currently on a branch.\n", "not currently on a branch"),
			Entry("bucket branch deleted upstream", "Scoop was updated successfully!\n", "Your configuration specifies to merge with the ref 'refs/heads/master'\nfrom the remote, but no such ref was fetched.\n", "specifies to merge with the ref"),
			Entry("bucket with a merge conflict", "Scoop was updated successfully!\n", "Automatic merge failed; fix conflicts and then commit the result.\n", "Automatic merge failed"),
			Entry("powershell version too old", "PowerShell 5 or later is required to run Scoop.\n", "", "PowerShell 5"),
		)

		type upgradeCase struct {
			before, after  map[string]any
			stdout, stderr string
			wantErr        []string
			wantStatus     string
		}
		app := func(name, version, source, info string) map[string]any {
			return map[string]any{"Name": name, "Version": version, "Source": source, "Info": info}
		}

		DescribeTable("reports an upgrade only from the version change or Scoop's own up-to-date line",
			func(tc upgradeCase) {
				name := tc.before["Name"].(string)
				addScript(fakeScript{Args: []string{"export"}, Stdout: exportJSON(nil, []map[string]any{tc.before}), Once: true})
				addScript(fakeScript{Args: []string{"update", name}, Stdout: tc.stdout, Stderr: tc.stderr, Once: true})
				addScript(fakeScript{Args: []string{"export"}, Stdout: exportJSON(nil, []map[string]any{tc.after}), Once: true})
				resp, err := sdktest.RunProvider(context.Background(), plugin, scoopReq(sdk.CommandUpgrade, nil, scoopItems(name)...))
				if len(tc.wantErr) > 0 {
					for _, want := range tc.wantErr {
						Expect(err).To(MatchError(ContainSubstring(want)))
					}
					return
				}
				Expect(err).NotTo(HaveOccurred())
				Expect(resp.Results).To(HaveLen(1))
				Expect(resp.Results[0].Status).To(BeEquivalentTo(tc.wantStatus))
				if tc.wantStatus == string(sdk.StatusUpgraded) {
					Expect(resp.Results[0].Changes[0].Version).To(Equal(tc.after["Version"]))
				}
			},
			Entry("new version, although another bucket failed to refresh", upgradeCase{
				before: app("jq", "1.7.0", "main", ""), after: app("jq", "1.7.1", "main", ""),
				stdout: "Updating 'jq' (1.7.0 -> 1.7.1)\n", stderr: "fatal: unable to access 'https://other.example/bucket'\n",
				wantStatus: string(sdk.StatusUpgraded),
			}),
			Entry("same version with the status line", upgradeCase{
				before: app("jq", "1.7.1", "main", ""), after: app("jq", "1.7.1", "main", ""),
				stdout:     "\x1b[32mjq: 1.7.1 (latest version)\x1b[0m\nLatest versions for all apps are installed!\n",
				wantStatus: string(sdk.StatusAlreadyInstalled),
			}),
			Entry("same nightly version with the warning line", upgradeCase{
				before: app("neovim-nightly", "nightly-20270101", "versions", ""), after: app("neovim-nightly", "nightly-20270101", "versions", ""),
				stdout:     "WARN  The latest version of 'neovim-nightly' (nightly-20270101) is already installed.\n",
				wantStatus: string(sdk.StatusAlreadyInstalled),
			}),
			Entry("up-to-date line after a failed refresh", upgradeCase{
				before: app("jq", "1.7.1", "main", ""), after: app("jq", "1.7.1", "main", ""),
				stdout: "jq: 1.7.1 (latest version)\n", stderr: "fatal: Could not read from remote repository.\n",
				wantErr: []string{"refresh failed", "fatal: Could not read"},
			}),
			Entry("running process", upgradeCase{
				before: app("jq", "1.7.0", "main", ""), after: app("jq", "1.7.0", "main", ""),
				stdout:  "Updating 'jq' (1.7.0 -> 1.8.0)\nRunning process detected, skip updating.\n",
				wantErr: []string{"Running process detected"},
			}),
			Entry("no output at all", upgradeCase{
				before: app("jq", "1.7.0", "main", ""), after: app("jq", "1.7.0", "main", ""),
				wantErr: []string{"without upgrading"},
			}),
			Entry("held package", upgradeCase{
				before: app("jq", "1.7.0", "main", "Held package"), after: app("jq", "1.7.0", "main", "Held package"),
				wantErr: []string{"scoop unhold jq"},
			}),
		)

		It("installs an app once when two references name it, and refuses two buckets for it", func() {
			buckets := []map[string]any{
				{"Name": "main", "Source": "https://github.com/ScoopInstaller/Main"},
				{"Name": "extras", "Source": "https://github.com/ScoopInstaller/Extras"},
			}
			dry := scoopReq(sdk.CommandInstall, nil, scoopItems("extras/lazygit", "lazygit")...)
			dry.Options.DryRun = true
			addScript(fakeScript{Args: []string{"export"}, Stdout: exportJSON(buckets, nil), Once: true})
			results, err := plugin.ExecuteRequest(context.Background(), dry, nil)
			Expect(err).NotTo(HaveOccurred())
			Expect(results[0].Status).To(Equal(sdk.StatusPlanned))
			Expect(results[1].Status).To(Equal(sdk.StatusAlreadyInstalled))

			addScript(fakeScript{Args: []string{"export"}, Stdout: exportJSON(buckets, nil), Once: true})
			_, err = plugin.ExecuteRequest(context.Background(), scoopReq(sdk.CommandInstall, nil, scoopItems("lazygit", "extras/lazygit")...), nil)
			Expect(err).To(MatchError(ContainSubstring("requested from both bucket")))
			Expect(callArgs()).To(HaveEach(Equal([]string{"export"})))

			addScript(fakeScript{Args: []string{"export"}, Stdout: exportJSON(buckets, nil), Once: true})
			addScript(fakeScript{Args: []string{"export"}, Stdout: exportJSON(buckets, []map[string]any{app("lazygit", "0.44.0", "extras", "")}), Once: true})
			resp, err := sdktest.RunProvider(context.Background(), plugin, scoopReq(sdk.CommandInstall, nil, scoopItems("extras/lazygit", "lazygit")...))
			Expect(err).NotTo(HaveOccurred())
			Expect(resp.Results[0].Status).To(Equal(sdk.StatusInstalled))
			Expect(resp.Results[1].Status).To(Equal(sdk.StatusAlreadyInstalled))
			installs := 0
			for _, args := range callArgs() {
				if args[0] == "install" {
					installs++
				}
			}
			Expect(installs).To(Equal(1))
		})

		It("installs a package once when the same reference is listed twice", func() {
			buckets := []map[string]any{{"Name": "main", "Source": "https://github.com/ScoopInstaller/Main"}}
			item := main.ScoopItem{PackagesItem: sdk.PackagesItem{ID: "tools", Packages: []string{"jq", "jq"}}}
			dry := scoopReq(sdk.CommandInstall, nil, item)
			dry.Options.DryRun = true
			addScript(fakeScript{Args: []string{"export"}, Stdout: exportJSON(buckets, nil), Once: true})
			results, err := plugin.ExecuteRequest(context.Background(), dry, nil)
			Expect(err).NotTo(HaveOccurred())
			Expect(results[0].Changes).To(Equal([]sdk.Change{{Kind: "package", Action: "install", Name: "main/jq"}}))

			addScript(fakeScript{Args: []string{"export"}, Stdout: exportJSON(buckets, nil), Once: true})
			addScript(fakeScript{Args: []string{"export"}, Stdout: exportJSON(buckets, []map[string]any{app("jq", "1.7.1", "main", "")}), Once: true})
			resp, err := sdktest.RunProvider(context.Background(), plugin, scoopReq(sdk.CommandInstall, nil, item))
			Expect(err).NotTo(HaveOccurred())
			Expect(resp.Results[0].Status).To(Equal(sdk.StatusInstalled))
			Expect(callArgs()[len(callArgs())-3:]).To(Equal([][]string{{"export"}, {"install", "--no-update-scoop", "main/jq"}, {"export"}}))
		})

		It("rejects settings and items that are not objects before running scoop", func() {
			badSettings := scoopReq(sdk.CommandInstall, nil, scoopItems("jq")...)
			badSettings.Settings = json.RawMessage(`["global"]`)
			badItem := scoopReq(sdk.CommandInstall, nil, scoopItems("jq")...)
			badItem.Items = []json.RawMessage{json.RawMessage(`["jq"]`)}
			for _, req := range []sdk.Request{badSettings, badItem} {
				_, err := plugin.ExecuteRequest(context.Background(), req, nil)
				Expect(err).To(MatchError(ContainSubstring("must be objects")))
			}
			Expect(callArgs()).To(BeEmpty())
		})

		It("fails to upgrade a package that is not installed", func() {
			addScript(fakeScript{Args: []string{"export"}, Stdout: exportJSON(nil, nil)})
			_, err := plugin.ExecuteRequest(context.Background(), scoopReq(sdk.CommandUpgrade, nil, scoopItems("jq")...), nil)
			Expect(err).To(MatchError(ContainSubstring("not installed")))
		})

		It("refuses to install or upgrade offline before running a Scoop command that needs the network", func() {
			addScript(fakeScript{Args: []string{"export"}, Stdout: exportJSON(
				[]map[string]any{{"Name": "main", "Source": "https://github.com/ScoopInstaller/Main"}},
				[]map[string]any{app("jq", "1.7.1", "main", "")},
			)})
			offline := func(command, ref string) ([]sdk.Result, error) {
				req := scoopReq(command, main.ScoopSettings{Buckets: []main.ScoopBucket{{Name: "extras"}}}, scoopItems(ref)...)
				req.Options.Offline = true
				return plugin.ExecuteRequest(context.Background(), req, nil)
			}
			_, err := offline(sdk.CommandInstall, "extras/lazygit")
			Expect(err).To(MatchError(ContainSubstring("without --offline")))
			_, err = offline(sdk.CommandUpgrade, "jq")
			Expect(err).To(MatchError(ContainSubstring("without --offline")))

			results, err := offline(sdk.CommandInstall, "jq")
			Expect(err).NotTo(HaveOccurred())
			Expect(results[0].Status).To(Equal(sdk.StatusAlreadyInstalled))
			Expect(callArgs()).To(HaveEach(Equal([]string{"export"})))
		})

		It("keeps credentials in an existing bucket's remote out of reported sources and errors", func() {
			addScript(fakeScript{Args: []string{"export"}, Stdout: exportJSON([]map[string]any{
				{"Name": "main", "Source": "https://github.com/ScoopInstaller/Main"},
				{"Name": "team", "Source": "https://bot:hunter2@git.example/team.git?token=hunter2"},
			}, nil)})
			desc, err := sdktest.DescribeProvider(context.Background(), plugin, scoopReq("update", nil))
			Expect(err).NotTo(HaveOccurred())
			Expect(desc.Downloads).To(ContainElement(sdk.PlannedDownload{URL: "https://git.example/team.git", Detail: "bucket team"}))

			_, err = plugin.ExecuteRequest(context.Background(), scoopReq(sdk.CommandInstall, main.ScoopSettings{
				Buckets: []main.ScoopBucket{{Name: "team", URL: "https://other.example/team"}},
			}, scoopItems("team/tool")...), nil)
			Expect(err).To(MatchError(And(ContainSubstring("git.example/team.git"), Not(ContainSubstring("hunter2")))))
		})

		It("fails an uninstall when scoop export has no app list", func() {
			addScript(fakeScript{Args: []string{"export"}, Stdout: `{"buckets":[]}`})
			_, err := plugin.ExecuteRequest(context.Background(), scoopReq(sdk.CommandUninstall, nil, scoopItems("jq")...), nil)
			Expect(err).To(MatchError(ContainSubstring("missing buckets or apps")))
		})

		It("fails an upgrade whose manifest the bucket removed, although Scoop calls the version the latest", func() {
			installed := exportJSON(nil, []map[string]any{{"Name": "jq", "Version": "1.7.1", "Source": "main", "Info": ""}})
			addScript(fakeScript{Args: []string{"export"}, Stdout: installed})
			addScript(fakeScript{Args: []string{"update", "jq"}, Stdout: "jq: 1.7.1 (latest version)\n"})
			addScript(fakeScript{Args: []string{"cat", "main/jq"}, ExitCode: 1, Stdout: "Couldn't find manifest for 'main/jq' from 'main' bucket.\n"})
			_, err := plugin.ExecuteRequest(context.Background(), scoopReq(sdk.CommandUpgrade, nil, scoopItems("jq")...), nil)
			Expect(err).To(MatchError(And(ContainSubstring("main/jq"), ContainSubstring("cannot be confirmed as the latest version"))))
			Expect(sdk.ExitStatus(err)).To(Equal(1))
		})

		DescribeTable("refuses to upgrade a package that did not come from a bucket, before Scoop can fetch its manifest",
			func(source string) {
				addScript(fakeScript{Args: []string{"export"}, Stdout: exportJSON(nil, []map[string]any{
					{"Name": "tool", "Version": "1.0", "Source": source, "Info": ""},
				})})
				_, err := plugin.ExecuteRequest(context.Background(), scoopReq(sdk.CommandUpgrade, nil, scoopItems("tool")...), nil)
				Expect(err).To(MatchError(ContainSubstring("not from a bucket")))
				Expect(callArgs()).To(Equal([][]string{{"export"}}))
			},
			Entry("manifest URL", "https://elsewhere.example/tool.json"),
			Entry("local manifest", `C:\manifests\tool.json`),
			Entry("generated manifest", "<auto-generated>"),
			Entry("no source", ""),
		)

		It("escapes dots in search, keeps exit code on no match, rejects unsafe terms, and runs scoop list", func() {
			_, err := plugin.ExecuteRequest(context.Background(), scoopReq("search", nil, scoopItems("foo.*bar")...), nil)
			Expect(err).To(MatchError(ContainSubstring("invalid Scoop search term")))

			addScript(fakeScript{Args: []string{"search", `python3\.12`}, Stdout: "Results from local buckets...\n", Once: true})
			resp, err := sdktest.RunProvider(context.Background(), plugin, scoopReq("search", nil, scoopItems("python3.12")...))
			Expect(err).NotTo(HaveOccurred())
			Expect(resp.Results).To(Equal([]sdk.Result{{Item: "python3.12", Status: sdk.StatusInstalled}}))

			addScript(fakeScript{Args: []string{"search", "nope"}, ExitCode: 1, Stdout: "WARN  No matches found.\n", Once: true})
			_, err = plugin.ExecuteRequest(context.Background(), scoopReq("search", nil, scoopItems("nope")...), nil)
			Expect(err).To(MatchError(ContainSubstring(`no Scoop package matches "nope"`)))
			Expect(sdk.ExitStatus(err)).To(Equal(1))

			_, err = plugin.ExecuteRequest(context.Background(), scoopReq(sdk.CommandList, nil, scoopItems("jq")...), nil)
			Expect(err).To(MatchError(ContainSubstring("list takes no arguments")))

			addScript(fakeScript{Args: []string{"list"}, Stdout: "Installed apps:\njq 1.7.1\n", Once: true})
			resp, err = sdktest.RunProvider(context.Background(), plugin, scoopReq(sdk.CommandList, nil))
			Expect(err).NotTo(HaveOccurred())
			Expect(resp.Results).To(Equal([]sdk.Result{{Item: "scoop", Status: sdk.StatusInstalled}}))
		})

		It("honors cancelled context before running Scoop", func() {
			ctx, cancel := context.WithCancel(context.Background())
			cancel()
			_, err := plugin.ExecuteRequest(ctx, scoopReq(sdk.CommandInstall, nil, scoopItems("jq")...), nil)
			Expect(err).To(MatchError(context.Canceled))
			Expect(readCalls()).To(BeEmpty())
		})
	})
})
