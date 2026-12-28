package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"time"

	sdk "github.com/jameswlane/devex/packages/plugin-sdk"
	"github.com/jameswlane/devex/packages/plugin-sdk/sdktest"
	"github.com/jameswlane/devex/packages/plugin-sdk/sdktest/testhost"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

var _ = Describe("Managed entry ownership", func() {
	var (
		home string
	)

	BeforeEach(func() {
		home = GinkgoT().TempDir()
	})

	apply := func(env Env, spec Spec) error {
		var out bytes.Buffer
		_, err := sdktest.RunProvider(context.Background(), NewAgentsPluginWithDeps(env, &out), buildAgentRequest("apply", spec, false))
		return err
	}

	It("keeps a Claude rule the user already had when DevEx stops declaring it", func() {
		env := newTestEnv(home, nil, "claude")
		settings := filepath.Join(home, ".claude", "settings.json")
		Expect(os.MkdirAll(filepath.Dir(settings), 0o700)).To(Succeed())
		Expect(os.WriteFile(settings, []byte("{\n  \"permissions\": {\n    \"allow\": [\n      \"Bash(git status *)\"\n    ]\n  }\n}\n"), 0o600)).To(Succeed())

		Expect(apply(env, Spec{Agents: []AgentSpec{{Name: AgentClaude, AllowedCommands: []string{"git status", "go test"}}}})).To(Succeed())
		Expect(apply(env, Spec{Agents: []AgentSpec{{Name: AgentClaude, AllowedCommands: []string{"make"}}}})).To(Succeed())

		data, err := os.ReadFile(settings)
		Expect(err).NotTo(HaveOccurred())
		Expect(string(data)).To(ContainSubstring(`"Bash(git status *)"`))
		Expect(string(data)).NotTo(ContainSubstring(`"Bash(go test *)"`))
		Expect(string(data)).To(ContainSubstring(`"Bash(make *)"`))
	})

	It("keeps an OpenCode rule the user already had when DevEx stops declaring it", func() {
		env := newTestEnv(home, nil, "opencode")
		config := filepath.Join(home, ".config", "opencode", "opencode.json")
		Expect(os.MkdirAll(filepath.Dir(config), 0o700)).To(Succeed())
		Expect(os.WriteFile(config, []byte(`{"permissions": [{"action": "shell", "resource": "git status *", "effect": "allow"}]}`), 0o600)).To(Succeed())

		Expect(apply(env, Spec{Agents: []AgentSpec{{Name: AgentOpenCode, AllowedCommands: []string{"git status", "go test"}}}})).To(Succeed())
		Expect(apply(env, Spec{Agents: []AgentSpec{{Name: AgentOpenCode, AllowedCommands: []string{"make"}}}})).To(Succeed())

		data, err := os.ReadFile(config)
		Expect(err).NotTo(HaveOccurred())
		Expect(string(data)).To(ContainSubstring(`"git status *"`))
		Expect(string(data)).NotTo(ContainSubstring(`"go test *"`))
		Expect(string(data)).To(ContainSubstring(`"make *"`))
	})

	It("still removes DevEx entries after an apply failed part-way through", func() {
		if runtime.GOOS == "windows" || os.Geteuid() == 0 {
			Skip("needs POSIX directory permissions enforced for the current user")
		}
		env := newTestEnv(home, nil, "claude", "gemini")
		geminiDir := filepath.Join(home, ".gemini")
		Expect(os.MkdirAll(geminiDir, 0o700)).To(Succeed())
		Expect(os.Chmod(geminiDir, 0o500)).To(Succeed())
		DeferCleanup(func() { _ = os.Chmod(geminiDir, 0o700) })

		withCommands := Spec{Agents: []AgentSpec{
			{Name: AgentClaude, AllowedCommands: []string{"go test"}},
			{Name: AgentGemini, AllowedCommands: []string{"go test"}},
		}}
		Expect(apply(env, withCommands)).To(HaveOccurred())
		Expect(os.Chmod(geminiDir, 0o700)).To(Succeed())

		Expect(apply(env, Spec{Agents: []AgentSpec{{Name: AgentClaude}, {Name: AgentGemini}}})).To(Succeed())
		data, err := os.ReadFile(filepath.Join(home, ".claude", "settings.json"))
		Expect(err).NotTo(HaveOccurred())
		Expect(string(data)).NotTo(ContainSubstring("go test"))
	})

	It("appends a declared OpenCode deny after user rules, keeps user rule objects verbatim, and restores them on withdrawal", func() {
		env := newTestEnv(home, nil, "opencode")
		config := filepath.Join(home, ".config", "opencode", "opencode.json")
		Expect(os.MkdirAll(filepath.Dir(config), 0o700)).To(Succeed())
		original := []OpenCodeRule{
			{Action: "shell", Resource: "git push *", Effect: "deny"},
			{Action: "shell", Resource: "git push *", Effect: "allow"},
			{Action: "shell", Resource: "ls *", Effect: "allow"},
			{Action: "shell", Resource: "ls *", Effect: "allow"},
		}
		Expect(os.WriteFile(config, []byte(`{"permissions": [
  {"action": "shell", "resource": "git push *", "effect": "deny", "note": "mine"},
  {"action": "shell", "resource": "git push *", "effect": "allow"},
  {"action": "shell", "resource": "ls *", "effect": "allow"},
  {"action": "shell", "resource": "ls *", "effect": "allow"}
]}`), 0o600)).To(Succeed())
		rules := func() []OpenCodeRule {
			doc, err := os.ReadFile(config)
			Expect(err).NotTo(HaveOccurred())
			var parsed struct {
				Permissions []OpenCodeRule `json:"permissions"`
			}
			Expect(json.Unmarshal(doc, &parsed)).To(Succeed())
			return parsed.Permissions
		}

		Expect(apply(env, Spec{Agents: []AgentSpec{{Name: AgentOpenCode, DeniedCommands: []string{"git push"}}}})).To(Succeed())
		Expect(rules()).To(Equal(append(slices.Clone(original), OpenCodeRule{Action: "shell", Resource: "git push *", Effect: "deny"})))
		Expect(os.ReadFile(config)).To(ContainSubstring(`"note": "mine"`))

		Expect(apply(env, Spec{Agents: []AgentSpec{{Name: AgentOpenCode, DeniedCommands: []string{"git push"}}}})).To(Succeed())
		Expect(rules()).To(HaveLen(5))

		Expect(apply(env, Spec{Agents: []AgentSpec{{Name: AgentOpenCode}}})).To(Succeed())
		Expect(rules()).To(Equal(original))
		Expect(os.ReadFile(config)).To(ContainSubstring(`"note": "mine"`))
	})

	It("still removes a withdrawn Claude rule after the removing write failed once", func() {
		if runtime.GOOS == "windows" || os.Geteuid() == 0 {
			Skip("needs POSIX directory permissions enforced for the current user")
		}
		env := newTestEnv(home, nil, "claude")
		claudeDir := filepath.Join(home, ".claude")
		Expect(apply(env, Spec{Agents: []AgentSpec{{Name: AgentClaude, AllowedCommands: []string{"go test"}}}})).To(Succeed())

		Expect(os.Chmod(claudeDir, 0o500)).To(Succeed())
		DeferCleanup(func() { _ = os.Chmod(claudeDir, 0o700) })
		Expect(apply(env, Spec{Agents: []AgentSpec{{Name: AgentClaude, AllowedCommands: []string{"make"}}}})).To(HaveOccurred())
		Expect(os.Chmod(claudeDir, 0o700)).To(Succeed())

		Expect(apply(env, Spec{Agents: []AgentSpec{{Name: AgentClaude, AllowedCommands: []string{"make"}}}})).To(Succeed())
		data, err := os.ReadFile(filepath.Join(claudeDir, "settings.json"))
		Expect(err).NotTo(HaveOccurred())
		Expect(string(data)).NotTo(ContainSubstring("go test"))
		Expect(string(data)).To(ContainSubstring("Bash(make *)"))
	})

	It("keeps a user OpenCode rule when a later agent fails after DevEx removed its own copy", func() {
		if runtime.GOOS == "windows" || os.Geteuid() == 0 {
			Skip("needs POSIX directory permissions enforced for the current user")
		}
		env := newTestEnv(home, nil, "opencode", "gemini")
		config := filepath.Join(home, ".config", "opencode", "opencode.json")
		Expect(os.MkdirAll(filepath.Dir(config), 0o700)).To(Succeed())
		Expect(os.WriteFile(config, []byte(`{"permissions": [{"action": "shell", "resource": "git push *", "effect": "deny"}]}`), 0o600)).To(Succeed())
		geminiDir := filepath.Join(home, ".gemini")
		Expect(os.MkdirAll(geminiDir, 0o700)).To(Succeed())

		Expect(apply(env, Spec{Agents: []AgentSpec{
			{Name: AgentOpenCode, DeniedCommands: []string{"git push"}},
			{Name: AgentGemini, DeniedCommands: []string{"git push"}},
		}})).To(Succeed())

		Expect(os.Chmod(geminiDir, 0o500)).To(Succeed())
		DeferCleanup(func() { _ = os.Chmod(geminiDir, 0o700) })
		withdrawn := Spec{Agents: []AgentSpec{{Name: AgentOpenCode}, {Name: AgentGemini}}}
		Expect(apply(env, withdrawn)).To(HaveOccurred())
		Expect(os.Chmod(geminiDir, 0o700)).To(Succeed())
		Expect(apply(env, withdrawn)).To(Succeed())

		doc, err := os.ReadFile(config)
		Expect(err).NotTo(HaveOccurred())
		var parsed struct {
			Permissions []OpenCodeRule `json:"permissions"`
		}
		Expect(json.Unmarshal(doc, &parsed)).To(Succeed())
		Expect(parsed.Permissions).To(Equal([]OpenCodeRule{{Action: "shell", Resource: "git push *", Effect: "deny"}}))
	})

	It("keeps ownership of a written rule when printing the status fails", func() {
		env := newTestEnv(home, nil, "claude")
		req := buildAgentRequest("apply", Spec{Agents: []AgentSpec{{Name: AgentClaude, AllowedCommands: []string{"go test"}}}}, false)
		_, err := sdktest.RunProvider(context.Background(), NewAgentsPluginWithDeps(env, failingWriter{}), req)
		Expect(err).To(HaveOccurred())

		Expect(apply(env, Spec{Agents: []AgentSpec{{Name: AgentClaude}}})).To(Succeed())
		data, readErr := os.ReadFile(filepath.Join(home, ".claude", "settings.json"))
		Expect(readErr).NotTo(HaveOccurred())
		Expect(string(data)).NotTo(ContainSubstring("go test"))
	})

	It("refuses to replace or delete a Codex devex.rules file DevEx did not write", func() {
		env := newTestEnv(home, nil, "codex")
		rules := filepath.Join(home, ".codex", "rules", "devex.rules")
		Expect(os.MkdirAll(filepath.Dir(rules), 0o700)).To(Succeed())
		original := []byte("prefix_rule(pattern = [\"ls\"])\n")
		Expect(os.WriteFile(rules, original, 0o600)).To(Succeed())
		before := snapshotTree(home)

		err := apply(env, Spec{Agents: []AgentSpec{{Name: AgentCodex, AllowedCommands: []string{"git status"}}}})
		Expect(err).To(MatchError(ContainSubstring("was not written by DevEx")))
		err = apply(env, Spec{Agents: []AgentSpec{{Name: AgentCodex}}})
		Expect(err).To(MatchError(ContainSubstring("was not written by DevEx")))
		Expect(snapshotTree(home)).To(Equal(before))
	})

	DescribeTable("keeps user rules when an agent's config directory changes",
		func(agent, binary, envVar, relSettings, userRule, userSettings string) {
			envFor := func(dir string) Env {
				return newTestEnv(home, map[string]string{envVar: filepath.Join(home, dir)}, binary)
			}
			settingsA := filepath.Join(home, "a", relSettings)
			settingsB := filepath.Join(home, "b", relSettings)
			declared := Spec{Agents: []AgentSpec{{Name: agent, AllowedCommands: []string{"git status"}}}}
			withdrawn := Spec{Agents: []AgentSpec{{Name: agent}}}

			Expect(apply(envFor("a"), declared)).To(Succeed())
			Expect(os.ReadFile(settingsA)).To(ContainSubstring(userRule))

			By("keeping the identical rule the user wrote in B")
			Expect(os.MkdirAll(filepath.Dir(settingsB), 0o700)).To(Succeed())
			Expect(os.WriteFile(settingsB, []byte(userSettings), 0o600)).To(Succeed())
			Expect(apply(envFor("b"), withdrawn)).To(Succeed())
			Expect(os.ReadFile(settingsB)).To(BeEquivalentTo(userSettings))

			By("still removing the DevEx rule from A after a directory without settings")
			Expect(apply(envFor("c"), withdrawn)).To(Succeed())
			Expect(apply(envFor("a"), withdrawn)).To(Succeed())
			Expect(os.ReadFile(settingsA)).NotTo(ContainSubstring(userRule))
		},
		Entry("Claude",
			AgentClaude, "claude", "CLAUDE_CONFIG_DIR", "settings.json",
			`"Bash(git status *)"`,
			"{\n  \"permissions\": {\n    \"allow\": [\n      \"Bash(git status *)\"\n    ]\n  }\n}\n",
		),
		Entry("Gemini",
			AgentGemini, "gemini", "GEMINI_CLI_HOME", filepath.Join(".gemini", "settings.json"),
			`"run_shell_command(git status)"`,
			"{\n  \"tools\": {\n    \"allowed\": [\n      \"run_shell_command(git status)\"\n    ]\n  }\n}\n",
		),
		Entry("OpenCode",
			AgentOpenCode, "opencode", "OPENCODE_CONFIG_DIR", "opencode.json",
			`"git status *"`,
			"{\n  \"permissions\": [\n    {\n      \"action\": \"shell\",\n      \"resource\": \"git status *\",\n      \"effect\": \"allow\"\n    }\n  ]\n}\n",
		),
	)

	It("leaves OpenCode permissions untouched and fails when a user adds a duplicate deny after DevEx's copy", func() {
		env := newTestEnv(home, nil, "opencode")
		p := filepath.Join(home, ".config", "opencode", "opencode.json")
		Expect(apply(env, Spec{Agents: []AgentSpec{{Name: AgentOpenCode, DeniedCommands: []string{"rm"}}}})).To(Succeed())

		user := `{"permissions":[{"action":"shell","resource":"rm *","effect":"deny"},{"action":"shell","resource":"rm *","effect":"allow"},{"action":"shell","resource":"rm *","effect":"deny"}]}`
		Expect(os.WriteFile(p, []byte(user), 0o600)).To(Succeed())

		var diffOut bytes.Buffer
		diffResp, diffErr := sdktest.RunProvider(context.Background(), NewAgentsPluginWithDeps(env, &diffOut), buildAgentRequest("diff", Spec{Agents: []AgentSpec{{Name: AgentOpenCode}}}, true))
		Expect(diffErr).NotTo(HaveOccurred())
		Expect(diffResp.Results).To(HaveLen(1))
		Expect(diffOut.String()).To(And(
			ContainSubstring("opencode"),
			ContainSubstring(p),
			ContainSubstring("rm *"),
			ContainSubstring("could not tell"),
			ContainSubstring("devex agent apply"),
		))
		desc, descErr := sdktest.DescribeProvider(context.Background(), NewAgentsPluginWithDeps(env, &bytes.Buffer{}), buildAgentRequest("apply", Spec{Agents: []AgentSpec{{Name: AgentOpenCode}}}, false))
		Expect(descErr).NotTo(HaveOccurred())
		Expect(strings.Join(desc.Notes, "\n")).To(ContainSubstring("could not tell"))

		var out bytes.Buffer
		resp, err := sdktest.RunProvider(context.Background(), NewAgentsPluginWithDeps(env, &out), buildAgentRequest("apply", Spec{Agents: []AgentSpec{{ID: AgentOpenCode, Name: AgentOpenCode}}}, false))
		Expect(err).To(HaveOccurred())
		Expect(resp.Results).To(HaveLen(1))
		Expect(resp.Results[0].Item).To(Equal(AgentOpenCode))
		Expect(resp.Results[0].Status).To(Equal(sdk.StatusFailed))
		Expect(resp.Results[0].Error).To(ContainSubstring("rm *"))
		Expect(out.String()).To(ContainSubstring("could not tell"))

		got, readErr := os.ReadFile(p)
		Expect(readErr).NotTo(HaveOccurred())
		Expect(string(got)).To(Equal(user))
		Expect(strings.LastIndex(string(got), `"deny"`)).To(BeNumerically(">", strings.LastIndex(string(got), `"allow"`)), "user's last deny is gone, rm is now allowed")

		// Next apply succeeds because the unclear rule is now treated as the user's.
		Expect(apply(env, Spec{Agents: []AgentSpec{{Name: AgentOpenCode}}})).To(Succeed())
		Expect(os.ReadFile(p)).To(BeEquivalentTo(user))
	})

	It("keeps a user's identical OpenCode rule when the final state save fails after withdrawing DevEx's copy", func() {
		env := newTestEnv(home, nil, "opencode")
		p := filepath.Join(home, ".config", "opencode", "opencode.json")
		Expect(os.MkdirAll(filepath.Dir(p), 0o700)).To(Succeed())
		Expect(os.WriteFile(p, []byte(`{"permissions":[{"action":"shell","resource":"rm *","effect":"deny"}]}`), 0o600)).To(Succeed())
		Expect(apply(env, Spec{Agents: []AgentSpec{{Name: AgentOpenCode, DeniedCommands: []string{"rm"}}}})).To(Succeed())

		saveCalls := 0
		saveManagedState = func(path string, state ManagedState) error {
			saveCalls++
			if saveCalls == 2 {
				return errors.New("injected final save failure")
			}
			return SaveManagedState(path, state)
		}
		DeferCleanup(func() { saveManagedState = SaveManagedState })

		Expect(apply(env, Spec{Agents: []AgentSpec{{Name: AgentOpenCode}}})).To(HaveOccurred())
		data, err := os.ReadFile(p)
		Expect(err).NotTo(HaveOccurred())
		Expect(strings.Count(string(data), `"rm *"`)).To(Equal(1))

		saveManagedState = SaveManagedState
		Expect(apply(env, Spec{Agents: []AgentSpec{{Name: AgentOpenCode}}})).To(Succeed())
		data, err = os.ReadFile(p)
		Expect(err).NotTo(HaveOccurred())
		Expect(strings.Count(string(data), `"rm *"`)).To(Equal(1), "user's rule deleted on retry")
	})

	It("protects a user-added Gemini MCP server after a crash between pending save and file rename", func() {
		env := newTestEnv(home, nil, "gemini")
		p := filepath.Join(home, ".gemini", "settings.json")
		Expect(os.MkdirAll(filepath.Dir(p), 0o700)).To(Succeed())
		Expect(os.WriteFile(p, []byte("{}\n"), 0o600)).To(Succeed())

		applyFilePlan = func(fp FilePlan, beforeRename func(string) error) (string, error) {
			if beforeRename != nil {
				Expect(beforeRename("pending-after-stamp")).To(Succeed())
			}
			panic("crash")
		}
		DeferCleanup(func() { applyFilePlan = ApplyFilePlan })

		func() {
			defer func() { _ = recover() }()
			_ = apply(env, Spec{Agents: []AgentSpec{{
				Name:       AgentGemini,
				MCPServers: []MCPServerSpec{{Name: "docs", Transport: MCPTransportStdio, Command: "devex-docs"}},
			}}})
		}()
		statePath := filepath.Join(home, ".local", "state", "devex", "agents", "managed.json")
		Expect(statePath).To(BeAnExistingFile())
		applyFilePlan = ApplyFilePlan

		// User adds their own "docs" server before the next apply.
		Expect(os.WriteFile(p, []byte(`{"mcpServers":{"docs":{"command":"my-own"}}}`), 0o600)).To(Succeed())

		var out bytes.Buffer
		resp, err := sdktest.RunProvider(context.Background(), NewAgentsPluginWithDeps(env, &out), buildAgentRequest("apply", Spec{Agents: []AgentSpec{{ID: AgentGemini, Name: AgentGemini}}}, false))
		Expect(err).To(HaveOccurred())
		Expect(resp.Results).To(HaveLen(1))
		Expect(resp.Results[0].Item).To(Equal(AgentGemini))
		Expect(resp.Results[0].Status).To(Equal(sdk.StatusFailed))
		Expect(out.String()).To(And(ContainSubstring("docs"), ContainSubstring("could not tell")))
		Expect(os.ReadFile(p)).To(ContainSubstring("my-own"))

		// Next apply succeeds and still preserves the user's server.
		Expect(apply(env, Spec{Agents: []AgentSpec{{Name: AgentGemini}}})).To(Succeed())
		Expect(os.ReadFile(p)).To(ContainSubstring("my-own"))
	})

	It("recovers cleanly when the file is untouched after a crash between pending save and rename", func() {
		env := newTestEnv(home, nil, "gemini")
		p := filepath.Join(home, ".gemini", "settings.json")
		Expect(os.MkdirAll(filepath.Dir(p), 0o700)).To(Succeed())
		Expect(os.WriteFile(p, []byte("{}\n"), 0o600)).To(Succeed())

		applyFilePlan = func(fp FilePlan, beforeRename func(string) error) (string, error) {
			if beforeRename != nil {
				Expect(beforeRename("pending-after-stamp")).To(Succeed())
			}
			panic("crash")
		}
		DeferCleanup(func() { applyFilePlan = ApplyFilePlan })

		func() {
			defer func() { _ = recover() }()
			_ = apply(env, Spec{Agents: []AgentSpec{{
				Name:       AgentGemini,
				MCPServers: []MCPServerSpec{{Name: "docs", Transport: MCPTransportStdio, Command: "devex-docs"}},
			}}})
		}()
		applyFilePlan = ApplyFilePlan

		// File still matches the before stamp -> committed ownership (empty) is true.
		Expect(apply(env, Spec{Agents: []AgentSpec{{Name: AgentGemini}}})).To(Succeed())
		Expect(os.ReadFile(p)).To(BeEquivalentTo("{}\n"))
	})

	It("leaves the file alone, reports unclear, finishes other agents, and succeeds on the next apply when the user edits a file after a failed final save", func() {
		env := newTestEnv(home, nil, "claude", "gemini")
		claudeSettings := filepath.Join(home, ".claude", "settings.json")
		geminiMD := filepath.Join(home, ".gemini", "GEMINI.md")
		Expect(apply(env, Spec{Agents: []AgentSpec{
			{Name: AgentClaude, AllowedCommands: []string{"go test", "make"}},
		}})).To(Succeed())

		saveCalls := 0
		saveManagedState = func(path string, state ManagedState) error {
			saveCalls++
			if saveCalls == 2 {
				return errors.New("final save failed")
			}
			return SaveManagedState(path, state)
		}
		DeferCleanup(func() { saveManagedState = SaveManagedState })

		// Withdraw "make" (keep "go test"); final save fails after rename.
		Expect(apply(env, Spec{Agents: []AgentSpec{
			{Name: AgentClaude, AllowedCommands: []string{"go test"}},
		}})).To(HaveOccurred())
		saveManagedState = SaveManagedState

		// User edits claude settings.json (re-adding Bash(make *) and adding a user rule).
		edited := "{\n  \"permissions\": {\n    \"allow\": [\n      \"Bash(go test *)\",\n      \"Bash(make *)\",\n      \"Bash(ls *)\"\n    ]\n  }\n}\n"
		Expect(os.WriteFile(claudeSettings, []byte(edited), 0o600)).To(Succeed())

		// Retry withdrawing everything from claude while also configuring gemini.
		spec := Spec{Agents: []AgentSpec{
			{ID: AgentClaude, Name: AgentClaude},
			{ID: AgentGemini, Name: AgentGemini, Instructions: "Gemini still finishes."},
		}}
		var out bytes.Buffer
		resp, err := sdktest.RunProvider(context.Background(), NewAgentsPluginWithDeps(env, &out), buildAgentRequest("apply", spec, false))
		Expect(err).To(HaveOccurred())
		Expect(resp.Results).To(HaveLen(2))
		Expect(resp.Results[0].Item).To(Equal(AgentClaude))
		Expect(resp.Results[0].Status).To(Equal(sdk.StatusFailed))
		Expect(resp.Results[0].Error).To(ContainSubstring("Bash(make *)"))
		Expect(resp.Results[1].Item).To(Equal(AgentGemini))
		Expect(resp.Results[1].Status).To(Equal(sdk.StatusInstalled))
		Expect(os.ReadFile(geminiMD)).To(ContainSubstring("Gemini still finishes."))

		// Claude settings.json was left completely untouched on this run.
		Expect(os.ReadFile(claudeSettings)).To(BeEquivalentTo(edited))
		Expect(out.String()).To(And(
			ContainSubstring("claude"),
			ContainSubstring(claudeSettings),
			ContainSubstring("Bash(make *)"),
			ContainSubstring("could not tell"),
			ContainSubstring("devex agent apply"),
		))

		// Next apply succeeds: removes certain "go test" while keeping user's "make" and "ls".
		Expect(apply(env, spec)).To(Succeed())
		after, readErr := os.ReadFile(claudeSettings)
		Expect(readErr).NotTo(HaveOccurred())
		Expect(string(after)).NotTo(ContainSubstring("Bash(go test *)"))
		Expect(string(after)).To(ContainSubstring("Bash(make *)"))
		Expect(string(after)).To(ContainSubstring("Bash(ls *)"))
	})

	It("treats identical bytes recreated by hand at a different mtime as unsure", func() {
		env := newTestEnv(home, nil, "claude")
		settings := filepath.Join(home, ".claude", "settings.json")
		Expect(apply(env, Spec{Agents: []AgentSpec{{Name: AgentClaude, AllowedCommands: []string{"make"}}}})).To(Succeed())

		saveCalls := 0
		saveManagedState = func(path string, state ManagedState) error {
			saveCalls++
			if saveCalls == 2 {
				return errors.New("final save failed")
			}
			return SaveManagedState(path, state)
		}
		DeferCleanup(func() { saveManagedState = SaveManagedState })

		Expect(apply(env, Spec{Agents: []AgentSpec{{Name: AgentClaude, AllowedCommands: []string{"make", "go test"}}}})).To(HaveOccurred())
		saveManagedState = SaveManagedState

		// Bump mtime without changing bytes (simulating user recreating the same bytes).
		info, err := os.Stat(settings)
		Expect(err).NotTo(HaveOccurred())
		later := info.ModTime().Add(5 * time.Second)
		Expect(os.Chtimes(settings, later, later)).To(Succeed())

		// Withdrawing "go test" must refuse to delete it because mtime no longer matches the pending after stamp.
		err = apply(env, Spec{Agents: []AgentSpec{{Name: AgentClaude, AllowedCommands: []string{"make"}}}})
		Expect(err).To(HaveOccurred())
		Expect(os.ReadFile(settings)).To(ContainSubstring("Bash(go test *)"))
	})

	It("keeps state including pending record untouched when every unclear entry is still desired and nothing changes", func() {
		env := newTestEnv(home, nil, "claude")
		settings := filepath.Join(home, ".claude", "settings.json")
		Expect(apply(env, Spec{Agents: []AgentSpec{{Name: AgentClaude, AllowedCommands: []string{"make"}}}})).To(Succeed())

		saveCalls := 0
		saveManagedState = func(path string, state ManagedState) error {
			saveCalls++
			if saveCalls == 2 {
				return errors.New("final save failed")
			}
			return SaveManagedState(path, state)
		}
		DeferCleanup(func() { saveManagedState = SaveManagedState })

		Expect(apply(env, Spec{Agents: []AgentSpec{{Name: AgentClaude, AllowedCommands: []string{"make", "go test"}}}})).To(HaveOccurred())
		saveManagedState = SaveManagedState

		// Touch mtime so the stamp is UNSURE, making "go test" unclear.
		info, err := os.Stat(settings)
		Expect(err).NotTo(HaveOccurred())
		later := info.ModTime().Add(5 * time.Second)
		Expect(os.Chtimes(settings, later, later)).To(Succeed())

		statePath := filepath.Join(home, ".local", "state", "devex", "agents", "managed.json")
		stateBefore, err := os.ReadFile(statePath)
		Expect(err).NotTo(HaveOccurred())

		// Re-apply with the exact same spec: "go test" is unclear but still desired and nothing changes.
		var out bytes.Buffer
		_, err = sdktest.RunProvider(context.Background(), NewAgentsPluginWithDeps(env, &out), buildAgentRequest("apply", Spec{Agents: []AgentSpec{{Name: AgentClaude, AllowedCommands: []string{"make", "go test"}}}}, false))
		Expect(err).NotTo(HaveOccurred())
		Expect(out.String()).NotTo(ContainSubstring("could not tell"))
		Expect(os.ReadFile(statePath)).To(BeEquivalentTo(stateBefore))

		// Later withdrawing "go test" still sees the pending record and refuses to delete it.
		Expect(apply(env, Spec{Agents: []AgentSpec{{Name: AgentClaude, AllowedCommands: []string{"make"}}}})).To(HaveOccurred())
		Expect(os.ReadFile(settings)).To(ContainSubstring("Bash(go test *)"))
	})

	It("moves managed OpenCode entries from opencode.json when opencode.jsonc becomes the target", func() {
		env := newTestEnv(home, nil, "opencode")
		ocDir := filepath.Join(home, ".config", "opencode")
		a := AgentSpec{
			Name:           AgentOpenCode,
			DeniedCommands: []string{"rm"},
			MCPServers:     []MCPServerSpec{{Name: "docs", Transport: MCPTransportStdio, Command: "devex-docs"}},
		}
		Expect(apply(env, Spec{Agents: []AgentSpec{a}})).To(Succeed())

		jsoncPath := filepath.Join(ocDir, "opencode.jsonc")
		Expect(os.WriteFile(jsoncPath, []byte("{\n  // mine\n  \"theme\": \"x\",\n}\n"), 0o600)).To(Succeed())

		Expect(apply(env, Spec{Agents: []AgentSpec{a}})).To(Succeed())
		Expect(os.ReadFile(jsoncPath)).To(And(ContainSubstring("docs"), ContainSubstring("rm *"), ContainSubstring("// mine")))
		Expect(os.ReadFile(filepath.Join(ocDir, "opencode.json"))).NotTo(Or(ContainSubstring("docs"), ContainSubstring("rm *")))

		Expect(apply(env, Spec{Agents: []AgentSpec{{Name: AgentOpenCode}}})).To(Succeed())
		Expect(os.ReadFile(filepath.Join(ocDir, "opencode.json"))).NotTo(Or(ContainSubstring("docs"), ContainSubstring("rm *")))
		Expect(os.ReadFile(jsoncPath)).NotTo(Or(ContainSubstring("docs"), ContainSubstring("rm *")))
	})

	It("keeps a rule in a recreated opencode.json when a later save failed after the file was gone", func() {
		env := newTestEnv(home, nil, "opencode")
		ocDir := filepath.Join(home, ".config", "opencode")
		jsonPath := filepath.Join(ocDir, "opencode.json")
		deny := Spec{Agents: []AgentSpec{{Name: AgentOpenCode, DeniedCommands: []string{"rm"}}}}
		Expect(apply(env, deny)).To(Succeed())
		recreated, err := os.ReadFile(jsonPath)
		Expect(err).NotTo(HaveOccurred())
		Expect(os.Remove(jsonPath)).To(Succeed())
		Expect(os.WriteFile(filepath.Join(ocDir, "opencode.jsonc"), []byte("{\n  // c\n}\n"), 0o600)).To(Succeed())

		saveCalls := 0
		saveManagedState = func(path string, state ManagedState) error {
			if saveCalls++; saveCalls > 2 {
				return errors.New("final save failed")
			}
			return SaveManagedState(path, state)
		}
		DeferCleanup(func() { saveManagedState = SaveManagedState })
		_ = apply(env, deny)
		saveManagedState = SaveManagedState

		Expect(os.WriteFile(jsonPath, recreated, 0o600)).To(Succeed())
		Expect(apply(env, deny)).To(Succeed())
		Expect(os.ReadFile(jsonPath)).To(BeEquivalentTo(recreated))
	})

	It("treats symlinked opencode.jsonc and opencode.json as one file and forgets ownership of deleted OpenCode files", func() {
		if runtime.GOOS == "windows" {
			Skip("Unix symlink test")
		}
		env := newTestEnv(home, nil, "opencode")
		ocDir := filepath.Join(home, ".config", "opencode")
		Expect(os.MkdirAll(ocDir, 0o700)).To(Succeed())
		jsonPath := filepath.Join(ocDir, "opencode.json")
		jsoncPath := filepath.Join(ocDir, "opencode.jsonc")
		Expect(os.WriteFile(jsonPath, []byte("{\n  \"theme\": \"x\"\n}\n"), 0o600)).To(Succeed())
		testhost.Symlink(GinkgoT(), jsonPath, jsoncPath)

		spec := Spec{Agents: []AgentSpec{{
			Name:       AgentOpenCode,
			MCPServers: []MCPServerSpec{{Name: "docs", Transport: MCPTransportStdio, Command: "devex-docs"}},
		}}}
		Expect(apply(env, spec)).To(Succeed())
		Expect(os.ReadFile(jsonPath)).To(ContainSubstring("devex-docs"))

		// Replace symlink with a separate opencode.jsonc and delete opencode.json -> old ownership is forgotten.
		Expect(os.Remove(jsoncPath)).To(Succeed())
		Expect(os.Remove(jsonPath)).To(Succeed())
		Expect(os.WriteFile(jsoncPath, []byte("{\n  // c\n}\n"), 0o600)).To(Succeed())
		Expect(apply(env, Spec{Agents: []AgentSpec{{Name: AgentOpenCode}}})).To(Succeed())

		statePath := filepath.Join(home, ".local", "state", "devex", "agents", "managed.json")
		state, err := LoadManagedState(statePath)
		Expect(err).NotTo(HaveOccurred())
		Expect(state.Agents[AgentOpenCode].isEmpty()).To(BeTrue())
	})

	It("keeps the user's commented duplicate rule in opencode.jsonc when withdrawing DevEx's copy", func() {
		env := newTestEnv(home, nil, "opencode")
		ocDir := filepath.Join(home, ".config", "opencode")
		Expect(os.MkdirAll(ocDir, 0o700)).To(Succeed())
		p := filepath.Join(ocDir, "opencode.jsonc")
		Expect(os.WriteFile(p, []byte("{\n  // c\n  \"theme\": \"x\",\n}\n"), 0o600)).To(Succeed())
		Expect(apply(env, Spec{Agents: []AgentSpec{{Name: AgentOpenCode, AllowedCommands: []string{"make"}}}})).To(Succeed())

		Expect(os.WriteFile(p, []byte("{\n  // c\n  \"theme\": \"x\",\n  \"permissions\": [{\"action\": \"shell\", \"resource\": \"make *\", \"effect\": \"allow\"},\n    // my copy\n    {\"action\": \"shell\", \"resource\": \"make *\", \"effect\": \"allow\"}],\n}\n"), 0o600)).To(Succeed())
		Expect(apply(env, Spec{Agents: []AgentSpec{{Name: AgentOpenCode}}})).To(Succeed())
		got, err := os.ReadFile(p)
		Expect(err).NotTo(HaveOccurred())
		Expect(string(got)).To(ContainSubstring("// my copy"))
		Expect(strings.Count(string(got), `"make *"`)).To(Equal(1))
	})

	It("keeps the comment on a user rule when DevEx's rule moves behind it in opencode.jsonc", func() {
		env := newTestEnv(home, nil, "opencode")
		ocDir := filepath.Join(home, ".config", "opencode")
		Expect(os.MkdirAll(ocDir, 0o700)).To(Succeed())
		p := filepath.Join(ocDir, "opencode.jsonc")
		Expect(os.WriteFile(p, []byte("{\n  // c\n}\n"), 0o600)).To(Succeed())
		a := AgentSpec{Name: AgentOpenCode, AllowedCommands: []string{"make"}}
		Expect(apply(env, Spec{Agents: []AgentSpec{a}})).To(Succeed())

		Expect(os.WriteFile(p, []byte("{\n  // c\n  \"permissions\": [\n    {\"action\": \"shell\", \"resource\": \"make *\", \"effect\": \"allow\"},\n    // my ls rule\n    {\"action\": \"shell\", \"resource\": \"ls *\", \"effect\": \"allow\"},\n  ],\n}\n"), 0o600)).To(Succeed())
		Expect(apply(env, Spec{Agents: []AgentSpec{a}})).To(Succeed())
		got, err := os.ReadFile(p)
		Expect(err).NotTo(HaveOccurred())
		Expect(string(got)).To(ContainSubstring("// my ls rule"))
	})

	It("removes only DevEx's preset rules when the user placed an identical copy before them", func() {
		env := newTestEnv(home, nil, "opencode")
		ocDir := filepath.Join(home, ".config", "opencode")
		Expect(os.MkdirAll(ocDir, 0o700)).To(Succeed())
		p := filepath.Join(ocDir, "opencode.json")
		Expect(apply(env, Spec{Agents: []AgentSpec{{Name: AgentOpenCode, Preset: PresetStrict}}})).To(Succeed())

		r := func(a, res, e string) string {
			return `{"action":"` + a + `","resource":"` + res + `","effect":"` + e + `"}`
		}
		Expect(os.WriteFile(p, []byte(`{"permissions":[`+strings.Join([]string{r("shell", "*", "ask"), r("shell", "git *", "allow"), r("edit", "*", "ask"), r("shell", "*", "ask")}, ",")+`]}`), 0o600)).To(Succeed())

		Expect(apply(env, Spec{Agents: []AgentSpec{{Name: AgentOpenCode}}})).To(Succeed())
		got, err := os.ReadFile(p)
		Expect(err).NotTo(HaveOccurred())
		s := string(got)
		Expect(strings.Index(s, `"*"`)).To(BeNumerically("<", strings.Index(s, `"git *"`)), s)
	})

	It("handles legacy OpenCode state without layout and adjacent uncommented copies", func() {
		env := newTestEnv(home, nil, "opencode")
		ocDir := filepath.Join(home, ".config", "opencode")
		Expect(os.MkdirAll(ocDir, 0o700)).To(Succeed())
		p := filepath.Join(ocDir, "opencode.json")
		resolvedP, err := resolveCanonicalWriteTarget(p)
		Expect(err).NotTo(HaveOccurred())

		// Adjacent uncommented copies: step e removes one copy cleanly.
		Expect(os.WriteFile(p, []byte(`{"permissions":[{"action":"shell","resource":"make *","effect":"allow"},{"action":"shell","resource":"make *","effect":"allow"}]}`), 0o600)).To(Succeed())
		statePath := filepath.Join(home, ".local", "state", "devex", "agents", "managed.json")
		Expect(SaveManagedState(statePath, ManagedState{
			Version: 1,
			Agents: map[string]AgentManagedState{
				AgentOpenCode: {
					PermissionsOwned: map[string]PermissionOwnership{
						resolvedP: {
							Permissions: []OpenCodeRule{{Action: "shell", Resource: "make *", Effect: "allow"}},
							// No Layout (older version).
						},
					},
				},
			},
		})).To(Succeed())
		Expect(apply(env, Spec{Agents: []AgentSpec{{Name: AgentOpenCode}}})).To(Succeed())
		data, err := os.ReadFile(p)
		Expect(err).NotTo(HaveOccurred())
		Expect(strings.Count(string(data), `"make *"`)).To(Equal(1))

		// Legacy state with non-adjacent copies: unclear, left untouched.
		nonAdj := `{"permissions":[{"action":"shell","resource":"make *","effect":"allow"},{"action":"shell","resource":"ls *","effect":"allow"},{"action":"shell","resource":"make *","effect":"allow"}]}`
		Expect(os.WriteFile(p, []byte(nonAdj), 0o600)).To(Succeed())
		Expect(SaveManagedState(statePath, ManagedState{
			Version: 1,
			Agents: map[string]AgentManagedState{
				AgentOpenCode: {
					PermissionsOwned: map[string]PermissionOwnership{
						resolvedP: {
							Permissions: []OpenCodeRule{{Action: "shell", Resource: "make *", Effect: "allow"}},
						},
					},
				},
			},
		})).To(Succeed())
		Expect(apply(env, Spec{Agents: []AgentSpec{{Name: AgentOpenCode}}})).To(HaveOccurred())
		Expect(os.ReadFile(p)).To(BeEquivalentTo(nonAdj))
	})

	It("removes only one copy of a withdrawn Claude string rule and does not deduplicate user entries", func() {
		env := newTestEnv(home, nil, "claude")
		p := filepath.Join(home, ".claude", "settings.json")
		Expect(apply(env, Spec{Agents: []AgentSpec{{Name: AgentClaude, AllowedCommands: []string{"make"}}}})).To(Succeed())

		Expect(os.WriteFile(p, []byte(`{"permissions":{"allow":["Bash(make *)","Bash(make *)","Bash(ls *)","Bash(ls *)"]}}`), 0o600)).To(Succeed())
		Expect(apply(env, Spec{Agents: []AgentSpec{{Name: AgentClaude}}})).To(Succeed())
		data, err := os.ReadFile(p)
		Expect(err).NotTo(HaveOccurred())
		Expect(strings.Count(string(data), "Bash(make *)")).To(Equal(1))
		Expect(strings.Count(string(data), "Bash(ls *)")).To(Equal(2))
	})

	DescribeTable("keeps the user's own content when any state save fails",
		func(agentName string, setup func(h string) (Env, map[string]string, AgentSpec)) {
			runFail := func(env Env, spec AgentSpec, failAt int, panicFail bool) (reached bool) {
				calls := 0
				saveManagedState = func(path string, state ManagedState) error {
					calls++
					if calls == failAt {
						reached = true
						if panicFail {
							panic("injected crash")
						}
						return errors.New("injected state save failure")
					}
					return SaveManagedState(path, state)
				}
				defer func() {
					saveManagedState = SaveManagedState
					if panicFail {
						_ = recover()
					}
				}()
				_ = apply(env, Spec{Agents: []AgentSpec{spec}})
				return reached
			}

			for _, panicFail := range []bool{false, true} {
				// Phase 1: failure during apply.
				for n := 1; ; n++ {
					h := GinkgoT().TempDir()
					env, userFiles, declared := setup(h)
					for p, content := range userFiles {
						Expect(os.MkdirAll(filepath.Dir(p), 0o700)).To(Succeed())
						Expect(os.WriteFile(p, []byte(content), 0o600)).To(Succeed())
					}
					reached := runFail(env, declared, n, panicFail)
					if !reached {
						Expect(n).To(BeNumerically(">", 1), "expected at least one state save during apply")
						break
					}
					Expect(apply(env, Spec{Agents: []AgentSpec{declared}})).To(Succeed())
					Expect(apply(env, Spec{Agents: []AgentSpec{{Name: agentName}}})).To(Succeed())
					for p, want := range userFiles {
						got, err := os.ReadFile(p)
						Expect(err).NotTo(HaveOccurred())
						Expect(string(got)).To(Equal(want), "apply fail n=%d panic=%v file=%s", n, panicFail, p)
					}
				}

				// Phase 2: failure during withdrawal.
				for n := 1; ; n++ {
					h := GinkgoT().TempDir()
					env, userFiles, declared := setup(h)
					for p, content := range userFiles {
						Expect(os.MkdirAll(filepath.Dir(p), 0o700)).To(Succeed())
						Expect(os.WriteFile(p, []byte(content), 0o600)).To(Succeed())
					}
					Expect(apply(env, Spec{Agents: []AgentSpec{declared}})).To(Succeed())
					reached := runFail(env, AgentSpec{Name: agentName}, n, panicFail)
					if !reached {
						Expect(n).To(BeNumerically(">", 1), "expected at least one state save during withdrawal")
						break
					}
					Expect(apply(env, Spec{Agents: []AgentSpec{{Name: agentName}}})).To(Succeed())
					for p, want := range userFiles {
						got, err := os.ReadFile(p)
						Expect(err).NotTo(HaveOccurred())
						Expect(string(got)).To(Equal(want), "withdraw fail n=%d panic=%v file=%s", n, panicFail, p)
					}
				}
			}
		},
		Entry("claude (settings + MCP)", AgentClaude, func(h string) (Env, map[string]string, AgentSpec) {
			env, _ := newFakeClaudeEnv(h, nil, "claude")
			files := map[string]string{
				filepath.Join(h, ".claude", "CLAUDE.md"): "# User Notes\n\nKeep this.\n",
				filepath.Join(h, ".claude", "settings.json"): "{\n" +
					"  \"permissions\": {\n" +
					"    \"allow\": [\n" +
					"      \"Bash(git status *)\"\n" +
					"    ],\n" +
					"    \"deny\": [\n" +
					"      \"Bash(rm *)\"\n" +
					"    ]\n" +
					"  }\n" +
					"}\n",
				filepath.Join(h, ".claude.json"): "{\n" +
					"  \"mcpServers\": {\n" +
					"    \"mine\": {\n" +
					"      \"command\": \"my-mcp\",\n" +
					"      \"type\": \"stdio\"\n" +
					"    }\n" +
					"  }\n" +
					"}\n",
			}
			spec := AgentSpec{
				Name:            AgentClaude,
				Instructions:    "DevEx instructions.",
				AllowedCommands: []string{"git status", "go test"},
				DeniedCommands:  []string{"rm", "curl"},
				MCPServers:      []MCPServerSpec{{Name: "docs", Transport: MCPTransportStdio, Command: "devex-docs"}},
			}
			return env, files, spec
		}),
		Entry("codex", AgentCodex, func(h string) (Env, map[string]string, AgentSpec) {
			env := newTestEnv(h, nil, "codex")
			files := map[string]string{
				filepath.Join(h, ".codex", "AGENTS.md"): "# User Notes\n\nKeep this.\n",
				filepath.Join(h, ".codex", "config.toml"): "# User comment\n" +
					"[mcp_servers.mine]\n" +
					"command = \"my-mcp\"\n",
			}
			spec := AgentSpec{
				Name:            AgentCodex,
				Instructions:    "DevEx instructions.",
				AllowedCommands: []string{"git status"},
				MCPServers:      []MCPServerSpec{{Name: "docs", Transport: MCPTransportStdio, Command: "devex-docs"}},
			}
			return env, files, spec
		}),
		Entry("gemini", AgentGemini, func(h string) (Env, map[string]string, AgentSpec) {
			env := newTestEnv(h, nil, "gemini")
			files := map[string]string{
				filepath.Join(h, ".gemini", "GEMINI.md"): "# User Notes\n\nKeep this.\n",
				filepath.Join(h, ".gemini", "settings.json"): "{\n" +
					"  \"tools\": {\n" +
					"    \"allowed\": [\n" +
					"      \"run_shell_command(git status)\"\n" +
					"    ],\n" +
					"    \"exclude\": [\n" +
					"      \"run_shell_command(rm)\"\n" +
					"    ]\n" +
					"  },\n" +
					"  \"mcpServers\": {\n" +
					"    \"mine\": {\n" +
					"      \"command\": \"my-mcp\"\n" +
					"    }\n" +
					"  }\n" +
					"}\n",
			}
			spec := AgentSpec{
				Name:            AgentGemini,
				Instructions:    "DevEx instructions.",
				AllowedCommands: []string{"git status", "go test"},
				DeniedCommands:  []string{"rm", "curl"},
				MCPServers:      []MCPServerSpec{{Name: "docs", Transport: MCPTransportStdio, Command: "devex-docs"}},
			}
			return env, files, spec
		}),
		Entry("opencode.json", AgentOpenCode, func(h string) (Env, map[string]string, AgentSpec) {
			env := newTestEnv(h, nil, "opencode")
			files := map[string]string{
				filepath.Join(h, ".config", "opencode", "AGENTS.md"): "# User Notes\n\nKeep this.\n",
				filepath.Join(h, ".config", "opencode", "opencode.json"): "{\n" +
					"  \"permissions\": [\n" +
					"    {\n" +
					"      \"action\": \"shell\",\n" +
					"      \"resource\": \"rm *\",\n" +
					"      \"effect\": \"deny\"\n" +
					"    }\n" +
					"  ],\n" +
					"  \"mcp\": {\n" +
					"    \"mine\": {\n" +
					"      \"type\": \"local\",\n" +
					"      \"command\": [\n" +
					"        \"my-mcp\"\n" +
					"      ],\n" +
					"      \"enabled\": true\n" +
					"    }\n" +
					"  }\n" +
					"}\n",
			}
			spec := AgentSpec{
				Name:            AgentOpenCode,
				Instructions:    "DevEx instructions.",
				AllowedCommands: []string{"go test"},
				DeniedCommands:  []string{"rm"},
				MCPServers:      []MCPServerSpec{{Name: "docs", Transport: MCPTransportStdio, Command: "devex-docs"}},
			}
			return env, files, spec
		}),
		Entry("opencode.jsonc with comments", AgentOpenCode, func(h string) (Env, map[string]string, AgentSpec) {
			env := newTestEnv(h, nil, "opencode")
			files := map[string]string{
				filepath.Join(h, ".config", "opencode", "AGENTS.md"): "# User Notes\n\nKeep this.\n",
				filepath.Join(h, ".config", "opencode", "opencode.jsonc"): "{\n" +
					"  // user config comment\n" +
					"  \"permissions\": [\n" +
					"    // user deny rule\n" +
					"    {\"action\": \"shell\", \"resource\": \"rm *\", \"effect\": \"deny\"},\n" +
					"  ],\n" +
					"  \"mcp\": {\n" +
					"    // user server\n" +
					"    \"mine\": {\"type\": \"local\", \"command\": [\"my-mcp\"], \"enabled\": true},\n" +
					"  },\n" +
					"}\n",
			}
			spec := AgentSpec{
				Name:            AgentOpenCode,
				Instructions:    "DevEx instructions.",
				AllowedCommands: []string{"go test"},
				DeniedCommands:  []string{"rm"},
				MCPServers:      []MCPServerSpec{{Name: "docs", Transport: MCPTransportStdio, Command: "devex-docs"}},
			}
			return env, files, spec
		}),
	)
})

