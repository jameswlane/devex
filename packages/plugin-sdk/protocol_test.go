package sdk_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"os/user"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	sdk "github.com/jameswlane/devex/packages/plugin-sdk"
	"github.com/jameswlane/devex/packages/plugin-sdk/sdktest"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

type recordingPrivilegeAdapter struct {
	plans []sdk.ExecutionPlan
	fn    func(context.Context, sdk.ExecutionPlan, sdk.OperationIO) error
}

func (a *recordingPrivilegeAdapter) Run(ctx context.Context, plan sdk.ExecutionPlan, streams sdk.OperationIO) error {
	a.plans = append(a.plans, plan)
	if a.fn != nil {
		return a.fn(ctx, plan, streams)
	}
	return nil
}

var _ = Describe("Plugin protocol v2", func() {
	Describe("Provider and sdktest round trip", func() {
		type demoSettings struct {
			AddUser bool   `json:"add_user,omitempty"`
			Channel string `json:"channel,omitempty"`
		}

		newProvider := func() *sdk.Provider[sdk.PackagesItem, demoSettings] {
			p := sdk.NewProvider[sdk.PackagesItem, demoSettings](sdk.PluginInfo{
				Name:        "demo-provider",
				Version:     "2.0.0",
				Description: "Demo v2 provider",
				Provides:    []string{"demo"},
				Roles:       []string{"package-manager"},
				Requires:    []string{"curl"},
				Commands: []sdk.PluginCommand{
					{Name: sdk.CommandInstall, Description: "Install packages"},
					{Name: sdk.CommandIsInstalled, Description: "Check packages"},
				},
			})
			p.Handle(sdk.CommandInstall, func(_ context.Context, cc *sdk.CommandContext, items []sdk.PackagesItem, settings demoSettings) ([]sdk.Result, error) {
				results := make([]sdk.Result, 0, len(items))
				for i, item := range items {
					cc.Progress(item.ID, "installing "+item.ID, (i+1)*100/max(len(items), 1))
					status := sdk.StatusInstalled
					if cc.Options.DryRun {
						status = sdk.StatusPlanned
					}
					changes := []sdk.Change{{
						Kind:    "package",
						Action:  "installed",
						Name:    item.ID,
						Version: "1.2.3",
						Detail:  map[string]any{"add_user": settings.AddUser, "channel": settings.Channel},
					}}
					results = append(results, sdk.Result{
						Item:    item.ID,
						Status:  status,
						Version: "1.2.3",
						Changes: changes,
					})
				}
				return results, nil
			})
			p.Handle(sdk.CommandIsInstalled, func(_ context.Context, _ *sdk.CommandContext, items []sdk.PackagesItem, _ demoSettings) ([]sdk.Result, error) {
				results := make([]sdk.Result, 0, len(items))
				for _, item := range items {
					status := sdk.StatusInstalled
					if item.ID == "missing-pkg" {
						status = sdk.StatusNotInstalled
					}
					results = append(results, sdk.Result{Item: item.ID, Status: status})
				}
				return results, nil
			})
			return p
		}

		It("round-trips multi-item requests, progress, changes, and manifest fields", func() {
			provider := newProvider()
			info := provider.Info()
			Expect(info.APIVersion).To(Equal(sdk.APIVersion))
			Expect(info.Provides).To(Equal([]string{"demo"}))
			Expect(info.Roles).To(Equal([]string{"package-manager"}))
			Expect(info.Requires).To(Equal([]string{"curl"}))

			req := sdktest.NewRequest(sdk.CommandInstall).
				Items(
					sdk.PackagesItem{ID: "git", Packages: []string{"git"}},
					sdk.PackagesItem{ID: "curl", Packages: []string{"curl"}},
				).
				Settings(demoSettings{AddUser: true, Channel: "stable"}).
				Environment(sdk.Environment{OS: "linux", Distribution: "ubuntu", Version: "24.04", Arch: "amd64"}).
				Build()

			resp, err := sdktest.RunProvider(context.Background(), provider, req)
			Expect(err).NotTo(HaveOccurred())
			Expect(resp.Progress).To(HaveLen(2))
			Expect(resp.Progress[0].Item).To(Equal("git"))
			Expect(resp.Progress[1].Percent).To(Equal(100))
			Expect(resp.Results).To(HaveLen(2))
			gitRes, ok := resp.ResultFor("git")
			Expect(ok).To(BeTrue())
			Expect(gitRes.Status).To(Equal(sdk.StatusInstalled))
			Expect(gitRes.Version).To(Equal("1.2.3"))
			Expect(gitRes.Changes).To(HaveLen(1))
			Expect(gitRes.Changes[0].Kind).To(Equal("package"))
			Expect(gitRes.Changes[0].Detail["add_user"]).To(BeTrue())
		})

		It("reports missing packages through per-item not_installed results with exit code 0", func() {
			provider := newProvider()
			req := sdktest.NewRequest(sdk.CommandIsInstalled).
				Items(
					sdk.PackagesItem{ID: "git", Packages: []string{"git"}},
					sdk.PackagesItem{ID: "missing-pkg", Packages: []string{"missing-pkg"}},
				).Build()

			resp, exitCode, err := sdktest.RunProviderWithIO(context.Background(), provider, req, nil, nil)
			Expect(err).NotTo(HaveOccurred())
			Expect(exitCode).To(Equal(0))
			Expect(resp.MissingItems()).To(Equal([]string{"missing-pkg"}))
		})

		It("handles the built-in schema command", func() {
			provider := newProvider()
			resp, err := sdktest.RunProvider(context.Background(), provider, sdktest.NewRequest(sdk.CommandSchema).Build())
			Expect(err).NotTo(HaveOccurred())
			Expect(resp.Results).To(HaveLen(1))
			var schema map[string]any
			Expect(json.Unmarshal(resp.Results[0].Data, &schema)).To(Succeed())
			Expect(schema["type"]).To(Equal("object"))
			Expect(schema["title"]).To(Equal("demo-provider"))
		})

		It("recovers panics and writes failed results for all pending items", func() {
			p := sdk.NewProvider[sdk.PackagesItem, struct{}](sdk.PluginInfo{Name: "panic-plugin"})
			p.Handle(sdk.CommandInstall, func(_ context.Context, _ *sdk.CommandContext, _ []sdk.PackagesItem, _ struct{}) ([]sdk.Result, error) {
				panic("unexpected nil pointer")
			})

			var stderr bytes.Buffer
			req := sdktest.NewRequest(sdk.CommandInstall).
				Items(sdk.PackagesItem{ID: "a"}, sdk.PackagesItem{ID: "b"}).
				Build()
			resp, exitCode, err := sdktest.RunProviderWithIO(context.Background(), p, req, nil, &stderr)
			Expect(err).NotTo(HaveOccurred())
			Expect(exitCode).To(Equal(1))
			Expect(stderr.String()).To(ContainSubstring("panicked: unexpected nil pointer"))
			Expect(resp.FailedResults()).To(HaveLen(2))
			Expect(resp.Results[0].Item).To(Equal("a"))
			Expect(resp.Results[1].Item).To(Equal("b"))
		})

		It("refuses to create a missing response file (opens without O_CREATE)", func() {
			p := newProvider()
			dir := GinkgoT().TempDir()
			reqPath := filepath.Join(dir, "request.json")
			missingResp := filepath.Join(dir, "missing.ndjson")
			reqBytes, err := json.Marshal(sdk.NewRequest(sdk.CommandInstall))
			Expect(err).NotTo(HaveOccurred())
			Expect(os.WriteFile(reqPath, reqBytes, 0o600)).To(Succeed())

			var stderr bytes.Buffer
			code := sdk.RunWithContext(context.Background(), p, []string{"--request", reqPath, "--response", missingResp}, nil, &stderr)
			Expect(code).To(Equal(1))
			Expect(stderr.String()).To(ContainSubstring("open response file"))
			Expect(missingResp).NotTo(BeAnExistingFile())
		})
	})

	Describe("Required settings (#890)", func() {
		type mirror struct {
			URL string `json:"url" devex:"required"`
		}
		type requiredSettings struct {
			AccountID string            `json:"account_id" devex:"required"`
			Mirrors   []mirror          `json:"mirrors,omitempty"`
			Named     map[string]mirror `json:"named,omitempty"`
			Default   *mirror           `json:"default,omitempty"`
		}
		var calls int
		run := func(command string, settings string, args ...string) sdktest.Response {
			calls = 0
			p := sdk.NewProvider[sdk.PackagesItem, requiredSettings](sdk.PluginInfo{Name: "sample", Commands: []sdk.PluginCommand{{Name: "sync"}}})
			handle := func(context.Context, *sdk.CommandContext, []sdk.PackagesItem, requiredSettings) ([]sdk.Result, error) {
				calls++
				return []sdk.Result{{Item: "sample", Status: sdk.StatusInstalled}}, nil
			}
			p.Handle(sdk.CommandInstall, handle)
			p.Handle("sync", handle)
			req, err := sdk.RequestFromArgs(command, args)
			Expect(err).NotTo(HaveOccurred())
			if settings != "" {
				req.Settings = json.RawMessage(settings)
			}
			resp, code, err := sdktest.RunProviderWithIO(context.Background(), p, req, nil, io.Discard)
			Expect(err).NotTo(HaveOccurred())
			failure := ""
			for _, result := range resp.Results {
				failure += result.Error
			}
			return sdktest.Response{ExitCode: code, Stderr: failure}
		}

		DescribeTable("runs the command when they are all there", func(settings string, args ...string) {
			Expect(run(sdk.CommandInstall, settings, append([]string{"tool"}, args...)...).ExitCode).To(BeZero())
			Expect(calls).To(Equal(1))
		},
			Entry("from the settings block", `{"account_id":"a"}`),
			Entry("from the settings block, whatever its case", `{"Account_ID":"a"}`),
			Entry("from a flag", "", "--account-id=a"),
			Entry("with nested sections complete", `{"account_id":"a","mirrors":[{"url":"u"}],"named":{"x":{"url":"u"}},"default":{"url":"u"}}`),
		)

		DescribeTable("refuses to run without one and names it", func(settings, missing string) {
			response := run(sdk.CommandInstall, settings, "tool")
			Expect(response.ExitCode).NotTo(BeZero())
			Expect(response.Stderr).To(ContainSubstring(`plugin sample is missing required setting "` + missing + `": set plugins.sample.` + missing))
			Expect(calls).To(BeZero())
		},
			Entry("no settings", "", "account_id"),
			Entry("null settings", `null`, "account_id"),
			Entry("a null value", `{"account_id":null}`, "account_id"),
			Entry("a null value under another spelling of the key", `{"ACCOUNT_ID":"a","account_id":null}`, "account_id"),
			Entry("a list entry", `{"account_id":"a","mirrors":[{"url":"u"},{}]}`, "mirrors[1].url"),
			Entry("a map entry", `{"account_id":"a","named":{"x":{}}}`, "named.x.url"),
			Entry("a nested section", `{"account_id":"a","default":{}}`, "default.url"),
			Entry("a nested section next to a null one under another spelling", `{"account_id":"a","DEFAULT":null,"default":{}}`, "default.url"),
			Entry("in a null list entry", `{"account_id":"a","mirrors":[null]}`, "mirrors[0].url"),
			Entry("in a null map entry", `{"account_id":"a","named":{"x":null}}`, "named.x.url"),
		)

		It("suggests the flag, for a command without items too", func() {
			response := run("sync", "")
			Expect(response.Stderr).To(ContainSubstring("or pass --account-id"))
			Expect(calls).To(BeZero())
		})

		DescribeTable("tells apart two settings that differ only in case", func(settings string, runs bool) {
			type twoCases struct {
				Lower string `json:"tag"`
				Upper string `json:"TAG" devex:"required"`
			}
			calls := 0
			p := sdk.NewProvider[sdk.PackagesItem, twoCases](sdk.PluginInfo{Name: "sample"})
			p.Handle(sdk.CommandInstall, func(context.Context, *sdk.CommandContext, []sdk.PackagesItem, twoCases) ([]sdk.Result, error) {
				calls++
				return []sdk.Result{{Item: "sample", Status: sdk.StatusInstalled}}, nil
			})
			req, err := sdk.RequestFromArgs(sdk.CommandInstall, []string{"tool"})
			Expect(err).NotTo(HaveOccurred())
			req.Settings = json.RawMessage(settings)
			_, _, err = sdktest.RunProviderWithIO(context.Background(), p, req, nil, io.Discard)
			Expect(err).NotTo(HaveOccurred())
			Expect(calls == 1).To(Equal(runs))
		},
			Entry("the required one", `{"TAG":"x"}`, true),
			Entry("both", `{"tag":"x","TAG":"x"}`, true),
			Entry("the other one", `{"tag":"x"}`, false),
			Entry("a key that could be either", `{"TaG":"x"}`, false),
			Entry("a null that could be either", `{"TAG":"x","TaG":null}`, false),
		)

		It("follows a schema the plugin writes itself", func() {
			check := func(schema, settings string) string {
				var section map[string]any
				Expect(json.Unmarshal([]byte(schema), &section)).To(Succeed())
				p := sdk.NewProvider[sdk.PackagesItem, map[string]any](sdk.PluginInfo{Name: "sample"})
				p.HandleSchema(func() map[string]any {
					return map[string]any{"properties": map[string]any{"settings": section}}
				})
				p.Handle(sdk.CommandInstall, func(context.Context, *sdk.CommandContext, []sdk.PackagesItem, map[string]any) ([]sdk.Result, error) {
					return []sdk.Result{{Item: "sample", Status: sdk.StatusInstalled}}, nil
				})
				req, err := sdk.RequestFromArgs(sdk.CommandInstall, []string{"tool"})
				Expect(err).NotTo(HaveOccurred())
				req.Settings = json.RawMessage(settings)
				resp, _, err := sdktest.RunProviderWithIO(context.Background(), p, req, nil, io.Discard)
				Expect(err).NotTo(HaveOccurred())
				failure := ""
				for _, result := range resp.Results {
					failure += result.Error
				}
				return failure
			}
			By("naming a required setting that properties doesn't describe")
			Expect(check(`{"type":"object","required":["token"]}`, `{}`)).To(ContainSubstring(`missing required setting "token"`))
			By("keeping the case of a key the handler gets in a map")
			Expect(check(`{"properties":{"token":{"type":"string"}},"required":["token"]}`, `{"TOKEN":"x"}`)).To(ContainSubstring(`"token"`))
			By("checking only undeclared settings against additionalProperties")
			entries := `{"properties":{"default":{"type":"object"}},"additionalProperties":{"type":"object","required":["url"]}}`
			Expect(check(entries, `{"default":{}}`)).To(BeEmpty())
			Expect(check(entries, `{"other":{}}`)).To(ContainSubstring(`"other.url"`))
			Expect(check(entries, `{"DEFAULT":{}}`)).To(ContainSubstring(`"DEFAULT.url"`))
		})

		It("still publishes the schema", func() {
			Expect(run(sdk.CommandSchema, "").ExitCode).To(BeZero())
		})
	})

	Describe("Decoding command-line requests", func() {
		type flagSettings struct {
			Detach bool   `json:"detach"`
			Tag    string `json:"tag"`
		}

		It("decodes inline true and false into bool settings and keeps strings", func() {
			p := sdk.NewProvider[sdk.PackagesItem, flagSettings](sdk.PluginInfo{Name: "flags"})
			var got []flagSettings
			p.Handle(sdk.CommandInstall, func(_ context.Context, _ *sdk.CommandContext, items []sdk.PackagesItem, s flagSettings) ([]sdk.Result, error) {
				got = append(got, s)
				return []sdk.Result{{Item: items[0].ID, Status: sdk.StatusInstalled}}, nil
			})
			for _, args := range [][]string{{"alpine", "--detach=false", "--tag=true"}, {"alpine", "--detach=true"}, {"alpine", "--detach"}} {
				req, err := sdk.RequestFromArgs(sdk.CommandInstall, args)
				Expect(err).NotTo(HaveOccurred())
				_, exitCode, err := sdktest.RunProviderWithIO(context.Background(), p, req, nil, io.Discard)
				Expect(err).NotTo(HaveOccurred())
				Expect(exitCode).To(Equal(0))
			}
			Expect(got).To(Equal([]flagSettings{{Detach: false, Tag: "true"}, {Detach: true}, {Detach: true}}))
		})

		It("follows encoding/json for embedded, recursive and shadowed settings", func() {
			type inner struct {
				Tag  bool `json:"tag"`
				Deep bool `json:"deep"`
			}
			type Recursive struct {
				*Recursive
				inner
				Tag    string `json:"tag"`
				Detach bool   `json:"detach"`
			}
			p := sdk.NewProvider[sdk.PackagesItem, Recursive](sdk.PluginInfo{Name: "nested"})
			var got Recursive
			p.Handle(sdk.CommandInstall, func(_ context.Context, _ *sdk.CommandContext, items []sdk.PackagesItem, s Recursive) ([]sdk.Result, error) {
				got = s
				return []sdk.Result{{Item: items[0].ID, Status: sdk.StatusInstalled}}, nil
			})
			req, err := sdk.RequestFromArgs(sdk.CommandInstall, []string{"alpine", "--detach=false", "--tag=true", "--deep=true"})
			Expect(err).NotTo(HaveOccurred())
			_, exitCode, err := sdktest.RunProviderWithIO(context.Background(), p, req, nil, io.Discard)
			Expect(err).NotTo(HaveOccurred())
			Expect(exitCode).To(Equal(0))
			Expect(got.Tag).To(Equal("true"))
			Expect(got.Detach).To(BeFalse())
			Expect(got.Deep).To(BeTrue())
		})

		It("converts only the key encoding/json matched to a bool field", func() {
			type caseSettings struct {
				Upper string `json:"TAG"`
				Lower bool   `json:"tag"`
			}
			p := sdk.NewProvider[sdk.PackagesItem, caseSettings](sdk.PluginInfo{Name: "cased"})
			var got caseSettings
			p.Handle(sdk.CommandInstall, func(_ context.Context, _ *sdk.CommandContext, items []sdk.PackagesItem, s caseSettings) ([]sdk.Result, error) {
				got = s
				return []sdk.Result{{Item: items[0].ID, Status: sdk.StatusInstalled}}, nil
			})
			req, err := sdk.RequestFromArgs(sdk.CommandInstall, []string{"alpine", "--TAG=true", "--tag=true"})
			Expect(err).NotTo(HaveOccurred())
			_, exitCode, err := sdktest.RunProviderWithIO(context.Background(), p, req, nil, io.Discard)
			Expect(err).NotTo(HaveOccurred())
			Expect(exitCode).To(Equal(0))
			Expect(got).To(Equal(caseSettings{Upper: "true", Lower: true}))
		})

		It("refuses an unsupported flag before running and converts a case-insensitive bool", func() {
			type upgradeSettings struct {
				Detach bool `json:"detach"`
			}
			p := sdk.NewProvider[sdk.PackagesItem, upgradeSettings](sdk.PluginInfo{Name: "strict"})
			var got []upgradeSettings
			p.Handle(sdk.CommandUpgrade, func(_ context.Context, _ *sdk.CommandContext, _ []sdk.PackagesItem, s upgradeSettings) ([]sdk.Result, error) {
				got = append(got, s)
				return nil, nil
			})
			req, err := sdk.RequestFromArgs(sdk.CommandUpgrade, []string{"--help"})
			Expect(err).NotTo(HaveOccurred())
			var stderr bytes.Buffer
			_, exitCode, err := sdktest.RunProviderWithIO(context.Background(), p, req, nil, &stderr)
			Expect(err).NotTo(HaveOccurred())
			Expect(exitCode).To(Equal(1))
			Expect(stderr.String()).To(ContainSubstring("unsupported flag --help"))
			Expect(got).To(BeEmpty())

			// Structured requests (setup actions, agents) keep extra keys working.
			structured := sdk.NewRequest(sdk.CommandUpgrade)
			structured.Settings = json.RawMessage(`{"config":{},"detach":true}`)
			_, exitCode, err = sdktest.RunProviderWithIO(context.Background(), p, structured, nil, io.Discard)
			Expect(err).NotTo(HaveOccurred())
			Expect(exitCode).To(Equal(0))
			Expect(got).To(Equal([]upgradeSettings{{Detach: true}}))

			// --dry-run is the request option, never a setting.
			dry, err := sdk.RequestFromArgs(sdk.CommandUpgrade, []string{"--dry-run"})
			Expect(err).NotTo(HaveOccurred())
			Expect(dry.Options.DryRun).To(BeTrue())
			Expect(dry.Settings).To(BeEmpty())

			req, err = sdk.RequestFromArgs(sdk.CommandUpgrade, []string{"--DETACH=false", "--detach"})
			Expect(err).NotTo(HaveOccurred())
			_, exitCode, err = sdktest.RunProviderWithIO(context.Background(), p, req, nil, io.Discard)
			Expect(err).NotTo(HaveOccurred())
			Expect(exitCode).To(Equal(0))
			Expect(got).To(HaveLen(2))
		})

		It("expands words after -- for pointer items and keeps them as a command for map items", func() {
			req, err := sdk.RequestFromArgs(sdk.CommandInstall, []string{"git", "--", "curl"})
			Expect(err).NotTo(HaveOccurred())
			pointer := sdk.NewProvider[*sdk.PackagesItem, struct{}](sdk.PluginInfo{Name: "pointer"})
			var ids []string
			pointer.Handle(sdk.CommandInstall, func(_ context.Context, _ *sdk.CommandContext, items []*sdk.PackagesItem, _ struct{}) ([]sdk.Result, error) {
				results := make([]sdk.Result, 0, len(items))
				for _, item := range items {
					ids = append(ids, item.ID)
					results = append(results, sdk.Result{Item: item.ID, Status: sdk.StatusInstalled})
				}
				return results, nil
			})
			_, exitCode, err := sdktest.RunProviderWithIO(context.Background(), pointer, req, nil, io.Discard)
			Expect(err).NotTo(HaveOccurred())
			Expect(exitCode).To(Equal(0))
			Expect(ids).To(Equal([]string{"git", "curl"}))

			dynamic := sdk.NewProvider[map[string]any, struct{}](sdk.PluginInfo{Name: "dynamic"})
			var command any
			dynamic.Handle(sdk.CommandInstall, func(_ context.Context, _ *sdk.CommandContext, items []map[string]any, _ struct{}) ([]sdk.Result, error) {
				command = items[0]["command"]
				return []sdk.Result{{Item: "git", Status: sdk.StatusInstalled}}, nil
			})
			_, exitCode, err = sdktest.RunProviderWithIO(context.Background(), dynamic, req, nil, io.Discard)
			Expect(err).NotTo(HaveOccurred())
			Expect(exitCode).To(Equal(0))
			Expect(command).To(Equal([]any{"curl"}))
		})

		It("decodes a null list setting as empty and --user=true as the user scope", func() {
			var list struct {
				Env sdk.StringList `json:"env"`
			}
			Expect(json.Unmarshal([]byte(`{"env":null}`), &list)).To(Succeed())
			Expect(list.Env).To(BeNil())
			req, err := sdk.RequestFromArgs(sdk.CommandInstall, []string{"https://example.com/install.sh", "--user=true"})
			Expect(err).NotTo(HaveOccurred())
			Expect(req.Options.Scope).To(Equal(string(sdk.ScopeUser)))
			req, err = sdk.RequestFromArgs(sdk.CommandInstall, []string{"https://example.com/install.sh", "--user=false"})
			Expect(err).NotTo(HaveOccurred())
			Expect(req.Options.Scope).To(BeEmpty())
		})

		It("treats words after -- as more operands for a provider whose items run no command", func() {
			p := sdk.NewProvider[sdk.PackagesItem, struct{}](sdk.PluginInfo{Name: "packages"})
			var got []string
			p.Handle(sdk.CommandInstall, func(_ context.Context, _ *sdk.CommandContext, items []sdk.PackagesItem, _ struct{}) ([]sdk.Result, error) {
				results := make([]sdk.Result, 0, len(items))
				for _, item := range items {
					got = append(got, item.Packages...)
					results = append(results, sdk.Result{Item: item.ID, Status: sdk.StatusInstalled})
				}
				return results, nil
			})
			req, err := sdk.RequestFromArgs(sdk.CommandInstall, []string{"git", "--", "curl", "-odd-name"})
			Expect(err).NotTo(HaveOccurred())
			_, exitCode, err := sdktest.RunProviderWithIO(context.Background(), p, req, nil, io.Discard)
			Expect(err).NotTo(HaveOccurred())
			Expect(exitCode).To(Equal(0))
			Expect(got).To(Equal([]string{"git", "curl", "-odd-name"}))
		})

		It("takes --scope and --dry-run as request options and refuses an unclear --dry-run", func() {
			req, err := sdk.RequestFromArgs(sdk.CommandInstall, []string{"git", "--scope=user", "--dry-run=TRUE"})
			Expect(err).NotTo(HaveOccurred())
			Expect(req.Options.Scope).To(Equal("user"))
			Expect(req.Options.DryRun).To(BeTrue())
			Expect(req.Settings).To(BeEmpty())
			for _, args := range [][]string{{"git", "--dry-run=maybe"}, {"git", "--dry-run=true", "--dry-run=true"}, {"git", "--dry-run=false", "--dry-run"}, {"git", "--dry_run=false", "--dry-run"}, {"git", "-dry-run", "--dry-run=false"}} {
				_, err := sdk.RequestFromArgs(sdk.CommandInstall, args)
				Expect(err).To(MatchError(ContainSubstring("--dry-run")), strings.Join(args, " "))
			}
			for _, args := range [][]string{{"git", "--scope"}, {"git", "--scope=usr"}, {"git", "--scope=user", "--scope=system"}, {"git", "-scope=bogus"}, {"git", "--scope=user", "-scope=system"}} {
				_, err := sdk.RequestFromArgs(sdk.CommandInstall, args)
				Expect(err).To(MatchError(ContainSubstring("--scope")), strings.Join(args, " "))
			}
		})

		It("omits the --dry-run value from parse errors", func() {
			for _, value := range []string{`S3cr3tTok`, `S3c"r3t\Tok`} {
				_, err := sdk.RequestFromArgs(sdk.CommandInstall, []string{"--dry-run=" + value, "x"})
				Expect(err).To(MatchError("invalid --dry-run value: use --dry-run or --dry-run=true|false"))
			}
		})

		It("refuses --user from providers without a user setting", func() {
			p := sdk.NewProvider[sdk.PackagesItem, struct{}](sdk.PluginInfo{Name: "scoped"})
			ran := false
			p.Handle(sdk.CommandInstall, func(_ context.Context, _ *sdk.CommandContext, items []sdk.PackagesItem, _ struct{}) ([]sdk.Result, error) {
				ran = true
				return []sdk.Result{{Item: items[0].ID, Status: sdk.StatusInstalled}}, nil
			})
			for _, args := range [][]string{{"git", "--user"}, {"git", "--scope=user", "--user=maybe"}} {
				req, err := sdk.RequestFromArgs(sdk.CommandInstall, args)
				Expect(err).NotTo(HaveOccurred())
				var stderr bytes.Buffer
				_, exitCode, err := sdktest.RunProviderWithIO(context.Background(), p, req, nil, &stderr)
				Expect(err).NotTo(HaveOccurred())
				Expect(exitCode).To(Equal(1), strings.Join(args, " "))
				Expect(stderr.String()).To(ContainSubstring("unsupported flag --user"))
			}
			Expect(ran).To(BeFalse())
		})
	})

	Describe("Results for every item", func() {
		It("reports a whole-request result under each item ID, or the fallback without items", func() {
			p := sdk.NewProvider[sdk.PackagesItem, struct{}](sdk.PluginInfo{Name: "batch"})
			p.Handle(sdk.CommandInstall, func(_ context.Context, cc *sdk.CommandContext, _ []sdk.PackagesItem, _ struct{}) ([]sdk.Result, error) {
				return cc.ItemResults("install", sdk.Result{Status: sdk.StatusInstalled}), nil
			})
			resp, err := sdktest.RunProvider(context.Background(), p, sdktest.NewRequest(sdk.CommandInstall).Item(sdk.PackagesItem{ID: "a"}).Item(sdk.PackagesItem{ID: "b"}).Build())
			Expect(err).NotTo(HaveOccurred())
			Expect(resp.Results).To(Equal([]sdk.Result{{Item: "a", Status: sdk.StatusInstalled}, {Item: "b", Status: sdk.StatusInstalled}}))
			resp, err = sdktest.RunProvider(context.Background(), p, sdktest.NewRequest(sdk.CommandInstall).Build())
			Expect(err).NotTo(HaveOccurred())
			Expect(resp.Results).To(Equal([]sdk.Result{{Item: "install", Status: sdk.StatusInstalled}}))
		})
	})

	Describe("Version refusal in both directions", func() {
		It("refuses on the plugin side when request api_version differs from provider version", func() {
			p := sdk.NewProvider[sdk.PackagesItem, struct{}](sdk.PluginInfo{Name: "strict-plugin"})
			ran := false
			p.Handle(sdk.CommandInstall, func(_ context.Context, _ *sdk.CommandContext, _ []sdk.PackagesItem, _ struct{}) ([]sdk.Result, error) {
				ran = true
				return nil, nil
			})

			for _, wrongVersion := range []int{0, 1, 99} {
				var stderr bytes.Buffer
				req := sdktest.NewRequest(sdk.CommandInstall).APIVersion(wrongVersion).Build()
				_, exitCode, err := sdktest.RunProviderWithIO(context.Background(), p, req, nil, &stderr)
				Expect(err).NotTo(HaveOccurred())
				Expect(exitCode).To(Equal(1))
				Expect(ran).To(BeFalse())
				Expect(stderr.String()).To(ContainSubstring("requires protocol API version 2"))
			}
		})

		It("refuses on the CLI side when a plugin advertises a newer api_version", func() {
			if runtime.GOOS == "windows" {
				Skip("POSIX executable fixtures")
			}
			root := GinkgoT().TempDir()
			marker := filepath.Join(root, "ran")
			source := filepath.Join(root, "source")
			script := "#!/bin/sh\nif [ \"$1\" = --plugin-info ]; then\n echo '{\"api_version\":99,\"name\":\"future\",\"version\":\"3.0.0\"}'\n exit 0\nfi\ntouch " + marker + "\n"
			Expect(os.WriteFile(source, []byte(script), 0o700)).To(Succeed())

			manager := sdk.NewExecutableManager(filepath.Join(root, "plugins"))
			Expect(manager.InstallPlugin(source, "future")).To(Succeed())

			_, err := manager.Run(context.Background(), "future", sdk.NewRequest(sdk.CommandInstall), sdk.PluginRunOptions{})
			var versionErr *sdk.PluginAPIVersionError
			Expect(errors.As(err, &versionErr)).To(BeTrue())
			Expect(versionErr.IsTooNew()).To(BeTrue())
			Expect(err.Error()).To(ContainSubstring("upgrade devex"))
			Expect(marker).NotTo(BeAnExistingFile())
		})

		It("refuses on the CLI side when a plugin advertises an outdated or missing api_version", func() {
			if runtime.GOOS == "windows" {
				Skip("POSIX executable fixtures")
			}
			root := GinkgoT().TempDir()
			marker := filepath.Join(root, "ran")
			source := filepath.Join(root, "source")
			script := "#!/bin/sh\nif [ \"$1\" = --plugin-info ]; then\n echo '{\"name\":\"legacy\",\"version\":\"1.0.0\"}'\n exit 0\nfi\ntouch " + marker + "\n"
			Expect(os.WriteFile(source, []byte(script), 0o700)).To(Succeed())

			manager := sdk.NewExecutableManager(filepath.Join(root, "plugins"))
			Expect(manager.InstallPlugin(source, "legacy")).To(Succeed())

			_, err := manager.Run(context.Background(), "legacy", sdk.NewRequest(sdk.CommandInstall), sdk.PluginRunOptions{})
			var versionErr *sdk.PluginAPIVersionError
			Expect(errors.As(err, &versionErr)).To(BeTrue())
			Expect(versionErr.IsOutdated()).To(BeTrue())
			Expect(err.Error()).To(ContainSubstring("devex plugin update legacy"))
			Expect(marker).NotTo(BeAnExistingFile())
		})
	})

	Describe("Transport permissions, cleanup, non-zero fallback, and elevation", func() {
		It("creates a 0700 run dir with 0600 request and response files and removes them on success, error, and cancel", func() {
			if runtime.GOOS == "windows" {
				Skip("POSIX file permissions and shell fixtures")
			}
			tmpRoot := GinkgoT().TempDir()
			pluginDir := GinkgoT().TempDir()
			recordFile := filepath.Join(pluginDir, "observed.txt")
			GinkgoT().Setenv("TMPDIR", tmpRoot)

			makePlugin := func(name, body string) string {
				p := filepath.Join(pluginDir, name+".sh")
				script := "#!/bin/sh\nREQ=\"$2\"\nRESP=\"$4\"\nDIR=$(dirname \"$REQ\")\n" +
					"for f in \"$DIR\" \"$REQ\" \"$RESP\"; do ls -ld \"$f\" | cut -c1-10; done > " + recordFile + "\n" +
					body + "\n"
				Expect(os.WriteFile(p, []byte(script), 0o700)).To(Succeed())
				return p
			}

			// 1. Success path
			okBin := makePlugin("ok", `printf '%s\n' '{"type":"result","item":"git","status":"installed"}' >> "$RESP"`)
			item, err := sdk.MarshalItem(sdk.PackagesItem{ID: "git", Packages: []string{"git"}})
			Expect(err).NotTo(HaveOccurred())
			resp, err := sdk.RunBinary(context.Background(), okBin, sdk.Request{Command: sdk.CommandInstall, Items: []json.RawMessage{item}}, nil, sdk.PluginRunOptions{})
			Expect(err).NotTo(HaveOccurred())
			Expect(resp.Results).To(HaveLen(1))
			observed, err := os.ReadFile(recordFile)
			Expect(err).NotTo(HaveOccurred())
			Expect(strings.Split(strings.TrimSpace(string(observed)), "\n")).To(Equal([]string{"drwx------", "-rw-------", "-rw-------"}))
			entries, err := os.ReadDir(tmpRoot)
			Expect(err).NotTo(HaveOccurred())
			Expect(entries).To(BeEmpty())

			// 2. Non-zero exit without writing results synthesizes failed items with stderr tail and cleans up
			failBin := makePlugin("fail", `echo "fatal apt lock error" >&2; exit 2`)
			failResp, failErr := sdk.RunBinary(context.Background(), failBin, sdk.Request{Command: sdk.CommandInstall, Items: []json.RawMessage{item}}, nil, sdk.PluginRunOptions{})
			Expect(failErr).To(HaveOccurred())
			Expect(failResp.Results).To(HaveLen(1))
			Expect(failResp.Results[0].Item).To(Equal("git"))
			Expect(failResp.Results[0].Status).To(Equal(sdk.StatusFailed))
			Expect(failResp.Results[0].Error).To(ContainSubstring("fatal apt lock error"))
			Expect(failErr).To(MatchError(sdk.ErrNoPluginResults))

			// 2a. A non-zero exit after reporting a result is not marked as "no results"
			partialBin := makePlugin("partial", `printf '%s\n' '{"type":"result","item":"git","status":"failed","error":"boom"}' >> "$RESP"; exit 1`)
			_, partialErr := sdk.RunBinary(context.Background(), partialBin, sdk.Request{Command: sdk.CommandInstall, Items: []json.RawMessage{item}}, nil, sdk.PluginRunOptions{})
			Expect(partialErr).To(HaveOccurred())
			Expect(errors.Is(partialErr, sdk.ErrNoPluginResults)).To(BeFalse())
			entries, err = os.ReadDir(tmpRoot)
			Expect(err).NotTo(HaveOccurred())
			Expect(entries).To(BeEmpty())

			// 2b. Exit 0 without a result for an item reports that item failed
			silentBin := makePlugin("silent", `exit 0`)
			silentResp, silentErr := sdk.RunBinary(context.Background(), silentBin, sdk.Request{Command: sdk.CommandInstall, Items: []json.RawMessage{item}}, nil, sdk.PluginRunOptions{})
			Expect(silentErr).To(MatchError(ContainSubstring("without reporting a result")))
			Expect(silentResp.Results).To(HaveLen(1))
			Expect(silentResp.Results[0].Item).To(Equal("git"))
			Expect(silentResp.Results[0].Status).To(Equal(sdk.StatusFailed))

			// 3. Context cancellation cleans up the run directory
			slowBin := makePlugin("slow", `sleep 5`)
			ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
			defer cancel()
			_, cancelErr := sdk.RunBinary(ctx, slowBin, sdk.Request{Command: sdk.CommandInstall, Items: []json.RawMessage{item}}, nil, sdk.PluginRunOptions{})
			Expect(cancelErr).To(MatchError(context.DeadlineExceeded))
			entries, err = os.ReadDir(tmpRoot)
			Expect(err).NotTo(HaveOccurred())
			Expect(entries).To(BeEmpty())
		})

		It("builds the right ExecutionRequest under privilege elevation and preserves transport paths", func() {
			if runtime.GOOS == "windows" {
				Skip("POSIX executable fixtures")
			}
			origResolver, origAdapter := sdk.NewPrivilegeResolver, sdk.DefaultPrivilegeAdapter
			DeferCleanup(func() {
				sdk.NewPrivilegeResolver = origResolver
				sdk.DefaultPrivilegeAdapter = origAdapter
			})

			sdk.NewPrivilegeResolver = func() sdk.PrivilegeResolver {
				return sdk.PrivilegeResolver{
					Elevated: false,
					CurrentUser: func() (*user.User, error) {
						return &user.User{Username: "alice", Uid: "1000", Gid: "1000", HomeDir: GinkgoT().TempDir()}, nil
					},
					LookupUser: func(string) (*user.User, error) {
						return &user.User{Username: "alice", Uid: "1000", Gid: "1000", HomeDir: GinkgoT().TempDir()}, nil
					},
					Getenv: func(string) string { return "" },
				}
			}

			var capturedInode os.FileInfo
			var afterInode os.FileInfo
			adapter := &recordingPrivilegeAdapter{
				fn: func(_ context.Context, plan sdk.ExecutionPlan, _ sdk.OperationIO) error {
					Expect(plan.Elevate).To(BeTrue())
					Expect(plan.Args).To(HaveLen(4))
					Expect(plan.Args[0]).To(Equal("--request"))
					Expect(plan.Args[2]).To(Equal("--response"))
					reqPath, respPath := plan.Args[1], plan.Args[3]
					// Verify request file is readable and contains the request.
					data, err := os.ReadFile(reqPath)
					Expect(err).NotTo(HaveOccurred())
					Expect(string(data)).To(ContainSubstring(`"scope":"machine"`))
					// Record inode before plugin opens response file without O_CREATE.
					capturedInode, err = os.Stat(respPath)
					Expect(err).NotTo(HaveOccurred())
					f, err := os.OpenFile(respPath, os.O_WRONLY|os.O_APPEND, 0)
					Expect(err).NotTo(HaveOccurred())
					_, err = f.WriteString(`{"type":"result","item":"docker","status":"installed"}` + "\n")
					Expect(err).NotTo(HaveOccurred())
					Expect(f.Close()).To(Succeed())
					afterInode, err = os.Stat(respPath)
					Expect(err).NotTo(HaveOccurred())
					return nil
				},
			}
			sdk.DefaultPrivilegeAdapter = adapter

			root := GinkgoT().TempDir()
			pluginPath := filepath.Join(root, "devex-plugin-winget")
			infoJSON := `{"api_version":2,"name":"winget","version":"1.0.0","commands":[{"name":"install","privilege":{"scope":"user"},"scope_privileges":{"machine":{"scope":"system"}}}]}`
			script := "#!/bin/sh\nif [ \"$1\" = --plugin-info ]; then echo '" + infoJSON + "'; exit 0; fi\n"
			Expect(os.WriteFile(pluginPath, []byte(script), 0o700)).To(Succeed())

			manager := sdk.NewExecutableManager(root)
			req := sdktest.NewRequest(sdk.CommandInstall).
				Scope("machine").
				Item(sdk.PackagesItem{ID: "docker", Packages: []string{"Docker.DockerDesktop"}}).
				Build()

			resp, err := manager.Run(context.Background(), "winget", req, sdk.PluginRunOptions{})
			Expect(err).NotTo(HaveOccurred())
			Expect(adapter.plans).To(HaveLen(1))
			Expect(adapter.plans[0].Privilege.Scope).To(Equal(sdk.ScopeSystem))
			Expect(os.SameFile(capturedInode, afterInode)).To(BeTrue())
			Expect(resp.Results).To(HaveLen(1))
			Expect(resp.Results[0].Status).To(Equal(sdk.StatusInstalled))
		})
	})

	Describe("ParseFlagArgs", func() {
		It("converts CLI flags into underscore-keyed settings, positional args, and scope", func() {
			settings, pos, scope := sdk.ParseFlagArgs([]string{
				"--add-user",
				"--name=Alice Smith",
				"--scope=machine",
				"--expected-plan=abc123",
				"--dry-run",
				"--",
				"--literal-arg",
				"pkg1",
			})
			Expect(settings).To(Equal(map[string]any{
				"add_user":      true,
				"name":          "Alice Smith",
				"scope":         "machine",
				"expected_plan": "abc123",
				"dry_run":       true,
			}))
			Expect(pos).To(Equal([]string{"--literal-arg", "pkg1"}))
			Expect(scope).To(Equal("machine"))
		})

		It("keeps inline short-flag values and every value of a repeated flag", func() {
			settings, pos, _ := sdk.ParseFlagArgs([]string{
				"--name=postgres16", "--restart=unless-stopped", "-p=127.0.0.1:5432:5432",
				"-e=POSTGRES_HOST_AUTH_METHOD=trust", "-e=PGDATA=/data", "-d", "-d",
			})
			Expect(pos).To(BeEmpty())
			Expect(settings).To(HaveKeyWithValue("name", "postgres16"))
			Expect(settings).To(HaveKeyWithValue("restart", "unless-stopped"))
			Expect(settings).To(HaveKeyWithValue("p", "127.0.0.1:5432:5432"))
			Expect(settings).To(HaveKeyWithValue("e", []any{"POSTGRES_HOST_AUTH_METHOD=trust", "PGDATA=/data"}))
			Expect(settings).To(HaveKeyWithValue("d", true))
		})

		It("keeps the word after a bare flag positional", func() {
			settings, pos, scope := sdk.ParseFlagArgs([]string{"--cask", "docker", "git", "--scope=user", "--verbose"})
			Expect(settings).To(Equal(map[string]any{
				"cask":    true,
				"scope":   "user",
				"verbose": true,
			}))
			Expect(pos).To(Equal([]string{"docker", "git"}))
			Expect(scope).To(Equal("user"))
		})

		It("gives the command after -- to the last item", func() {
			req, err := sdk.RequestFromArgs(sdk.CommandInstall, []string{"ghcr.io/mlflow/mlflow:v3", "--name=mlflow", "--", "mlflow", "server", "--host", "0.0.0.0"})
			Expect(err).NotTo(HaveOccurred())
			Expect(req.Items).To(HaveLen(1))
			var item struct {
				ID      string   `json:"id"`
				Command []string `json:"command"`
			}
			Expect(json.Unmarshal(req.Items[0], &item)).To(Succeed())
			Expect(item.ID).To(Equal("ghcr.io/mlflow/mlflow:v3"))
			Expect(item.Command).To(Equal([]string{"mlflow", "server", "--host", "0.0.0.0"}))
			Expect(string(req.Settings)).To(Equal(`{"name":"mlflow"}`))

			// Before any operand, "--" only ends the flags.
			req, err = sdk.RequestFromArgs(sdk.CommandUninstall, []string{"--purge", "--", "-odd-name"})
			Expect(err).NotTo(HaveOccurred())
			Expect(req.Items).To(HaveLen(1))
			Expect(string(req.Items[0])).To(ContainSubstring(`"id":"-odd-name"`))
			Expect(string(req.Items[0])).NotTo(ContainSubstring("command"))
		})

		It("decodes a list setting given once or repeated", func() {
			var settings struct {
				Env sdk.StringList `json:"env"`
			}
			Expect(json.Unmarshal([]byte(`{"env":"A=1"}`), &settings)).To(Succeed())
			Expect(settings.Env).To(Equal(sdk.StringList{"A=1"}))
			Expect(json.Unmarshal([]byte(`{"env":["A=1","B=2"]}`), &settings)).To(Succeed())
			Expect(settings.Env).To(Equal(sdk.StringList{"A=1", "B=2"}))
		})

		It("selects the user scope from a bare --user and keeps the setting", func() {
			settings, pos, scope := sdk.ParseFlagArgs([]string{"--user", "https://example.com/install.sh"})
			Expect(settings).To(Equal(map[string]any{"user": true}))
			Expect(pos).To(Equal([]string{"https://example.com/install.sh"}))
			Expect(scope).To(Equal("user"))
		})
	})
})

