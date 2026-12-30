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
	"github.com/jameswlane/devex/apps/cli/internal/skillpacks"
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

// installSkill writes a claude skill to dir and returns its lock file entry.
func installSkill(dir, name string) skillpacks.InstalledSkill {
	GinkgoHelper()
	Expect(os.MkdirAll(dir, 0o750)).To(Succeed())
	Expect(os.WriteFile(filepath.Join(dir, "SKILL.md"), []byte(name+"\n"), 0o600)).To(Succeed())
	snap, err := skillpacks.SnapshotFromDir(dir, name)
	Expect(err).NotTo(HaveOccurred())
	return skillpacks.InstalledSkill{
		Pack: "tstack", Skill: name, Agent: "claude", Scope: "user", Destination: dir, SHA: strings.Repeat("a", 40), Files: snap.FileRecords(),
	}
}

// saveSkills writes a lock file with skills and returns its path.
func saveSkills(home string, skills ...skillpacks.InstalledSkill) string {
	GinkgoHelper()
	lock := skillpacks.NewLockFile()
	for _, skill := range skills {
		lock.Skills[skillpacks.DestinationKey(skill.Destination)] = skill
	}
	path := filepath.Join(home, "state", skillpacks.LockFileName)
	Expect(skillpacks.SaveLock(path, lock)).To(Succeed())
	return path
}

func skillProblems(probe agentdoctor.Probe) []agentdoctor.Problem {
	GinkgoHelper()
	specs, err := agentdoctor.FilterAgents([]string{"claude"})
	Expect(err).NotTo(HaveOccurred())
	return slices.DeleteFunc(agentdoctor.Check(context.Background(), probe, specs).Problems, func(p agentdoctor.Problem) bool {
		return !strings.HasPrefix(p.Code, "skill_pack")
	})
}

var _ = Describe("Agent doctor skill pack problems", func() {
	var home string
	var probe agentdoctor.Probe

	BeforeEach(func() {
		home = GinkgoT().TempDir()
		probe = makeOSBackedProbe(home, nil, nil, okSandboxProbe(nil), nil)
	})

	It("reports a skill it can't read, and still lists the pack", func() {
		if runtime.GOOS == "windows" || os.Geteuid() == 0 {
			Skip("needs a file mode that stops this user from reading")
		}
		good := installSkill(filepath.Join(home, "skills", "council"), "council")
		locked := installSkill(filepath.Join(home, "skills", "file-pr"), "file-pr")
		probe.SkillPackUserLockPath = saveSkills(home, good, locked)
		setMode(filepath.Join(locked.Destination, "SKILL.md"), 0)

		report := agentdoctor.Check(context.Background(), probe, nil)
		Expect(report.SkillPacks).To(ConsistOf(And(
			HaveField("Skills", []string{"council", "file-pr"}),
			HaveField("LocallyEdited", BeEmpty()),
		)))
		Expect(skillProblems(probe)).To(ConsistOf(agentdoctor.Problem{
			Code:    "skill_pack",
			Agent:   "claude",
			Summary: "could not check skill file-pr from tstack in " + locked.Destination + ": permission denied",
			Fix:     "Make sure that your user can read " + locked.Destination + " and every file in it",
		}))
	})

	It("reports a skill that is gone, with the command that installs it again", func() {
		gone := installSkill(filepath.Join(home, "skills", "council"), "council")
		probe.SkillPackUserLockPath = saveSkills(home, gone)
		Expect(os.RemoveAll(gone.Destination)).To(Succeed())

		Expect(skillProblems(probe)).To(ConsistOf(agentdoctor.Problem{
			Code:    "skill_pack",
			Agent:   "claude",
			Summary: "skill council from tstack is missing: " + gone.Destination + " doesn't exist",
			Fix:     `Run "devex agent skills update tstack --agent claude --scope user" to install it again`,
		}))
	})

	It("reports a lock file it can't use, but not one that doesn't exist", func() {
		probe.SkillPackUserLockPath = filepath.Join(home, "missing.json")
		Expect(skillProblems(probe)).To(BeEmpty())

		probe.SkillPackUserLockPath = filepath.Join(home, "broken.json")
		Expect(os.WriteFile(probe.SkillPackUserLockPath, []byte("{"), 0o600)).To(Succeed())
		Expect(skillProblems(probe)).To(ConsistOf(And(
			HaveField("Code", "skill_pack_lock"),
			HaveField("Summary", HavePrefix("could not check the skill packs in "+probe.SkillPackUserLockPath+": unexpected end")),
		)))
		table := agentdoctor.FormatTable(agentdoctor.Check(context.Background(), probe, nil), nil)
		Expect(table).To(ContainSubstring("  1. could not check the skill packs in "))

		probe.SkillPackUserLockPath = home
		Expect(skillProblems(probe)).To(ConsistOf(HaveField("Summary", HaveSuffix("not a regular file"))))
	})
})

