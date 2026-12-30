package main_test

import (
	"context"
	"fmt"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	sdk "github.com/jameswlane/devex/packages/plugin-sdk"
	"github.com/jameswlane/devex/packages/plugin-sdk/sdktest"
	main "github.com/jameswlane/devex/packages/tool-git"
)

type defaultSetting struct {
	key   string
	value string
}

var recommendedSettings = []defaultSetting{
	{key: "init.defaultBranch", value: "main"},
	{key: "core.editor", value: "vim"},
	{key: "color.ui", value: "auto"},
	{key: "pull.rebase", value: "false"},
	{key: "push.default", value: "simple"},
	{key: "credential.helper", value: "cache --timeout=3600"},
	{key: "merge.conflictstyle", value: "diff3"},
	{key: "diff.colorMoved", value: "default"},
	{key: "fetch.prune", value: "true"},
}

var _ = Describe("Global Git configuration", func() {
	var (
		plugin   *main.GitPlugin
		recorder *sdktest.Recorder
	)

	BeforeEach(func() {
		plugin = main.NewGitPlugin()
		recorder = sdktest.NewRecorder(GinkgoT(), "git")
	})

	identityCalls := func() []sdktest.Call {
		return []sdktest.Call{
			{Args: []string{"config", "--global", "user.name", "N"}},
			{Args: []string{"config", "--global", "user.email", "E"}},
		}
	}

	scriptSettings := func(settings []defaultSetting, existing map[string]string) {
		for _, setting := range settings {
			response := sdktest.Response{ExitCode: 1}
			if value, ok := existing[setting.key]; ok {
				response = sdktest.Response{Stdout: value + "\n"}
			}
			recorder.Script("git", []string{"config", "--global", "--includes", "--get", setting.key}, response)
		}
	}

	expectedDefaultCalls := func(settings []defaultSetting, existing map[string]string) []sdktest.Call {
		calls := identityCalls()
		for _, setting := range settings {
			calls = append(calls, sdktest.Call{Args: []string{"config", "--global", "--includes", "--get", setting.key}})
			if _, ok := existing[setting.key]; !ok {
				calls = append(calls, sdktest.Call{Args: []string{"config", "--global", setting.key, setting.value}})
			}
		}
		return calls
	}

	Describe("config", func() {
		It("sets only the requested user identity by default", func() {
			req := sdktest.NewRequest("config").
				Settings(main.GitSettings{Name: "N", Email: "E"}).
				Build()
			_, err := sdktest.RunProvider(context.Background(), plugin, req)
			Expect(err).NotTo(HaveOccurred())
			Expect(recorder.Calls("git")).To(Equal(identityCalls()))
		})

		It("applies only missing recommended settings with defaults", func() {
			existing := map[string]string{"core.editor": "nano"}
			scriptSettings(recommendedSettings, existing)

			req := sdktest.NewRequest("config").
				Settings(main.GitSettings{Name: "N", Email: "E", Defaults: true}).
				Build()
			output := sdktest.CaptureStdout(GinkgoT(), func() {
				_, err := sdktest.RunProvider(context.Background(), plugin, req)
				Expect(err).NotTo(HaveOccurred())
			})

			Expect(recorder.Calls("git")).To(ConsistOf(expectedDefaultCalls(recommendedSettings, existing)))
			Expect(output).To(ContainSubstring("Set init.defaultBranch"))
			Expect(output).To(ContainSubstring("Kept core.editor"))
		})
	})

	It("never overwrites a setting Git cannot read as a single unset value", func() {
		scriptSettings(recommendedSettings, nil)
		// Several credential helpers: --get exits 2.
		recorder.Script("git", []string{"config", "--global", "--includes", "--get", "credential.helper"}, sdktest.Response{ExitCode: 2})

		req := sdktest.NewRequest("config").
			Settings(main.GitSettings{Name: "N", Email: "E", Defaults: true}).
			Build()
		output := sdktest.CaptureStdout(GinkgoT(), func() {
			_, err := sdktest.RunProvider(context.Background(), plugin, req)
			Expect(err).NotTo(HaveOccurred())
		})

		for _, call := range recorder.Calls("git") {
			Expect(call.Args).NotTo(Equal([]string{"config", "--global", "credential.helper", "cache --timeout=3600"}))
		}
		Expect(output).To(ContainSubstring("Kept credential.helper"))
	})

	DescribeTable("fails and names each default Git refused, but not one the user has",
		func(command string) {
			scriptSettings(recommendedSettings, map[string]string{"core.editor": "nano"})
			for _, setting := range recommendedSettings {
				if setting.key != "fetch.prune" {
					recorder.Script("git", []string{"config", "--global", setting.key, setting.value}, sdktest.Response{ExitCode: 255})
				}
			}

			req := sdktest.NewRequest(command).
				Settings(main.GitSettings{Name: "N", Aliases: map[string]string{"st": "status"}, Defaults: true}).
				Build()
			recorder.Script("git", []string{"config", "--global", "--includes", "--get", "alias.st"}, sdktest.Response{ExitCode: 1})
			resp, err := sdktest.RunProvider(context.Background(), plugin, req)

			refused := "Git defaults not set: color.ui, credential.helper, diff.colorMoved, init.defaultBranch, merge.conflictstyle, pull.rebase, push.default: exit status 255"
			Expect(err).To(MatchError(ContainSubstring(refused)))
			Expect(resp.Results).To(HaveLen(1))
			Expect(resp.Results[0].Status).To(Equal(sdk.StatusFailed))
			Expect(resp.Results[0].Error).To(Equal(refused))
			for _, change := range resp.Results[0].Changes {
				Expect(change.Name).NotTo(Equal("defaults"))
			}
			if command == "setup" {
				// What setup did set can still be undone.
				Expect(string(resp.Results[0].Data)).To(ContainSubstring(`"key":"alias.st"`))
			}
		},
		Entry(nil, "config"),
		Entry(nil, "setup"),
	)

	It("fails when Git can't read the configuration", func() {
		scriptSettings(recommendedSettings, nil)
		recorder.Script("git", []string{"config", "--global", "--includes", "--get", "color.ui"}, sdktest.Response{ExitCode: 128})

		req := sdktest.NewRequest("config").Settings(main.GitSettings{Name: "N", Defaults: true}).Build()
		_, err := sdktest.RunProvider(context.Background(), plugin, req)
		Expect(err).To(MatchError(ContainSubstring("Git defaults not set: color.ui: read color.ui before setting it: exit status 128")))
	})

	Describe("setup", func() {
		It("sets only the requested user identity by default", func() {
			req := sdktest.NewRequest("setup").
				Settings(map[string]any{
					"name": "N", "email": "E",
				}).Build()
			_, err := sdktest.RunProvider(context.Background(), plugin, req)
			Expect(err).NotTo(HaveOccurred())
			Expect(recorder.Calls("git")).To(Equal(identityCalls()))
		})

		It("applies only missing recommended settings with defaults", func() {
			existing := map[string]string{"core.editor": "nano"}
			scriptSettings(recommendedSettings, existing)

			req := sdktest.NewRequest("setup").
				Settings(map[string]any{
					"defaults": true,
					"name":     "N", "email": "E",
				}).Build()
			output := sdktest.CaptureStdout(GinkgoT(), func() {
				_, err := sdktest.RunProvider(context.Background(), plugin, req)
				Expect(err).NotTo(HaveOccurred())
			})

			Expect(recorder.Calls("git")).To(ConsistOf(expectedDefaultCalls(recommendedSettings, existing)))
			Expect(output).To(ContainSubstring("Set init.defaultBranch"))
			Expect(output).To(ContainSubstring("Kept core.editor"))
		})
	})

	Describe("aliases", func() {
		It("does not install recommended aliases without defaults", func() {
			output := sdktest.CaptureStdout(GinkgoT(), func() {
				_, err := sdktest.RunProvider(context.Background(), plugin, sdktest.NewRequest("aliases").Build())
				Expect(err).NotTo(HaveOccurred())
			})
			Expect(recorder.Calls("git")).To(BeEmpty())
			Expect(output).To(ContainSubstring("aliases --defaults"))
		})

		It("installs only missing recommended aliases with defaults", func() {
			aliases := plugin.GetGitAliases()
			settings := make([]defaultSetting, 0, len(aliases))
			for alias, command := range aliases {
				settings = append(settings, defaultSetting{key: fmt.Sprintf("alias.%s", alias), value: command})
			}
			existing := map[string]string{"alias.st": "status --short"}
			scriptSettings(settings, existing)

			req := sdktest.NewRequest("aliases").
				Settings(main.GitSettings{Defaults: true}).
				Build()
			output := sdktest.CaptureStdout(GinkgoT(), func() {
				_, err := sdktest.RunProvider(context.Background(), plugin, req)
				Expect(err).NotTo(HaveOccurred())
			})

			expected := expectedDefaultCalls(settings, existing)
			Expect(recorder.Calls("git")).To(ConsistOf(expected[len(identityCalls()):]))
			Expect(output).To(ContainSubstring("Set alias.co"))
			Expect(output).To(ContainSubstring("Kept alias.st"))
		})

		It("keeps existing aliases and still applies the recommended set when custom aliases are configured with defaults", func() {
			aliases := plugin.GetGitAliases()
			settings := make([]defaultSetting, 0, len(aliases))
			for alias, command := range aliases {
				settings = append(settings, defaultSetting{key: fmt.Sprintf("alias.%s", alias), value: command})
			}
			existing := map[string]string{"alias.st": "my-status"}
			scriptSettings(settings, existing)
			recorder.Script("git", []string{"config", "--global", "--includes", "--get", "alias.sw"}, sdktest.Response{ExitCode: 1})

			req := sdktest.NewRequest("aliases").
				Settings(main.GitSettings{Defaults: true, Aliases: map[string]string{"st": "status -sb", "sw": "switch", "lg": "log --oneline"}}).
				Build()
			output := sdktest.CaptureStdout(GinkgoT(), func() {
				_, err := sdktest.RunProvider(context.Background(), plugin, req)
				Expect(err).NotTo(HaveOccurred())
			})

			calls := recorder.Calls("git")
			Expect(calls).NotTo(ContainElement(sdktest.Call{Args: []string{"config", "--global", "alias.st", "status -sb"}}))
			Expect(calls).NotTo(ContainElement(sdktest.Call{Args: []string{"config", "--global", "alias.st", "status"}}))
			Expect(calls).To(ContainElement(sdktest.Call{Args: []string{"config", "--global", "alias.sw", "switch"}}))
			Expect(calls).To(ContainElement(sdktest.Call{Args: []string{"config", "--global", "alias.co", "checkout"}}))
			// Custom aliases go first, so a missing name gets the custom value
			// (real Git then reports it set when the recommended pass checks).
			var lgWrites [][]string
			for _, call := range calls {
				if len(call.Args) == 4 && call.Args[2] == "alias.lg" {
					lgWrites = append(lgWrites, call.Args)
				}
			}
			Expect(lgWrites).NotTo(BeEmpty())
			Expect(lgWrites[0]).To(Equal([]string{"config", "--global", "alias.lg", "log --oneline"}))
			Expect(output).To(ContainSubstring("Kept alias.st"))
			Expect(output).To(ContainSubstring("Set alias.co"))
		})

		It("fails and names each recommended alias Git refused", func() {
			recorder.Fallback("git", sdktest.Response{ExitCode: 1})
			recorder.Script("git", []string{"config", "--global", "--includes", "--get", "alias.st"}, sdktest.Response{Stdout: "status -sb\n"})
			recorder.Script("git", []string{"config", "--global", "alias.co", "checkout"}, sdktest.Response{})

			req := sdktest.NewRequest("aliases").Settings(main.GitSettings{Defaults: true}).Build()
			resp, err := sdktest.RunProvider(context.Background(), plugin, req)

			Expect(err).To(MatchError(ContainSubstring("Git aliases not set: assume, assumed, br, ci, cl, cp,")))
			Expect(resp.Results).To(HaveLen(1))
			result := resp.Results[0]
			Expect(result.Item).To(Equal("aliases"))
			Expect(result.Status).To(Equal(sdk.StatusFailed))
			Expect(result.Error).NotTo(ContainSubstring(" st,"))
			Expect(result.Changes).To(Equal([]sdk.Change{{Kind: "git-alias", Action: "set", Name: "alias.co"}}))
		})

		It("sets configured custom aliases as given without defaults", func() {
			req := sdktest.NewRequest("aliases").
				Settings(main.GitSettings{Aliases: map[string]string{"st": "status -sb"}}).
				Build()
			_, err := sdktest.RunProvider(context.Background(), plugin, req)
			Expect(err).NotTo(HaveOccurred())
			Expect(recorder.Calls("git")).To(Equal([]sdktest.Call{{Args: []string{"config", "--global", "alias.st", "status -sb"}}}))
		})
	})

	Describe("command metadata", func() {
		It("advertises the defaults opt-in for every recommended-settings command", func() {
			commands := make(map[string]map[string]string)
			for _, command := range plugin.Info().Commands {
				commands[command.Name] = command.Flags
			}
			for _, name := range []string{"config", "setup", "aliases"} {
				Expect(commands[name]).To(HaveKey("defaults"), name)
			}
		})
	})
})