var _ = Describe("Item conversion protocol", func() {
	It("rejects a nil converter", func(ctx SpecContext) {
		provider := sdk.NewProvider[sdk.PackagesItem, struct{}](sdk.PluginInfo{})
		Expect(provider.HandleItemFromOperand(nil)).To(BeIdenticalTo(provider))
		req, err := sdk.RequestFromArgs(sdk.CommandItemFromOperand, []string{"widget"})
		Expect(err).NotTo(HaveOccurred())
		_, err = provider.ExecuteRequest(ctx, req, nil)
		Expect(err).To(MatchError(ContainSubstring("converter")))
	})

	It("rejects missing, empty and multiple operands before conversion", func(ctx SpecContext) {
		provider := sdk.NewProvider[sdk.PackagesItem, struct{}](sdk.PluginInfo{})
		provider.HandleItemFromOperand(func(string) (any, error) { Fail("unexpected conversion"); return nil, nil })
		for _, args := range [][]string{nil, {""}, {"one", "two"}} {
			req, err := sdk.RequestFromArgs(sdk.CommandItemFromOperand, args)
			Expect(err).NotTo(HaveOccurred())
			_, err = provider.ExecuteRequest(ctx, req, nil)
			Expect(err).To(MatchError(ContainSubstring("operand")))
		}
	})
	It("propagates an unencodable provider item", func(ctx SpecContext) {
		provider := sdk.NewProvider[sdk.PackagesItem, struct{}](sdk.PluginInfo{})
		provider.HandleItemFromOperand(func(string) (any, error) { return make(chan int), nil })
		req, err := sdk.RequestFromArgs(sdk.CommandItemFromOperand, []string{"widget"})
		Expect(err).NotTo(HaveOccurred())
		_, err = provider.ExecuteRequest(ctx, req, nil)
		Expect(err).To(MatchError(ContainSubstring("marshal provider item")))
	})
})
