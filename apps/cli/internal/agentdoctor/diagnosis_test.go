package agentdoctor_test

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"

	"github.com/jameswlane/devex/apps/cli/internal/agentdoctor"
	"github.com/jameswlane/devex/apps/cli/internal/testhelper"
	sdk "github.com/jameswlane/devex/packages/plugin-sdk"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

func checkOne(probe agentdoctor.Probe, id string) agentdoctor.AgentReport {
	GinkgoHelper()
	specs, err := agentdoctor.FilterAgents([]string{id})
	Expect(err).NotTo(HaveOccurred())
	return findAgentReport(agentdoctor.Check(context.Background(), probe, specs), id)
}

func findBinary(probe agentdoctor.Probe, name string) string {
	path, _ := agentdoctor.FindBinary(probe, name)
	return path
}

var _ = Describe("Agent doctor under sudo", func() {
	var rootHome, aliceHome, systemBin string
	var plans []sdk.ExecutionPlan
	var blocked string // a file alice may not execute

	BeforeEach(func() {
		if runtime.GOOS == "windows" {
			Skip("Unix sudo elevation does not apply on Windows")
		}
		rootHome, aliceHome, systemBin = GinkgoT().TempDir(), GinkgoT().TempDir(), GinkgoT().TempDir()
		testhelper.SetProfileEnv(GinkgoT(), rootHome)
		for _, name := range []string{"CLAUDE_CONFIG_DIR", "MISE_DATA_DIR", "PNPM_HOME", "XDG_DATA_HOME"} {
			GinkgoT().Setenv(name, "")
		}
		GinkgoT().Setenv("PATH", systemBin)

		plans, blocked = nil, ""
		DeferCleanup(testhelper.FakePrivilegeAdapterInstall(func(_ context.Context, plan sdk.ExecutionPlan, streams sdk.OperationIO) error {
			plans = append(plans, plan)
			if blocked != "" && slices.Contains(plan.Args, blocked) {
				return exec.Command("/bin/sh", "-c", "exit 1").Run()
			}
			if streams.Stdout != nil {
				_, _ = streams.Stdout.Write([]byte("2.0.0\n"))
			}
			return nil
		}))
	})

	sudo := func() {
		DeferCleanup(testhelper.FakeSudo(rootHome, aliceHome, "alice", os.Geteuid()+100, os.Getegid()+100))
	}
	defaultProbe := func() agentdoctor.Probe {
		probe := agentdoctor.DefaultProbe()
		probe.SandboxProbe = okSandboxProbe(nil)
		return probe
	}

	DescribeTable("finds an agent installed only in the invoking user's home and runs it with the PATH it was found on",
		func(dir string) {
			sudo()
			binary := writeFakeBinary(filepath.Join(aliceHome, filepath.FromSlash(dir)), "claude", "exit 0")

			claude := checkOne(defaultProbe(), "claude")
			Expect(claude.Installed).To(BeTrue())
			Expect(claude.ResolvedPath).To(Equal(binary))
			Expect(claude.Version).To(Equal("2.0.0"))
			Expect(claude.LoginState).To(Equal(agentdoctor.LoginStateLoggedIn))

			plans = nil
			Expect(agentdoctor.DefaultLoginRunner()(context.Background(), binary, []string{"auth", "login"}, nil, nil, nil)).To(Succeed())
			Expect(plans).To(HaveLen(1))
			Expect(plans[0].IntendedUser.Username).To(Equal("alice"))
			Expect(plans[0].Env).To(ContainElement(And(HavePrefix("PATH="), ContainSubstring(filepath.Dir(binary)), ContainSubstring(systemBin))))
		},
		Entry("the usual user bin folder", ".local/bin"),
		Entry("OpenCode's folder", ".opencode/bin"),
		Entry("Kimi Code's folder", ".kimi-code/bin"),
		Entry("npm's user prefix", ".npm-global/bin"),
	)

	It("puts the user's folders before sudo's, but keeps the user's own PATH order when sudo kept it", func() {
		sudo()
		system := writeFakeBinary(systemBin, "claude", "exit 0")
		user := writeFakeBinary(filepath.Join(aliceHome, ".local", "bin"), "claude", "exit 0")
		Expect(findBinary(defaultProbe(), "claude")).To(Equal(user))

		GinkgoT().Setenv("PATH", strings.Join([]string{systemBin, filepath.Join(aliceHome, "go", "bin")}, ":"))
		Expect(findBinary(defaultProbe(), "claude")).To(Equal(system))
	})

	It("skips a file only root may execute", func() {
		sudo()
		blocked = writeFakeBinary(systemBin, "claude", "exit 0")
		GinkgoT().Setenv("PATH", strings.Join([]string{systemBin, filepath.Join(aliceHome, ".local", "bin")}, ":"))
		user := writeFakeBinary(filepath.Join(aliceHome, ".local", "bin"), "claude", "exit 0")
		Expect(findBinary(defaultProbe(), "claude")).To(Equal(user))
	})

	It("doesn't look outside PATH without sudo", func() {
		writeFakeBinary(filepath.Join(rootHome, ".local", "bin"), "claude", "exit 0")
		probe := defaultProbe()
		Expect(probe.Getenv("PATH")).To(Equal(systemBin))
		Expect(checkOne(probe, "claude").Installed).To(BeFalse())
	})
})