// setMode changes path's mode and gives it back to its owner after the spec.
func setMode(path string, mode os.FileMode) {
	GinkgoHelper()
	Expect(os.Chmod(path, mode)).To(Succeed())
	DeferCleanup(os.Chmod, path, os.FileMode(0o600))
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

	It("calls an MCP config that only root may read unreadable", func() {
		sudo()
		writeFakeBinary(filepath.Join(aliceHome, ".local", "bin"), "gemini", "exit 0")
		settings := filepath.Join(aliceHome, ".gemini", "settings.json")
		Expect(os.MkdirAll(filepath.Dir(settings), 0o750)).To(Succeed())
		Expect(os.WriteFile(settings, []byte("{}"), 0o600)).To(Succeed())
		Expect(checkOne(defaultProbe(), "gemini").MCPConfigs).To(ConsistOf(HaveField("Status", agentdoctor.MCPStatusOK)))

		blocked = settings
		Expect(checkOne(defaultProbe(), "gemini").MCPConfigs).To(ConsistOf(HaveField("Error", "invalid: unreadable file")))
	})

	It("reports a skill that only root may read", func() {
		sudo()
		skill := installSkill(filepath.Join(aliceHome, ".claude", "skills", "council"), "council")
		probe := defaultProbe()
		probe.SkillPackUserLockPath = saveSkills(aliceHome, skill)
		Expect(skillProblems(probe)).To(BeEmpty())

		blocked = filepath.Join(skill.Destination, "SKILL.md")
		Expect(skillProblems(probe)).To(ConsistOf(And(
			HaveField("Code", "skill_pack"),
			HaveField("Summary", And(ContainSubstring("could not check skill council"), ContainSubstring("permission denied"))),
		)))

		// The lock file doesn't know about a file that someone added.
		blocked = filepath.Join(skill.Destination, "added.md")
		Expect(os.WriteFile(blocked, nil, 0o600)).To(Succeed())
		Expect(skillProblems(probe)).To(HaveLen(1))

		// Someone who deletes a file from a skill edits it.
		Expect(os.Remove(blocked)).To(Succeed())
		Expect(skillProblems(probe)).To(BeEmpty())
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
		Entry("broken second YAML document", "goose", ".config/goose/config.yaml", "extensions: {}\n---\nbroken: [unclosed\n", "invalid: syntax error at line 3"),
		Entry("YAML: unclosed list", "goose", ".config/goose/config.yaml", "a: 1\nb: 2\nc: [x\nd: 3\n", "invalid: syntax error at line 3"),
		Entry("YAML: unclosed list on line 1", "goose", ".config/goose/config.yaml", "a: [x\n", "invalid: syntax error at line 1"),
		Entry("YAML: tab on line 1", "goose", ".config/goose/config.yaml", "\ta: 1\n", "invalid: syntax error at line 1"),
		Entry("YAML: tab on line 2", "goose", ".config/goose/config.yaml", "a: 1\n\tb: 2\n", "invalid: syntax error at line 2"),
		Entry("YAML: tab on line 4", "goose", ".config/goose/config.yaml", "a:\n  b: 1\n  c: 2\n\td: 3\n", "invalid: syntax error at line 4"),
		Entry("YAML: key at the wrong depth", "goose", ".config/goose/config.yaml", "a: 1\nb:\n    c: 1\n    d: 2\n  e: 3\n", "invalid: syntax error at line 5"),
		Entry("YAML: key at the wrong depth in the top mapping", "goose", ".config/goose/config.yaml", "a: 1\nb: 2\n  c: 3\n", "invalid: syntax error at line 3"),
		Entry("YAML: key indented under a finished value", "goose", ".config/goose/config.yaml", "a: 1\nb: 2\n c:\n", "invalid: syntax error at line 3"),
		Entry("YAML: two values on one line", "goose", ".config/goose/config.yaml", "a: 1\nb: 2\nc: d: e\n", "invalid: syntax error at line 3"),
		Entry("YAML: two values on line 1", "goose", ".config/goose/config.yaml", "a: b: c\n", "invalid: syntax error at line 1"),
		Entry("YAML: text after a quoted value", "goose", ".config/goose/config.yaml", "a: 1\nb:\n  c: 2\n  d: \"x\" y\n", "invalid: syntax error at line 4"),
		Entry("YAML: line without a colon", "goose", ".config/goose/config.yaml", "a: 1\nfoo\nb: 2\n", "invalid: syntax error at line 2"),
		Entry("YAML: unclosed quote", "goose", ".config/goose/config.yaml", "a: 1\nb: 2\nc: \"x\nd: 3\n", "invalid: syntax error at line 3"),
		Entry("YAML: unclosed quote on line 1", "goose", ".config/goose/config.yaml", "a: \"x\nb: 1\n", "invalid: syntax error at line 1"),
		Entry("YAML: list item in a mapping", "goose", ".config/goose/config.yaml", "a:\n  b: 1\n  c: 2\n  - d\n", "invalid: syntax error at line 4"),
		Entry("YAML: mapping key in a list", "goose", ".config/goose/config.yaml", "a:\n  - b\n  - c\n  d: 1\n", "invalid: syntax error at line 4"),
		Entry("YAML: undefined tag", "goose", ".config/goose/config.yaml", "a: 1\nb: !x!y z\n", "invalid: syntax error at line 2"),
		Entry("YAML: stray bracket", "goose", ".config/goose/config.yaml", "a: 1\nb: 2\n]\n", "invalid: syntax error at line 3"),
		Entry("YAML: unknown anchor", "goose", ".config/goose/config.yaml", "a: 1\nb: *x\n", "invalid: syntax error at line 2"),
		Entry("YAML: reserved character", "goose", ".config/goose/config.yaml", "a: 1\nb: @x\n", "invalid: syntax error at line 2"),
		Entry("YAML: control character", "goose", ".config/goose/config.yaml", "a: 1\nb: \x01\n", "invalid: syntax error at line 2"),
		Entry("YAML: invalid UTF-8", "goose", ".config/goose/config.yaml", "a: 1\nb: \xff\n", "invalid: syntax error at line 2"),
		Entry("YAML: Windows line ends", "goose", ".config/goose/config.yaml", "a: 1\r\nb: 2\r\nc: [x\r\n", "invalid: syntax error at line 3"),
		Entry("YAML: byte order mark", "goose", ".config/goose/config.yaml", "\ufeffa: 1\nb: d: e\n", "invalid: syntax error at line 2"),
		Entry("YAML: reserved character in a list over several lines", "goose", ".config/goose/config.yaml", "a: [\n  1,\n  2,\n  @x\n]\n", "invalid: syntax error at line 4"),
		Entry("YAML: comment and blank lines before the error", "goose", ".config/goose/config.yaml", "# x\n\na: 1\n\n# y\nb: [x\n", "invalid: syntax error at line 6"),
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