var _ = Describe("User entries next to DevEx entries", func() {
	const (
		makeRule = `{"action": "shell", "resource": "make *", "effect": "allow"}`
		lsRule   = `{"action": "shell", "resource": "ls *", "effect": "allow"}`
	)
	var (
		home, dir, jsoncPath string
		env                  Env
	)
	BeforeEach(func() {
		home = GinkgoT().TempDir()
		env = newTestEnv(home, nil, "opencode")
		dir = filepath.Join(home, ".config", "opencode")
		jsoncPath = filepath.Join(dir, "opencode.jsonc")
		Expect(os.MkdirAll(dir, 0o700)).To(Succeed())
	})
	apply := func(a AgentSpec) error {
		_, err := runAgentRequest(NewAgentsPluginWithDeps(env, GinkgoWriter), "apply", Spec{Agents: []AgentSpec{a}}, false)
		return err
	}
	perms := func(lines ...string) string {
		return "{\n  \"permissions\": [\n    " + strings.Join(lines, "\n    ") + "\n  ],\n}\n"
	}
	declared := AgentSpec{Name: AgentOpenCode, AllowedCommands: []string{"make", "ls"}}
	withdrawn := AgentSpec{Name: AgentOpenCode}

	It("keeps the one copy left when the user deleted one of two identical OpenCode rules", func() {
		Expect(os.WriteFile(jsoncPath, []byte(perms(makeRule+",", lsRule+",")), 0o600)).To(Succeed())
		Expect(apply(declared)).To(Succeed())
		left := perms(lsRule+",", makeRule+",")
		Expect(os.WriteFile(jsoncPath, []byte(left), 0o600)).To(Succeed())

		Expect(apply(withdrawn)).To(MatchError(ContainSubstring("could not tell")))
		Expect(os.ReadFile(jsoncPath)).To(BeEquivalentTo(left))
		Expect(apply(withdrawn)).To(Succeed())
		Expect(os.ReadFile(jsoncPath)).To(BeEquivalentTo(left))
	})

	DescribeTable("keeps the user's identical rule and the comment on its own line",
		func(edited, want string) {
			Expect(os.WriteFile(jsoncPath, []byte("{\n  // c\n}\n"), 0o600)).To(Succeed())
			Expect(apply(declared)).To(Succeed())
			Expect(os.WriteFile(jsoncPath, []byte(edited), 0o600)).To(Succeed())
			Expect(apply(withdrawn)).To(Succeed())
			Expect(os.ReadFile(jsoncPath)).To(BeEquivalentTo(want))
		},
		Entry("between two DevEx rules", perms(makeRule+",", "// my copy", makeRule+",", lsRule+","), perms("// my copy", makeRule+",")),
		Entry("after DevEx's copy", perms(makeRule+",", makeRule+", // my copy"), perms(makeRule+", // my copy")),
		Entry("before DevEx's copy", perms(makeRule+", // my copy", makeRule+","), perms(makeRule+", // my copy")),
	)

	It("keeps the user's commented copy when applying again before withdrawing", func() {
		one := AgentSpec{Name: AgentOpenCode, AllowedCommands: []string{"make"}}
		Expect(os.WriteFile(jsoncPath, []byte("{\n  // c\n}\n"), 0o600)).To(Succeed())
		Expect(apply(one)).To(Succeed())
		Expect(os.WriteFile(jsoncPath, []byte(perms(makeRule+",", "// my copy", makeRule+",")), 0o600)).To(Succeed())
		Expect(apply(one)).To(Succeed())
		moved, err := os.ReadFile(jsoncPath)
		Expect(err).NotTo(HaveOccurred())
		Expect(apply(one)).To(Succeed())
		Expect(os.ReadFile(jsoncPath)).To(BeEquivalentTo(moved))
		Expect(apply(withdrawn)).To(Succeed())
		Expect(os.ReadFile(jsoncPath)).To(BeEquivalentTo(perms("// my copy", makeRule+",")))
	})

	It("leaves the file alone when either of two identical rules could be the user's", func() {
		Expect(os.WriteFile(jsoncPath, []byte("{\n  // c\n}\n"), 0o600)).To(Succeed())
		Expect(apply(declared)).To(Succeed())
		denyMake := strings.Replace(makeRule, "allow", "deny", 1)
		edited := perms(makeRule+",", denyMake+",", makeRule+",", lsRule+",")
		Expect(os.WriteFile(jsoncPath, []byte(edited), 0o600)).To(Succeed())
		Expect(apply(withdrawn)).To(MatchError(ContainSubstring("could not tell")))
		Expect(os.ReadFile(jsoncPath)).To(BeEquivalentTo(edited))
	})

	It("does not delete the only copy of a rule once it carries the user's comment", func() {
		Expect(os.WriteFile(jsoncPath, []byte("{\n  // c\n}\n"), 0o600)).To(Succeed())
		one := AgentSpec{Name: AgentOpenCode, AllowedCommands: []string{"make"}}
		Expect(apply(one)).To(Succeed())
		replaced := perms("// mine", makeRule+",")
		Expect(os.WriteFile(jsoncPath, []byte(replaced), 0o600)).To(Succeed())

		// Adding a rule leaves the commented one where it is.
		Expect(apply(declared)).To(Succeed())
		Expect(os.ReadFile(jsoncPath)).To(BeEquivalentTo(perms("// mine", makeRule+",", lsRule+",")))

		Expect(apply(withdrawn)).To(MatchError(And(ContainSubstring("make *"), Not(ContainSubstring("ls *")))))
		Expect(apply(withdrawn)).To(Succeed())
		Expect(os.ReadFile(jsoncPath)).To(BeEquivalentTo(replaced))
	})

	It("sees the user's comment on a rule when the permissions key has a comment too", func() {
		Expect(os.WriteFile(jsoncPath, []byte("{\n  // c\n}\n"), 0o600)).To(Succeed())
		Expect(apply(AgentSpec{Name: AgentOpenCode, AllowedCommands: []string{"make"}})).To(Succeed())
		edited := strings.Replace(perms("// mine", makeRule+","), "  \"permissions\"", "  // my rules\n  \"permissions\"", 1)
		Expect(os.WriteFile(jsoncPath, []byte(edited), 0o600)).To(Succeed())
		Expect(apply(withdrawn)).To(MatchError(ContainSubstring("could not tell")))
		Expect(apply(withdrawn)).To(Succeed())
		Expect(os.ReadFile(jsoncPath)).To(BeEquivalentTo(edited))
	})

	DescribeTable("fails and keeps ownership while a second copy of a section hides DevEx's entry",
		func(agent, relPath, hide string) {
			env = newTestEnv(home, nil, agent)
			p := filepath.Join(home, relPath)
			Expect(apply(AgentSpec{Name: agent, AllowedCommands: []string{"make"}})).To(Succeed())
			written, err := os.ReadFile(p)
			Expect(err).NotTo(HaveOccurred())
			hidden := strings.TrimSuffix(string(written), "\n}\n") + ",\n  " + hide + "\n}\n"
			Expect(os.WriteFile(p, []byte(hidden), 0o600)).To(Succeed())
			Expect(apply(AgentSpec{Name: agent})).To(MatchError(ContainSubstring("duplicate JSON key")))
			Expect(os.ReadFile(p)).To(BeEquivalentTo(hidden))

			Expect(os.WriteFile(p, written, 0o600)).To(Succeed())
			Expect(apply(AgentSpec{Name: agent})).To(Succeed())
			Expect(os.ReadFile(p)).NotTo(ContainSubstring("make"))
		},
		Entry("claude", AgentClaude, ".claude/settings.json", `"permissions": {}`),
		Entry("gemini", AgentGemini, ".gemini/settings.json", `"tools": {}`),
		Entry("opencode", AgentOpenCode, ".config/opencode/opencode.json", `"permissions": []`),
	)

	DescribeTable("leaves two identical rules alone when a comment between them could belong to either",
		func(comment string) {
			Expect(os.WriteFile(jsoncPath, []byte("{\n  // c\n}\n"), 0o600)).To(Succeed())
			Expect(apply(AgentSpec{Name: AgentOpenCode, AllowedCommands: []string{"make"}})).To(Succeed())
			edited := perms(makeRule + ", " + comment + " " + makeRule)
			Expect(os.WriteFile(jsoncPath, []byte(edited), 0o600)).To(Succeed())
			Expect(apply(withdrawn)).To(MatchError(ContainSubstring("could not tell")))
			Expect(os.ReadFile(jsoncPath)).To(BeEquivalentTo(edited))
			Expect(apply(withdrawn)).To(Succeed())
			Expect(os.ReadFile(jsoncPath)).To(BeEquivalentTo(edited))
		},
		Entry("on one line", "/* my copy */"),
		Entry("from the first rule's line to the second's", "/* my\n copy */"),
	)

	It("still removes its other rule after an unclear one was left to the user", func() {
		denyMake := strings.Replace(makeRule, "allow", "deny", 1)
		Expect(os.WriteFile(jsoncPath, []byte(perms("// mine", makeRule+",", denyMake+",")), 0o600)).To(Succeed())
		Expect(apply(declared)).To(Succeed())
		denyLs := strings.Replace(lsRule, "allow", "deny", 1)
		edited := perms(makeRule+",", denyMake+",", makeRule+",", lsRule+",", denyLs+",", lsRule+",")
		Expect(os.WriteFile(jsoncPath, []byte(edited), 0o600)).To(Succeed())
		err := apply(withdrawn)
		Expect(err).To(MatchError(And(ContainSubstring("ls *"), Not(ContainSubstring("make *")))))
		Expect(os.ReadFile(jsoncPath)).To(BeEquivalentTo(edited))
		Expect(apply(withdrawn)).To(Succeed())
		Expect(os.ReadFile(jsoncPath)).To(BeEquivalentTo(perms(makeRule+",", denyMake+",", lsRule+",", denyLs+",", lsRule+",")))
	})

	It("does not remove a rule that holds a duplicate key", func() {
		Expect(os.WriteFile(jsoncPath, []byte("{\n  // c\n}\n"), 0o600)).To(Succeed())
		Expect(apply(declared)).To(Succeed())
		edited := perms(strings.Replace(makeRule, `"effect"`, `"effect": "deny", "effect"`, 1)+",", lsRule+",")
		Expect(os.WriteFile(jsoncPath, []byte(edited), 0o600)).To(Succeed())
		Expect(apply(withdrawn)).To(MatchError(ContainSubstring("duplicate JSON key")))
		Expect(os.ReadFile(jsoncPath)).To(BeEquivalentTo(edited))
	})

	It("still owns a written rule after two interrupted applies in a row", func() {
		env = newTestEnv(home, nil, "claude")
		settings := filepath.Join(home, ".claude", "settings.json")
		calls := 0
		saveManagedState = func(path string, state ManagedState) error {
			if calls++; calls == 2 {
				return errors.New("final save failed")
			}
			return SaveManagedState(path, state)
		}
		DeferCleanup(func() { saveManagedState, applyFilePlan = SaveManagedState, ApplyFilePlan })
		Expect(apply(AgentSpec{Name: AgentClaude, AllowedCommands: []string{"make"}})).To(HaveOccurred())
		saveManagedState = SaveManagedState

		applyFilePlan = func(_ FilePlan, beforeRename func(string) error) (string, error) {
			Expect(beforeRename("never renamed")).To(Succeed())
			panic("crash")
		}
		Expect(apply(AgentSpec{Name: AgentClaude, AllowedCommands: []string{"make", "ls"}})).To(MatchError(ContainSubstring("crash")))
		applyFilePlan = ApplyFilePlan

		Expect(apply(AgentSpec{Name: AgentClaude})).To(Succeed())
		Expect(os.ReadFile(settings)).NotTo(ContainSubstring("make"))
	})

	It("keeps DevEx's rules in opencode.json until opencode.jsonc holds them", func() {
		jsonPath := filepath.Join(dir, "opencode.json")
		deny := AgentSpec{Name: AgentOpenCode, DeniedCommands: []string{"rm"}}
		Expect(apply(deny)).To(Succeed())

		// opencode.jsonc returns with an owned rule DevEx can no longer place.
		statePath := filepath.Join(home, ".local", "state", "devex", "agents", "managed.json")
		state, err := LoadManagedState(statePath)
		Expect(err).NotTo(HaveOccurred())
		resolved, err := resolveCanonicalWriteTarget(jsoncPath)
		Expect(err).NotTo(HaveOccurred())
		state.Agents[AgentOpenCode].PermissionsOwned[resolved] = PermissionOwnership{
			Permissions: []OpenCodeRule{{Action: "shell", Resource: "make *", Effect: "allow"}},
		}
		Expect(SaveManagedState(statePath, state)).To(Succeed())
		Expect(os.WriteFile(jsoncPath, []byte(perms(makeRule+",", lsRule+",", makeRule+",")), 0o600)).To(Succeed())

		Expect(apply(deny)).To(MatchError(ContainSubstring("could not tell")))
		Expect(os.ReadFile(jsonPath)).To(ContainSubstring("rm *"))
		Expect(apply(deny)).To(Succeed())
		Expect(os.ReadFile(jsoncPath)).To(ContainSubstring("rm *"))
		Expect(os.ReadFile(jsonPath)).NotTo(ContainSubstring("rm *"))
	})

	It("keeps the user's blank lines in config.toml", func() {
		env = newTestEnv(home, nil, "codex")
		p := filepath.Join(home, ".codex", "config.toml")
		Expect(os.MkdirAll(filepath.Dir(p), 0o700)).To(Succeed())
		srv := func(n string) MCPServerSpec { return MCPServerSpec{Name: n, Transport: MCPTransportStdio, Command: n} }
		for _, user := range []string{"model = \"x\"\n", "model = \"x\"\n\n\n", "[mcp_servers.mine]\ncommand = \"m\"\n\n"} {
			Expect(os.WriteFile(p, []byte(user), 0o600)).To(Succeed())
			Expect(apply(AgentSpec{Name: AgentCodex, MCPServers: []MCPServerSpec{srv("a"), srv("b")}})).To(Succeed())
			Expect(apply(AgentSpec{Name: AgentCodex, MCPServers: []MCPServerSpec{srv("b"), srv("c")}})).To(Succeed())
			Expect(apply(AgentSpec{Name: AgentCodex})).To(Succeed())
			Expect(os.ReadFile(p)).To(BeEquivalentTo(user))
		}

		Expect(os.WriteFile(p, []byte("model = \"x\"\n"), 0o600)).To(Succeed())
		Expect(apply(AgentSpec{Name: AgentCodex, MCPServers: []MCPServerSpec{srv("a")}})).To(Succeed())
		withServer, err := os.ReadFile(p)
		Expect(err).NotTo(HaveOccurred())
		added := "\n\n[mcp_servers.mine]\ncommand = \"m\"\n\n"
		Expect(os.WriteFile(p, append(withServer, added...), 0o600)).To(Succeed())
		Expect(apply(AgentSpec{Name: AgentCodex})).To(Succeed())
		Expect(os.ReadFile(p)).To(BeEquivalentTo("model = \"x\"\n" + added))
	})
})

type failingWriter struct{}

func (failingWriter) Write([]byte) (int, error) { return 0, errors.New("write failed") }

var _ = Describe("UnifiedDiff", func() {
	It("falls back to a whole-block replacement for very large changes", func() {
		var before, after strings.Builder
		for i := 0; i < 3000; i++ {
			fmt.Fprintf(&before, "old %d\n", i)
			fmt.Fprintf(&after, "new %d\n", i)
		}
		diff := UnifiedDiff("big.md", before.String(), after.String())
		Expect(strings.Count(diff, "\n-old ")).To(Equal(3000))
		Expect(strings.Count(diff, "\n+new ")).To(Equal(3000))
	})

	It("marks lines without a trailing newline", func() {
		diff := UnifiedDiff("x", "a", "a\n")
		Expect(diff).To(ContainSubstring(`\ No newline at end of file`))
	})
})