var _ = Describe("Agent doctor npm installs", func() {
	var home, nativeBin, npmPrefix, project string

	// install adds a claude package to modules and links it into bin, as npm does.
	install := func(modules, bin string) {
		cli := writeFakeBinary(filepath.Join(modules, "@anthropic-ai", "claude-code"), "cli.js", `echo "1.0.0"`)
		Expect(os.MkdirAll(bin, 0o755)).To(Succeed())
		Expect(os.Symlink(cli, filepath.Join(bin, "claude"))).To(Succeed())
	}

	BeforeEach(func() {
		if runtime.GOOS == "windows" {
			Skip("POSIX shell script fake binaries require Unix")
		}
		home = GinkgoT().TempDir()
		nativeBin = filepath.Join(home, ".local", "bin")
		npmPrefix = filepath.Join(home, "npm")
		project = filepath.Join(home, "proj")
		writeFakeBinary(nativeBin, "claude", `echo "2.0.0"`)
		writeFakeBinary(nativeBin, "node", `echo "v22.14.0"`)
		writeFakeBinary(nativeBin, "npm", `[ "$*" = "prefix -g" ] && echo "`+npmPrefix+`"`)
		install(filepath.Join(npmPrefix, "lib", "node_modules"), filepath.Join(npmPrefix, "bin"))
		install(filepath.Join(project, "node_modules"), filepath.Join(project, "node_modules", ".bin"))
	})

	It("reports a project's node_modules/.bin as project-local and never suggests npm uninstall -g for it", func() {
		localBin := filepath.Join(project, "node_modules", ".bin")
		for _, dirs := range [][]string{{localBin, nativeBin}, {nativeBin, localBin}} {
			probe := makeOSBackedProbe(home, dirs, nil, okSandboxProbe(nil), nil)
			claude := checkOne(probe, "claude")
			Expect(claude.ShadowedByNPM).To(BeFalse())
			Expect(claude.PathMatches).To(ConsistOf(
				And(HaveField("Path", filepath.Join(localBin, "claude")), HaveField("ProjectDir", project), HaveField("IsNPMGlobal", false)),
				And(HaveField("Path", filepath.Join(nativeBin, "claude")), HaveField("ProjectDir", ""), HaveField("IsNPMGlobal", false)),
			))
			Expect(claude.Problems).To(ConsistOf(And(
				HaveField("Code", "project_local_install"),
				HaveField("Fix", And(ContainSubstring("Remove "+localBin+" from PATH"), ContainSubstring(project), Not(ContainSubstring("npm uninstall -g")))),
			)))
		}
	})

	It("still reports a global copy that a project-local one hides", func() {
		probe := makeOSBackedProbe(home, []string{filepath.Join(project, "node_modules", ".bin"), filepath.Join(npmPrefix, "bin"), nativeBin}, nil, okSandboxProbe(nil), nil)
		claude := checkOne(probe, "claude")
		Expect(claude.ShadowedByNPM).To(BeTrue())
		Expect(claude.Problems).To(ConsistOf(
			HaveField("Code", "project_local_install"),
			And(HaveField("Code", "npm_shadowing"), HaveField("Fix", ContainSubstring("npm uninstall -g @anthropic-ai/claude-code"))),
		))
	})

	It("doesn't call a package global when it is outside npm's prefix", func() {
		other := filepath.Join(home, "other-node")
		install(filepath.Join(other, "lib", "node_modules"), filepath.Join(other, "bin"))
		dirs := []string{filepath.Join(other, "bin"), nativeBin}

		claude := checkOne(makeOSBackedProbe(home, dirs, nil, okSandboxProbe(nil), nil), "claude")
		Expect(claude.PathMatches[0].IsNPMGlobal).To(BeFalse())
		Expect(claude.Problems).To(ConsistOf(HaveField("Code", "path_order")))

		env := map[string]string{"NPM_CONFIG_PREFIX": other}
		claude = checkOne(makeOSBackedProbe(home, dirs, env, okSandboxProbe(nil), nil), "claude")
		Expect(claude.PathMatches[0].IsNPMGlobal).To(BeTrue())
	})
})

var _ = Describe("Agent doctor MCP config positions", func() {
	DescribeTable("reports malformed files",
		func(agent, path, content, want string) {
			if runtime.GOOS == "windows" {
				Skip("POSIX shell script fake binaries require Unix")
			}
			home := GinkgoT().TempDir()
			binDir := filepath.Join(home, "bin")
			writeFakeBinary(binDir, agent, `echo "1.0.0"`)
			file := filepath.Join(home, filepath.FromSlash(path))
			Expect(os.MkdirAll(filepath.Dir(file), 0o700)).To(Succeed())
			Expect(os.WriteFile(file, []byte(content), 0o600)).To(Succeed())

			report := checkOne(makeOSBackedProbe(home, []string{binDir}, nil, okSandboxProbe(nil), nil), agent)
			Expect(report.MCPConfigs).To(HaveLen(1))
			Expect(report.MCPConfigs[0].Error).To(HavePrefix(want))
			if want == "" {
				Expect(report.MCPConfigs[0]).To(HaveField("Status", agentdoctor.MCPStatusOK))
				Expect(report.MCPConfigs[0].Error).To(BeEmpty())
			}
		},
		Entry("broken second YAML document", "goose", ".config/goose/config.yaml", "extensions: {}\n---\nbroken: [unclosed\n", "invalid: syntax error at line"),
		Entry("valid second YAML document", "goose", ".config/goose/config.yaml", "extensions: {}\n---\na: 1\n", "invalid: more than one YAML document (the second starts at line 2)"),
		Entry("one YAML document with markers", "goose", ".config/goose/config.yaml", "---\nextensions: {}\n...\n", ""),
		Entry("empty YAML file", "goose", ".config/goose/config.yaml", "", ""),
		Entry("lone comma in a JSONC object", "opencode", ".config/opencode/opencode.jsonc", `{"mcp":{,}}`, "invalid: syntax error at line 1, column 9"),
		Entry("lone comma after a comment", "opencode", ".config/opencode/opencode.jsonc", `{"mcp":{/* a */ ,}}`, "invalid: syntax error at line 1, column 17"),
		Entry("lone comma in a JSONC array", "opencode", ".config/opencode/opencode.jsonc", `{"a":[,]}`, "invalid: syntax error at line 1, column 7"),
		Entry("doubled trailing comma", "opencode", ".config/opencode/opencode.jsonc", `{"a":[1,,]}`, "invalid: syntax error at line 1, column 9"),
		Entry("trailing commas after every kind of member", "opencode", ".config/opencode/opencode.jsonc", `{"a":[1,],"b":["x" /* c */ ,],"c":[[],],"d":[true,],}`, ""),
		Entry("invalid last byte", "gemini", ".gemini/settings.json", `{"mcpServers":!`, "invalid: syntax error at line 1, column 15"),
		Entry("invalid byte before the end", "gemini", ".gemini/settings.json", `{"mcpServers":!}`, "invalid: syntax error at line 1, column 15"),
		Entry("input that ends too early", "gemini", ".gemini/settings.json", `{"mcpServers":{}`, "invalid: syntax error at line 1, column 17"),
		Entry("literal that ends too early", "gemini", ".gemini/settings.json", `{"a":tru`, "invalid: syntax error at line 1, column 9"),
		Entry("array instead of an object", "gemini", ".gemini/settings.json", "\n  []", "invalid: unexpected value type at line 2, column 3"),
		Entry("string instead of an object", "gemini", ".gemini/settings.json", `"abc"`, "invalid: unexpected value type at line 1, column 1"),
	)

	It("never reads an MCP config that links to a credential file", func() {
		if runtime.GOOS == "windows" {
			Skip("POSIX shell script fake binaries require Unix")
		}
		home := GinkgoT().TempDir()
		binDir := filepath.Join(home, "bin")
		writeFakeBinary(binDir, "gemini", `echo "1.0.0"`)
		Expect(os.MkdirAll(filepath.Join(home, ".gemini"), 0o700)).To(Succeed())
		Expect(os.WriteFile(filepath.Join(home, ".gemini", "oauth_creds.json"), []byte(`{"token":"x"}`), 0o600)).To(Succeed())
		settings := filepath.Join(home, ".gemini", "settings.json")
		Expect(os.Symlink("oauth_creds.json", settings)).To(Succeed())

		var read []string
		probe := makeOSBackedProbe(home, []string{binDir}, nil, okSandboxProbe(nil), func(path string) { read = append(read, path) })
		gemini := checkOne(probe, "gemini")
		Expect(read).NotTo(ContainElement(settings))
		Expect(gemini.MCPConfigs).To(ConsistOf(HaveField("Error", "invalid: links to a credential file")))
	})
})

var _ = Describe("Agent doctor binary lookup", func() {
	It("skips a file the user may not execute", func() {
		if runtime.GOOS == "windows" || os.Geteuid() == 0 {
			Skip("needs Unix file modes and a user other than root")
		}
		home := GinkgoT().TempDir()
		// The owner may not execute this file, although others may.
		blocked := writeFakeBinary(filepath.Join(home, "a"), "claude", "exit 0")
		Expect(os.Chmod(blocked, 0o611)).To(Succeed())
		usable := writeFakeBinary(filepath.Join(home, "b"), "claude", "exit 0")
		GinkgoT().Setenv("PATH", filepath.Dir(blocked)+":"+filepath.Dir(usable))

		Expect(findBinary(agentdoctor.DefaultProbe(), "claude")).To(Equal(usable))
	})

	It("follows PATHEXT order on Windows", func() {
		dir := GinkgoT().TempDir()
		for _, name := range []string{"claude", "claude.bat", "claude.cmd"} {
			Expect(os.WriteFile(filepath.Join(dir, name), nil, 0o600)).To(Succeed())
		}
		find := func(pathext string) string {
			probe := makeOSBackedProbe(dir, []string{dir}, map[string]string{"PATHEXT": pathext}, okSandboxProbe(nil), nil)
			probe.GOOS = "windows"
			return filepath.Base(findBinary(probe, "claude"))
		}
		Expect(find("")).To(Equal("claude.bat"))
		Expect(find(".COM;.EXE;.BAT;.CMD")).To(Equal("claude.bat"))
		Expect(find(".CMD;.BAT")).To(Equal("claude.cmd"))
		Expect(find(".EXE")).To(Equal("claude"))
	})

	It("keeps only the start of an agent's output", func() {
		if runtime.GOOS == "windows" {
			Skip("POSIX shell script fake binaries require Unix")
		}
		binary := writeFakeBinary(GinkgoT().TempDir(), "claude", `echo "2.0.0"; i=0; while [ $i -lt 3000 ]; do echo "0123456789012345678901234567890123456789"; i=$((i+1)); done`)
		out, err := agentdoctor.DefaultProbe().Run(context.Background(), binary)
		Expect(err).NotTo(HaveOccurred())
		Expect(out).To(HaveLen(64 << 10))
		Expect(string(out)).To(HavePrefix("2.0.0\n"))
	})
})
