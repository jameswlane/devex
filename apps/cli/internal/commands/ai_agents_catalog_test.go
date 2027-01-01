package commands_test

import (
	"bytes"
	"context"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"time"

	shipconfig "github.com/jameswlane/devex/apps/cli/config"
	"github.com/jameswlane/devex/apps/cli/internal/agentapi"
	"github.com/jameswlane/devex/apps/cli/internal/commands"
	"github.com/jameswlane/devex/apps/cli/internal/config"
	"github.com/jameswlane/devex/apps/cli/internal/mocks"
	"github.com/jameswlane/devex/apps/cli/internal/platform"
	"github.com/jameswlane/devex/apps/cli/internal/presence"
	"github.com/jameswlane/devex/apps/cli/internal/testhelper"
	"github.com/jameswlane/devex/apps/cli/internal/types"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"github.com/spf13/viper"
	"gopkg.in/yaml.v3"
)

var _ = Describe("AI Coding Agents catalog", func() {
	var (
		homeDir  string
		settings config.CrossPlatformSettings
		agents   map[string]types.CrossPlatformApp
		files    []string
	)

	BeforeEach(func() {
		viper.Reset()
		DeferCleanup(viper.Reset)
		DeferCleanup(types.PinCatalogOSForTesting("linux"))
		DeferCleanup(types.PinCatalogPlatformForTesting(platform.DetectionResult{
			OS:               "linux",
			Distribution:     "ubuntu",
			DistributionLike: []string{"debian"},
			Version:          "24.04",
		}))
		DeferCleanup(types.PinCatalogArchForTesting("amd64"))

		homeDir = GinkgoT().TempDir()
		testhelper.SetProfileEnv(GinkgoT(), homeDir)
		GinkgoT().Setenv("DEVEX_TEAM_CONFIG_DIR", "")
		GinkgoT().Setenv("DEVEX_ENV", "dev")

		settings = config.CrossPlatformSettings{HomeDir: homeDir}
		Expect(config.WriteDefaultConfig(settings.GetConfigDir())).To(Succeed())

		loaded, err := config.LoadCrossPlatformSettingsContext(context.Background(), homeDir)
		Expect(err).NotTo(HaveOccurred())
		settings = loaded

		agents = map[string]types.CrossPlatformApp{}
		files = nil
		Expect(fs.WalkDir(shipconfig.Files, "applications/ai-agents", func(path string, entry fs.DirEntry, walkErr error) error {
			if walkErr != nil || entry.IsDir() || filepath.Ext(path) != ".yaml" {
				return walkErr
			}
			data, readErr := fs.ReadFile(shipconfig.Files, path)
			if readErr != nil {
				return readErr
			}
			var app types.CrossPlatformApp
			if unmarshalErr := yaml.Unmarshal(data, &app); unmarshalErr != nil {
				return unmarshalErr
			}
			if app.Category != "AI Coding Agents" && app.Category != "Local Models" {
				return nil
			}
			agents[app.Name] = app
			files = append(files, filepath.Base(path))
			return nil
		})).To(Succeed())
		sort.Strings(files)
	})

	It("leaves grok and agent links the Cursor CLI owns when uninstalling Grok Build", func() {
		if runtime.GOOS == "windows" {
			Skip("the Linux uninstall command runs under sh")
		}
		home := GinkgoT().TempDir()
		mk := func(dir string) string {
			path := filepath.Join(home, dir)
			Expect(os.MkdirAll(path, 0o755)).To(Succeed())
			return path
		}
		localBin, grokBin, downloads, cursor := mk(".local/bin"), mk(".grok/bin"), mk(".grok/downloads"), mk(".cursor/bin")
		Expect(os.WriteFile(filepath.Join(downloads, "grok-1.0.0"), []byte("#!/bin/sh\n"), 0o755)).To(Succeed())
		Expect(os.Symlink("../downloads/grok-1.0.0", filepath.Join(grokBin, "grok"))).To(Succeed())
		Expect(os.Symlink(filepath.Join(grokBin, "grok"), filepath.Join(localBin, "grok"))).To(Succeed())
		// The Cursor CLI switched agent to its own shim.
		Expect(os.Symlink(filepath.Join(cursor, "agent"), filepath.Join(grokBin, "agent"))).To(Succeed())
		Expect(os.Symlink(filepath.Join(cursor, "agent"), filepath.Join(localBin, "agent"))).To(Succeed())

		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		DeferCleanup(cancel)
		grokOpt, ok := agents["Grok Build"].SelectedOptionForPlatform("linux", platform.DetectionResult{OS: "linux", Distribution: "ubuntu", Architecture: "amd64"})
		Expect(ok).To(BeTrue())
		cmd := exec.CommandContext(ctx, "sh", "-c", grokOpt.UninstallCommand())
		cmd.Env = []string{"HOME=" + home, "PATH=/usr/bin:/bin"}
		output, err := cmd.CombinedOutput()
		Expect(err).NotTo(HaveOccurred(), string(output))

		_, err = os.Lstat(filepath.Join(localBin, "grok"))
		Expect(os.IsNotExist(err)).To(BeTrue())
		_, err = os.Lstat(filepath.Join(grokBin, "grok"))
		Expect(os.IsNotExist(err)).To(BeTrue())
		target, err := os.Readlink(filepath.Join(localBin, "agent"))
		Expect(err).NotTo(HaveOccurred())
		Expect(target).To(Equal(filepath.Join(cursor, "agent")))
		target, err = os.Readlink(filepath.Join(grokBin, "agent"))
		Expect(err).NotTo(HaveOccurred())
		Expect(target).To(Equal(filepath.Join(cursor, "agent")))
	})

	It("fails Grok Build's uninstall when one of its own links cannot be removed", func() {
		if runtime.GOOS == "windows" || os.Geteuid() == 0 {
			Skip("needs a non-root sh to make a directory unwritable")
		}
		home := GinkgoT().TempDir()
		localBin, grokBin := filepath.Join(home, ".local", "bin"), filepath.Join(home, ".grok", "bin")
		Expect(os.MkdirAll(localBin, 0o755)).To(Succeed())
		Expect(os.MkdirAll(grokBin, 0o755)).To(Succeed())
		Expect(os.Symlink(filepath.Join(grokBin, "grok"), filepath.Join(localBin, "grok"))).To(Succeed())
		Expect(os.Chmod(localBin, 0o555)).To(Succeed())
		DeferCleanup(os.Chmod, localBin, os.FileMode(0o755))

		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		DeferCleanup(cancel)
		grokOpt, ok := agents["Grok Build"].SelectedOptionForPlatform("linux", platform.DetectionResult{OS: "linux", Distribution: "ubuntu", Architecture: "amd64"})
		Expect(ok).To(BeTrue())
		cmd := exec.CommandContext(ctx, "sh", "-c", grokOpt.UninstallCommand())
		cmd.Env = []string{"HOME=" + home, "PATH=/usr/bin:/bin"}
		Expect(cmd.Run()).To(HaveOccurred())
	})

	It("offers Amp's npm-based options only where @ampcode/cli ships a native binary (#983)", func() {
		var npmBased []types.InstallOption
		for _, opt := range agents["Amp"].Install {
			switch opt.Provider {
			case "mise", "npm", "pnpm":
				npmBased = append(npmBased, opt)
			}
		}
		Expect(npmBased).To(HaveLen(3))

		glibc := func(arch string) platform.DetectionResult {
			return platform.DetectionResult{OS: "linux", Distribution: "ubuntu", Architecture: arch, Libc: platform.LibcGlibc}
		}
		alpine := func(arch string) platform.DetectionResult {
			return platform.DetectionResult{OS: "linux", Distribution: "alpine", Architecture: arch, Libc: platform.LibcMusl}
		}
		for _, opt := range npmBased {
			provider := opt.Provider
			Expect(opt.MatchesHost("linux", glibc("amd64"))).To(BeTrue(), provider)
			Expect(opt.MatchesHost("linux", glibc("arm64"))).To(BeTrue(), provider)
			Expect(opt.MatchesHost("darwin", platform.DetectionResult{OS: "darwin", Architecture: "arm64"})).To(BeTrue(), provider)
			Expect(opt.MatchesHost("darwin", platform.DetectionResult{OS: "darwin", Architecture: "amd64"})).To(BeTrue(), provider)
			Expect(opt.MatchesHost("linux", alpine("amd64"))).To(BeFalse(), provider)
			Expect(opt.MatchesHost("linux", alpine("arm64"))).To(BeFalse(), provider)
			Expect(opt.MatchesHost("windows", platform.DetectionResult{OS: "windows", Architecture: "amd64"})).To(BeTrue(), provider)
			Expect(opt.MatchesHost("windows", platform.DetectionResult{OS: "windows", Architecture: "arm64"})).To(BeFalse(), provider)
		}

		_, ok := agents["Amp"].SelectedOptionForPlatform("windows", platform.DetectionResult{OS: "windows", Architecture: "arm64"})
		Expect(ok).To(BeFalse())
	})

	Describe("uninstall commands run against a temporary home", func() {
		var home string
		BeforeEach(func() {
			if runtime.GOOS == "windows" || os.Geteuid() == 0 {
				Skip("the Linux uninstall commands run under a non-root sh")
			}
			home = GinkgoT().TempDir()
		})
		linuxUninstall := func(name string) string {
			opt, ok := agents[name].SelectedOptionForPlatform("linux", platform.DetectionResult{OS: "linux", Distribution: "ubuntu", Architecture: "amd64"})
			Expect(ok).To(BeTrue(), name)
			return opt.UninstallCommand()
		}
		run := func(name string) error {
			ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
			DeferCleanup(cancel)
			cmd := exec.CommandContext(ctx, "sh", "-c", linuxUninstall(name))
			cmd.Env = []string{"HOME=" + home, "PATH=/usr/bin:/bin", "DEVEX_LOCK_WAIT_SECONDS=1"}
			out, err := cmd.CombinedOutput()
			GinkgoWriter.Println(string(out))
			return err
		}
		touch := func(rel string) string {
			path := filepath.Join(home, rel)
			Expect(os.MkdirAll(filepath.Dir(path), 0o755)).To(Succeed())
			Expect(os.WriteFile(path, []byte("x"), 0o755)).To(Succeed())
			return path
		}
		gone := func(path string) bool {
			_, err := os.Lstat(path)
			return os.IsNotExist(err)
		}

		It("removes Muse Code's launcher state once it holds the update lock", func() {
			files := []string{touch(".local/bin/muse"), touch(".local/bin/muse-bin-1.0"), touch(".local/bin/.muse-version"), touch(".local/bin/.muse-release-info.json")}
			Expect(run("Muse Code")).To(Succeed())
			for _, f := range files {
				Expect(gone(f)).To(BeTrue(), f)
			}
			Expect(gone(filepath.Join(home, ".local/bin/.muse-update-lock"))).To(BeTrue())
		})

		It("fails Muse Code's uninstall and keeps its files while an update holds the lock", func() {
			muse := touch(".local/bin/muse")
			touch(".local/bin/.muse-update-lock/pid")
			Expect(run("Muse Code")).To(HaveOccurred())
			Expect(gone(muse)).To(BeFalse())
		})

		It("treats XDG_BIN_DIR naming ~/bin as one Harn directory", func() {
			harn := touch("bin/harn")
			ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
			DeferCleanup(cancel)
			cmd := exec.CommandContext(ctx, "sh", "-c", linuxUninstall("Harn"))
			cmd.Env = []string{"HOME=" + home, "PATH=/usr/bin:/bin", "XDG_BIN_DIR=" + filepath.Join(home, "bin")}
			Expect(cmd.Run()).To(Succeed())
			Expect(gone(harn)).To(BeTrue())
		})

		It("tells Harn copies apart behind a symlink followed by ..", func() {
			one := touch("bin/harn")
			Expect(os.MkdirAll(filepath.Join(home, "real", "inner"), 0o755)).To(Succeed())
			Expect(os.Symlink(filepath.Join(home, "real", "inner"), filepath.Join(home, "bin", "link"))).To(Succeed())
			two := touch("real/harn")
			ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
			DeferCleanup(cancel)
			cmd := exec.CommandContext(ctx, "sh", "-c", linuxUninstall("Harn"))
			// $HOME/bin/link/.. is $HOME/bin logically but $HOME/real physically.
			cmd.Env = []string{"HOME=" + home, "PATH=/usr/bin:/bin", "XDG_BIN_DIR=" + filepath.Join(home, "bin", "link") + "/.."}
			output, err := cmd.CombinedOutput()
			Expect(err).To(HaveOccurred())
			Expect(string(output)).To(ContainSubstring("Harn is in both"))
			Expect(gone(one)).To(BeFalse())
			Expect(gone(two)).To(BeFalse())
		})

		It("succeeds for Muse Code when ~/.local/bin does not exist", func() {
			Expect(run("Muse Code")).To(Succeed())
		})

		It("leaves a lock held by a live updater untouched", func() {
			muse := touch(".local/bin/muse")
			lock := filepath.Join(home, ".local/bin/.muse-update-lock")
			Expect(os.MkdirAll(lock, 0o755)).To(Succeed())
			Expect(os.WriteFile(filepath.Join(lock, "pid"), []byte("1\n"), 0o644)).To(Succeed())
			Expect(run("Muse Code")).To(HaveOccurred())
			Expect(gone(muse)).To(BeFalse())
			pid, err := os.ReadFile(filepath.Join(lock, "pid"))
			Expect(err).NotTo(HaveOccurred())
			Expect(string(pid)).To(Equal("1\n"))
			entries, err := os.ReadDir(lock)
			Expect(err).NotTo(HaveOccurred())
			Expect(entries).To(HaveLen(1))
		})

		It("removes an unrecorded Harn install from the one directory holding it", func() {
			harn := touch("bin/harn")
			Expect(run("Harn")).To(Succeed())
			Expect(gone(harn)).To(BeTrue())
		})

		It("stops when an unrecorded Harn is in two directories", func() {
			one, two := touch("bin/harn"), touch(".local/bin/harn")
			Expect(run("Harn")).To(HaveOccurred())
			Expect(gone(one)).To(BeFalse())
			Expect(gone(two)).To(BeFalse())
		})

		It("finds a recorded Harn outside PATH (#753)", func() {
			harn := touch("custom/harn")
			Expect(os.MkdirAll(filepath.Join(home, ".harn"), 0o755)).To(Succeed())
			Expect(os.WriteFile(filepath.Join(home, ".harn/devex-install-dir"), []byte(filepath.Dir(harn)+"\n"), 0o600)).To(Succeed())
			testhelper.SetProfileEnv(GinkgoT(), home)
			GinkgoT().Setenv("PATH", GinkgoT().TempDir())
			opt, ok := agents["Harn"].SelectedOptionForPlatform("linux", platform.DetectionResult{OS: "linux", Distribution: "ubuntu", Architecture: "amd64"})
			Expect(ok).To(BeTrue())
			Expect(presence.BinaryInstalled(opt)).To(BeTrue())
			Expect(os.Remove(harn)).To(Succeed())
			Expect(presence.BinaryInstalled(opt)).To(BeFalse())
		})

		It("removes a recorded Harn install only from its directory", func() {
			other, mine := touch("bin/harn"), touch(".local/bin/harn")
			Expect(os.MkdirAll(filepath.Join(home, ".harn"), 0o755)).To(Succeed())
			Expect(os.WriteFile(filepath.Join(home, ".harn/devex-install-dir"), []byte(filepath.Join(home, ".local/bin")+"\n"), 0o644)).To(Succeed())
			Expect(run("Harn")).To(Succeed())
			Expect(gone(mine)).To(BeTrue())
			Expect(gone(other)).To(BeFalse())
		})
	})

	It("keeps Codex CLI's Bubblewrap sandbox prerequisite on its mise channel", func() {
		DeferCleanup(types.PinCatalogPlatformForTesting(platform.DetectionResult{
			OS: "linux", Distribution: "ubuntu", DistributionLike: []string{"debian"}, Version: "24.04", Architecture: "amd64",
		}))
		// On a host without mise, the mise channel's dependency installs first (#721).
		GinkgoT().Setenv("PATH", GinkgoT().TempDir())
		apps, _, err := agentapi.SelectApplications(context.Background(), settings, agentapi.PlanRequest{Names: []string{"Codex CLI"}, Channel: "mise"})
		Expect(err).NotTo(HaveOccurred())
		names := make([]string, 0, len(apps))
		for _, app := range apps {
			names = append(names, app.Name)
		}
		Expect(names).To(Equal([]string{"Bubblewrap", "curl", "mise", "Codex CLI"}))
		Expect(apps[3].SelectedChannel()).To(Equal("mise"))
	})

	It("ships and strictly validates every AI coding agent definition", func() {
		Expect(files).To(Equal([]string{
			"aider.yaml",
			"amp.yaml",
			"auggie-cli.yaml",
			"autohand-code.yaml",
			"bob.yaml",
			"claude-code.yaml",
			"cline.yaml",
			"codebuddy-code.yaml",
			"codex.yaml",
			"copilot-cli.yaml",
			"cortex-code.yaml",
			"crow-cli.yaml",
			"cursor-cli.yaml",
			"deepagents.yaml",
			"devin.yaml",
			"dimcode.yaml",
			"dirac.yaml",
			"factory-droid.yaml",
			"fast-agent.yaml",
			"fx.yaml",
			"gemini-cli.yaml",
			"goose.yaml",
			"grok-build.yaml",
			"harn.yaml",
			"junie.yaml",
			"kilo.yaml",
			"kimchi.yaml",
			"kimi-code.yaml",
			"kiro-cli.yaml",
			"lm-studio.yaml",
			"minimax-code.yaml",
			"minion-code.yaml",
			"mistral-vibe.yaml",
			"muse-code.yaml",
			"nova.yaml",
			"ollama.yaml",
			"opencode.yaml",
			"pi.yaml",
			"poolside.yaml",
			"qoder-cli.yaml",
			"qwen-code.yaml",
			"sigit-code.yaml",
			"stakpak.yaml",
			"vt-code.yaml",
		}))

		result, err := config.ValidateConfig(context.Background(), settings, true)
		Expect(err).NotTo(HaveOccurred())
		Expect(result.Valid).To(BeTrue(), "diagnostics: %+v", result.Diagnostics)
		Expect(result.Warnings).To(BeZero())

		ubuntu := platform.DetectionResult{
			OS:               "linux",
			Distribution:     "ubuntu",
			DistributionLike: []string{"debian"},
			Version:          "24.04",
			Architecture:     "amd64",
		}
		for name, app := range agents {
			Expect(app.Default).To(BeFalse(), "%s must opt in with default: false", name)
			wantCategory := "AI Coding Agents"
			if name == "Ollama" || name == "LM Studio" {
				// Grouped under setup's "Local models" heading, not agent CLIs.
				wantCategory = "Local Models"
			}
			Expect(app.Category).To(Equal(wantCategory), name)
			primary, hasLinux := app.SelectedOptionForPlatform("linux", ubuntu)
			Expect(hasLinux).To(BeTrue(), "%s must define a Linux install option", name)
			Expect(primary.Provider).NotTo(BeEmpty(), "%s must define a Linux install method", name)
			Expect(primary.Official).To(BeTrue(), "%s Linux primary must have official: true", name)
			Expect(primary.CleanupFiles()).To(BeEmpty(), "%s must not list user data in cleanup_files", name)
			Expect(primary.ConfigFiles).To(BeEmpty(), "%s must not list user config in config_files", name)

			for _, rawOpt := range app.Install {
				opt := app.ResolvedOption(rawOpt)
				if opt.Provider != "curlpipe" {
					continue
				}
				label := opt.OptionID()
				if opt.DownloadURL() == "" && (len(opt.Hooks.PreInstall) > 0 || len(opt.Hooks.PostInstall) > 0) {
					Expect(opt.Scope).To(BeEmpty(), "%s (%s) hook-driven system curlpipe must not set scope", name, label)
				} else {
					Expect(opt.Scope).To(Equal("user"), "%s (%s) curlpipe must use scope: user", name, label)
					Expect(opt.DownloadURL()).To(HavePrefix("https://"), "%s (%s) curlpipe must use HTTPS url", name, label)
				}
				Expect(opt.InstalledBinary()).NotTo(BeEmpty(), "%s (%s) curlpipe must declare verify.binary", name, label)
				Expect(opt.UninstallCommand()).NotTo(BeEmpty(), "%s (%s) curlpipe must declare uninstall_command", name, label)
			}

			for _, probe := range []struct {
				label string
				osKey string
				det   platform.DetectionResult
			}{
				{"linux", "linux", ubuntu},
				{"macos", "darwin", platform.DetectionResult{OS: "darwin", Architecture: "arm64"}},
				{"windows", "windows", platform.DetectionResult{OS: "windows", Architecture: "amd64"}},
			} {
				seen := map[string]bool{}
				for _, rawOpt := range app.Install {
					if !rawOpt.MatchesHost(probe.osKey, probe.det) {
						continue
					}
					Expect(seen[rawOpt.OptionID()]).To(BeFalse(), "%s (%s) duplicate option id %q", name, probe.label, rawOpt.OptionID())
					seen[rawOpt.OptionID()] = true
				}
			}

			legacy := app.ToLegacyAppConfig()
			Expect(legacy.SelfUpdating).To(Equal(primary.SelfUpdating), name)
			Expect(legacy.InstallScope).To(Equal(primary.Scope), name)
		}
	})

	DescribeTable("resolves each AI coding agent install plan on Ubuntu 24.04",
		func(name, wantMethod, wantTarget, wantScope string, wantSelfUpdating bool, wantDeps, wantSandboxPrereqs []string, wantUninstall string) {
			app, ok := agents[name]
			Expect(ok).To(BeTrue(), "expected %s in ai-agents catalog", name)

			ubuntu := platform.DetectionResult{
				OS:               "linux",
				Distribution:     "ubuntu",
				DistributionLike: []string{"debian"},
				Version:          "24.04",
				Architecture:     "amd64",
			}
			resolved, hasOpt := app.SelectedOptionForPlatform("linux", ubuntu)
			Expect(hasOpt).To(BeTrue(), name)
			Expect(resolved.Provider).To(Equal(wantMethod))
			Expect(resolved.Scope).To(Equal(wantScope))
			Expect(resolved.SelfUpdating).To(Equal(wantSelfUpdating))
			if wantMethod == "mise" {
				Expect(miseRemovedTools(resolved)).To(Equal(wantUninstall))
			} else {
				Expect(resolved.UninstallCommand()).To(Equal(wantUninstall))
			}
			Expect(resolved.SandboxPrerequisites).To(Equal(wantSandboxPrereqs))

			switch wantMethod {
			case "curlpipe":
				Expect(resolved.DownloadURL()).To(Equal(wantTarget))
				if wantTarget != "" {
					Expect(resolved.Scope).To(Equal("user"))
				}
			case "deb":
				Expect(resolved.DownloadURL()).To(Equal(wantTarget))
			case "mise":
				Expect(miseSpecs(resolved)).To(Equal(wantTarget))
				Expect(resolved.Packages()).To(BeEmpty())
				Expect(resolved.UninstallCommand()).To(BeEmpty())
			}

			// On a host without the dependencies, each is installed first (#721).
			GinkgoT().Setenv("PATH", GinkgoT().TempDir())
			plan, err := agentapi.PlanInstall(context.Background(), settings, agentapi.PlanRequest{Names: []string{name}})
			Expect(err).NotTo(HaveOccurred())
			Expect(plan.DependencyOrder).To(ContainElement(name))
			for _, prereq := range wantSandboxPrereqs {
				Expect(plan.DependencyOrder).To(ContainElement(prereq))
			}
			if resolved.Provider == "mise" && strings.Contains(miseSpecs(resolved), "node@") {
				// The agent's own mise call installs Node.
				Expect(plan.DependencyOrder).NotTo(ContainElement("Node.js"))
			}

			var planned *agentapi.PlannedApp
			for i := range plan.Apps {
				if plan.Apps[i].Name == name {
					planned = &plan.Apps[i]
					break
				}
			}
			Expect(planned).NotTo(BeNil())
			Expect(planned.Method).To(Equal(wantMethod))
			Expect(planned.Plugin).To(Equal("package-manager-" + wantMethod))
			if len(wantDeps) > 0 {
				Expect(planned.Dependencies).To(Equal(wantDeps))
			}

			var out bytes.Buffer
			cmd := commands.NewRootCmd("test", mocks.NewMockRepository(), settings)
			cmd.SetOut(&out)
			cmd.SetErr(&out)
			cmd.SetArgs([]string{"install", "--dry-run", name})
			Expect(cmd.Execute()).To(Succeed())
			for _, prereq := range wantSandboxPrereqs {
				Expect(out.String()).To(ContainSubstring("Would install " + prereq))
			}
			Expect(out.String()).To(ContainSubstring("Would install " + name))
		},
		Entry("Claude Code", "Claude Code", "curlpipe", "https://claude.ai/install.sh", "user", true, nil, []string{"Bubblewrap", "socat"}, `rm -f "$HOME/.local/bin/claude" && rm -rf "$HOME/.local/share/claude"`),
		Entry("Codex CLI", "Codex CLI", "curlpipe", "https://chatgpt.com/codex/install.sh", "user", true, nil, []string{"Bubblewrap"}, `rm -f "$HOME/.local/bin/codex" && rm -rf "$HOME/.codex/packages/standalone"`),
		Entry("Gemini CLI", "Gemini CLI", "npm", "", "", false, []string{"Node.js"}, nil, ""),
		Entry("GitHub Copilot CLI", "GitHub Copilot CLI", "curlpipe", "https://raw.githubusercontent.com/github/copilot-cli/main/install.sh", "user", true, nil, []string{"Bubblewrap"}, `rm -f "$HOME/.local/bin/copilot"`),
		Entry("OpenCode", "OpenCode", "curlpipe", "https://opencode.ai/install", "user", true, nil, nil, `rm -f "$HOME/.opencode/bin/opencode"`),
		Entry("Kimi Code", "Kimi Code", "curlpipe", "https://code.kimi.com/kimi-code/install.sh", "user", false, nil, nil, `rm -f "$HOME/.kimi-code/bin/kimi" "$HOME/.kimi-code/bin/kimi.bak"`),
		Entry("Aider", "Aider", "mise", "uv@latest pipx:aider-chat[python=3.12]@latest", "", false, []string{"mise"}, nil, "pipx:aider-chat"),
		Entry("fast-agent", "fast-agent", "mise", "uv@latest pipx:fast-agent-mcp[python=3.12]@latest", "", false, []string{"mise"}, nil, "pipx:fast-agent-mcp"),
		Entry("Minion Code", "Minion Code", "mise", "uv@latest pipx:minion-code[python=3.12]@latest", "", false, []string{"mise"}, nil, "pipx:minion-code"),
		Entry("Mistral Vibe", "Mistral Vibe", "mise", "uv@latest pipx:mistral-vibe[python=3.14]@latest", "", false, []string{"mise"}, nil, "pipx:mistral-vibe"),
		Entry("Goose", "Goose", "curlpipe", "https://github.com/aaif-goose/goose/releases/download/stable/download_cli.sh", "user", false, nil, nil, `rm -f "$HOME/.local/bin/goose"`),
		Entry("Auggie CLI", "Auggie CLI", "mise", "node@24 npm:@augmentcode/auggie@latest", "", false, nil, nil, "npm:@augmentcode/auggie"),
		Entry("Bob", "Bob", "mise", "node@24 npm:@ibm/bob@latest", "", false, nil, nil, "npm:@ibm/bob"),
		Entry("Cline", "Cline", "mise", "node@24 npm:cline@latest", "", false, nil, nil, "npm:cline"),
		Entry("Codebuddy Code", "Codebuddy Code", "curlpipe", "https://www.codebuddy.cn/cli/install.sh", "user", true, nil, nil, `rm -f "$HOME/.local/bin/codebuddy" && rm -rf "$HOME/.local/share/codebuddy"`),
		Entry("DeepAgents", "DeepAgents", "mise", "uv@latest pipx:deepagents-code[python=3.14]@latest", "", false, []string{"mise"}, nil, "pipx:deepagents-code"),
		Entry("DimCode", "DimCode", "mise", "node@24 npm:dimcode@latest", "", false, nil, nil, "npm:dimcode"),
		Entry("Dirac", "Dirac", "mise", "node@24 npm:dirac-cli@latest", "", false, nil, nil, "npm:dirac-cli"),
		Entry("Factory Droid", "Factory Droid", "curlpipe", "https://app.factory.ai/cli", "user", true, nil, nil, `rm -f "$HOME/.local/bin/droid"`),
		Entry("Grok Build", "Grok Build", "curlpipe", "https://x.ai/cli/install.sh", "user", true, nil, nil, `for n in grok agent; do if [ "$(readlink "$HOME/.local/bin/$n" 2>/dev/null || true)" = "$HOME/.grok/bin/$n" ]; then rm -f "$HOME/.local/bin/$n" || exit 1; fi; case "$(readlink "$HOME/.grok/bin/$n" 2>/dev/null || true)" in ../downloads/* | "$HOME"/.grok/downloads/*) rm -f "$HOME/.grok/bin/$n" || exit 1 ;; esac; done; rm -f "$HOME/.config/fish/completions/grok.fish" && rm -rf "$HOME/.grok/downloads" "$HOME/.grok/completions" "$HOME/.grok/docs"`),
		Entry("MiniMax Code", "MiniMax Code", "mise", "node@24 npm:@minimax-ai/code@latest", "", false, nil, nil, "npm:@minimax-ai/code"),
		Entry("Nova", "Nova", "mise", "node@24 npm:@compass-ai/nova@latest", "", false, nil, nil, "npm:@compass-ai/nova"),
		Entry("Pi", "Pi", "mise", "node@24 npm:@earendil-works/pi-coding-agent@latest", "", false, nil, nil, "npm:@earendil-works/pi-coding-agent"),
		Entry("Qoder CLI", "Qoder CLI", "curlpipe", "https://qoder.com/install", "user", true, nil, nil, `rm -f "$HOME/.local/bin/qodercli" && rm -rf "$HOME/.qoder/bin" "$HOME/.qoder/entry"`),
		Entry("Qwen Code", "Qwen Code", "curlpipe", "https://qwen-code-assets.oss-cn-hangzhou.aliyuncs.com/installation/install-qwen-standalone.sh", "user", true, nil, nil, `rm -f "$HOME/.local/bin/qwen" && rm -rf "$HOME/.local/lib/qwen-code"`),
		Entry("siGit Code", "siGit Code", "mise", "node@24 npm:@getsigit/sigit[allow_low_downloads=true]@latest", "", false, nil, nil, "npm:@getsigit/sigit"),
		Entry("Amp", "Amp", "curlpipe", "https://ampcode.com/install.sh", "user", true, nil, nil, `rm -f "$HOME/.local/bin/amp" "$HOME/.amp/bin/amp"`),
		Entry("Autohand Code", "Autohand Code", "mise", "node@24 npm:autohand-cli@latest", "", false, nil, nil, "npm:autohand-cli"),
		Entry("Cortex Code", "Cortex Code", "curlpipe", "https://ai.snowflake.com/static/cc-scripts/install.sh", "user", true, nil, nil, `rm -f "$HOME/.local/bin/cortex" && rm -rf "$HOME/.local/share/cortex"`),
		Entry("crow-cli", "crow-cli", "mise", "uv@latest pipx:crow-cli[python=3.13]@latest", "", false, []string{"mise"}, nil, "pipx:crow-cli"),
		Entry("Cursor CLI", "Cursor CLI", "curlpipe", "https://cursor.com/install", "user", true, nil, nil, `case "$(readlink "$HOME/.local/bin/agent" 2>/dev/null || true)" in "$HOME"/.local/share/cursor-agent/*) rm -f "$HOME/.local/bin/agent" || exit 1 ;; esac; rm -f "$HOME/.local/bin/cursor-agent" && rm -rf "$HOME/.local/share/cursor-agent"`),
		Entry("Devin", "Devin", "mise", "node@24 npm:devin@latest", "", false, nil, nil, "npm:devin"),
		Entry("fx", "fx", "curlpipe", "https://fx.sh/setup.sh", "user", true, nil, nil, `rm -f "$HOME/.local/bin/fx"`),
		Entry("Harn", "Harn", "curlpipe", "https://harnlang.com/install.sh", "user", false, nil, nil, `d="$(cat "$HOME/.harn/devex-install-dir" 2>/dev/null || true)"; if [ -z "$d" ]; then for c in ${XDG_BIN_DIR:+"$XDG_BIN_DIR"} "$HOME/bin" "$HOME/.local/bin" "$HOME/.harn/bin"; do if [ -e "$c/harn" ]; then p="$(CDPATH= cd -P -- "$c" && pwd -P)" || exit 1; if [ -n "$d" ] && [ "$p" != "$dp" ]; then echo "Harn is in both $d and $c, and DevEx did not record which it installed; remove that copy by hand." >&2; exit 1; fi; d="$c"; dp="$p"; fi; done; fi; if [ -n "$d" ]; then rm -f "$d/harn" "$d/harn-dap" "$d/harn-lsp" && rm -rf "$d/harn-licenses" || exit 1; fi; rm -f "$HOME/.harn/devex-install-dir"`),
		Entry("Junie", "Junie", "curlpipe", "https://junie.jetbrains.com/install.sh", "user", true, nil, nil, `rm -f "$HOME/.local/bin/junie" && rm -rf "$HOME/.local/share/junie"`),
		Entry("Kilo", "Kilo", "curlpipe", "https://kilo.ai/cli/install", "user", false, nil, nil, `rm -f "$HOME/.kilo/bin/kilo" && rm -rf "$HOME/.kilo/bin/tree-sitter" && case "$(readlink "$HOME/.local/bin/kilo" 2>/dev/null || true)" in */.kilo/bin/kilo) rm -f "$HOME/.local/bin/kilo" ;; esac`),
		Entry("Kimchi", "Kimchi", "mise", "github:getkimchi/kimchi@latest", "", false, []string{"mise"}, nil, "github:getkimchi/kimchi"),
		Entry("Kiro CLI", "Kiro CLI", "curlpipe", "https://cli.kiro.dev/install", "user", true, nil, nil, `rm -f "$HOME/.local/bin/kiro-cli" "$HOME/.local/bin/kiro-cli-chat"`),
		Entry("Muse Code", "Muse Code", "curlpipe", "https://dev.meta.ai/install.sh", "user", true, nil, nil, `B="$HOME/.local/bin"; [ -d "$B" ] || exit 0; L="$B/.muse-update-lock"; T="$B/.muse-uninstall.$$"; i=0; while :; do rm -rf "$T"; mkdir "$T" && echo "$$" > "$T/pid" || exit 1; if mv "$T" "$L" 2>/dev/null && [ ! -e "$L/.muse-uninstall.$$" ] && [ "$(cat "$L/pid" 2>/dev/null)" = "$$" ]; then break; fi; rm -rf "$L/.muse-uninstall.$$" "$T"; i=$((i + 1)); if [ "$i" -ge "${DEVEX_LOCK_WAIT_SECONDS:-60}" ]; then echo "Muse Code is updating itself; run the uninstall again shortly (if no update is running, remove $L first)." >&2; exit 1; fi; sleep 1; done; rc=0; rm -f "$B/muse" "$B/muse-bin" "$B/muse-bin-"* "$B/.muse-launcher.previous" "$B/.muse-launcher."* "$B/.muse-version" "$B/.muse-release-info.json" "$B/.muse-update-checked-at" "$B/.muse-update-notice" "$B/.muse-update."* "$B/.muse-state" || rc=1; rm -rf "$B/.muse-updater" "$B/.muse-install-lock" || rc=1; rm -rf "$L" || rc=1; exit "$rc"`),
		Entry("Poolside", "Poolside", "mise", "github:poolsideai/pool@latest", "", false, []string{"mise"}, nil, "github:poolsideai/pool"),
		Entry("Stakpak", "Stakpak", "mise", "github:stakpak/agent@latest", "", true, []string{"mise"}, nil, "github:stakpak/agent"),
		Entry("VT Code", "VT Code", "curlpipe", "https://raw.githubusercontent.com/vinhnx/vtcode/main/scripts/install.sh", "user", false, nil, nil, `rm -f "$HOME/.local/bin/vtcode"`),
	)

	// Gemini's own updater runs `npm install -g`. In a mise tool that left a
	// second copy DevEx did not remove (#654).
	It("installs Gemini CLI only where its own updater replaces it", func() {
		for _, option := range agents["Gemini CLI"].Install {
			Expect(option.Provider).To(BeElementOf("npm", "pnpm"))
		}
		for _, host := range []platform.DetectionResult{
			{OS: "linux", Distribution: "debian", Version: "13", Architecture: "amd64"},
			{OS: "darwin", Distribution: "macos", Architecture: "arm64"},
			{OS: "windows", Architecture: "amd64"},
		} {
			resolved, ok := agents["Gemini CLI"].SelectedOptionForPlatform(host.OS, host)
			Expect(ok).To(BeTrue(), host.OS)
			Expect(resolved.Provider).To(Equal("npm"), host.OS)
		}
	})

	It("stops Goose's install script from starting goose configure (#735)", func() {
		script, ok := agents["Goose"].SelectedOptionForPlatform("linux", platform.DetectionResult{OS: "linux", Distribution: "debian", Version: "13", Architecture: "amd64"})
		Expect(ok).To(BeTrue())
		Expect(script.Config).To(HaveKeyWithValue("install_env", And(HaveKeyWithValue("CONFIGURE", "false"), HaveKeyWithValue("GOOSE_BIN_DIR", ""))))
		Expect(script.DependsOn).To(ContainElement("bzip2"))
	})

	DescribeTable("plans each AI coding agent upgrade on Ubuntu 24.04",
		func(name, want string) {
			var out bytes.Buffer
			cmd := commands.NewRootCmd("test", mocks.NewMockRepository(), settings)
			cmd.SetOut(&out)
			cmd.SetErr(&out)
			cmd.SetArgs([]string{"upgrade", "--dry-run", "--non-interactive", name})
			Expect(cmd.Execute()).To(Succeed(), out.String())
			Expect(out.String()).To(ContainSubstring(want))
		},
		Entry("Claude Code updates itself", "Claude Code", "Claude Code manages its own updates; skipped"),
		Entry("Codex CLI updates itself", "Codex CLI", "Codex CLI manages its own updates; skipped"),
		Entry("Gemini CLI upgrades through npm", "Gemini CLI", `Plugin invocation: devex-plugin-package-manager-npm "upgrade" "Gemini CLI"`),
		Entry("GitHub Copilot CLI updates itself", "GitHub Copilot CLI", "GitHub Copilot CLI manages its own updates; skipped"),
		Entry("OpenCode updates itself", "OpenCode", "OpenCode manages its own updates; skipped"),
		Entry("Kimi Code upgrades through the curlpipe plugin", "Kimi Code", `Plugin invocation: devex-plugin-package-manager-curlpipe "upgrade" "--scope=user" "Kimi Code"`),
		Entry("Aider upgrades through mise", "Aider", `Plugin invocation: devex-plugin-package-manager-mise "upgrade" "Aider"`),
		Entry("Goose upgrades through the curlpipe plugin", "Goose", `Plugin invocation: devex-plugin-package-manager-curlpipe "upgrade" "--scope=user" "Goose"`),
		Entry("Auggie CLI upgrades through mise", "Auggie CLI", `Plugin invocation: devex-plugin-package-manager-mise "upgrade" "Auggie CLI"`),
		Entry("Bob upgrades through mise", "Bob", `Plugin invocation: devex-plugin-package-manager-mise "upgrade" "Bob"`),
		Entry("Cline upgrades through mise", "Cline", `Plugin invocation: devex-plugin-package-manager-mise "upgrade" "Cline"`),
		Entry("Codebuddy Code updates itself", "Codebuddy Code", "Codebuddy Code manages its own updates; skipped"),
		Entry("DeepAgents upgrades through mise", "DeepAgents", `Plugin invocation: devex-plugin-package-manager-mise "upgrade" "DeepAgents"`),
		Entry("DimCode upgrades through mise", "DimCode", `Plugin invocation: devex-plugin-package-manager-mise "upgrade" "DimCode"`),
		Entry("Dirac upgrades through mise", "Dirac", `Plugin invocation: devex-plugin-package-manager-mise "upgrade" "Dirac"`),
		Entry("Factory Droid updates itself", "Factory Droid", "Factory Droid manages its own updates; skipped"),
		Entry("Grok Build updates itself", "Grok Build", "Grok Build manages its own updates; skipped"),
		Entry("MiniMax Code upgrades through mise", "MiniMax Code", `Plugin invocation: devex-plugin-package-manager-mise "upgrade" "MiniMax Code"`),
		Entry("Nova upgrades through mise", "Nova", `Plugin invocation: devex-plugin-package-manager-mise "upgrade" "Nova"`),
		Entry("Pi upgrades through mise", "Pi", `Plugin invocation: devex-plugin-package-manager-mise "upgrade" "Pi"`),
		Entry("Qoder CLI updates itself", "Qoder CLI", "Qoder CLI manages its own updates; skipped"),
		Entry("Qwen Code updates itself", "Qwen Code", "Qwen Code manages its own updates; skipped"),
		Entry("siGit Code upgrades through mise", "siGit Code", `Plugin invocation: devex-plugin-package-manager-mise "upgrade" "siGit Code"`),
		Entry("Amp updates itself", "Amp", "Amp manages its own updates; skipped"),
		Entry("Autohand Code upgrades through mise", "Autohand Code", `Plugin invocation: devex-plugin-package-manager-mise "upgrade" "Autohand Code"`),
		Entry("Cortex Code updates itself", "Cortex Code", "Cortex Code manages its own updates; skipped"),
		Entry("crow-cli upgrades through mise", "crow-cli", `Plugin invocation: devex-plugin-package-manager-mise "upgrade" "crow-cli"`),
		Entry("Cursor CLI updates itself", "Cursor CLI", "Cursor CLI manages its own updates; skipped"),
		Entry("Devin upgrades through mise", "Devin", `Plugin invocation: devex-plugin-package-manager-mise "upgrade" "Devin"`),
		Entry("fx updates itself", "fx", "fx manages its own updates; skipped"),
		Entry("Harn upgrades through the curlpipe plugin", "Harn", `Plugin invocation: devex-plugin-package-manager-curlpipe "upgrade" "--scope=user" "Harn"`),
		Entry("Junie updates itself", "Junie", "Junie manages its own updates; skipped"),
		Entry("Kilo upgrades through the curlpipe plugin", "Kilo", `Plugin invocation: devex-plugin-package-manager-curlpipe "upgrade" "--scope=user" "Kilo"`),
		Entry("Kimchi upgrades through mise", "Kimchi", `Plugin invocation: devex-plugin-package-manager-mise "upgrade" "Kimchi"`),
		Entry("Kiro CLI updates itself", "Kiro CLI", "Kiro CLI manages its own updates; skipped"),
		Entry("Muse Code updates itself", "Muse Code", "Muse Code manages its own updates; skipped"),
		Entry("Poolside upgrades through mise", "Poolside", `Plugin invocation: devex-plugin-package-manager-mise "upgrade" "Poolside"`),
		Entry("Stakpak updates itself", "Stakpak", "Stakpak manages its own updates; skipped"),
		Entry("VT Code upgrades through the curlpipe plugin", "VT Code", `Plugin invocation: devex-plugin-package-manager-curlpipe "upgrade" "--scope=user" "VT Code"`),
	)

	DescribeTable("plans each AI coding agent uninstall on Ubuntu 24.04, keeping config",
		func(name, want string) {
			repo := mocks.NewMockRepository()
			Expect(repo.AddApp(name)).To(Succeed())
			var out bytes.Buffer
			cmd := commands.NewRootCmd("test", repo, settings)
			cmd.SetOut(&out)
			cmd.SetErr(&out)
			cmd.SetArgs([]string{"uninstall", "--app", name, "--dry-run"})
			Expect(cmd.Execute()).To(Succeed(), out.String())
			Expect(out.String()).To(ContainSubstring("Would uninstall " + name + " via " + want))
			Expect(out.String()).NotTo(ContainSubstring("Would remove configuration"))
			Expect(out.String()).NotTo(ContainSubstring("Would remove data"))
		},
		Entry("Claude Code", "Claude Code", `curlpipe: rm -f "$HOME/.local/bin/claude" && rm -rf "$HOME/.local/share/claude"`),
		Entry("Codex CLI", "Codex CLI", `curlpipe: rm -f "$HOME/.local/bin/codex" && rm -rf "$HOME/.codex/packages/standalone"`),
		Entry("Gemini CLI", "Gemini CLI", "npm: package-manager-npm removes its catalog item"),
		Entry("GitHub Copilot CLI", "GitHub Copilot CLI", `curlpipe: rm -f "$HOME/.local/bin/copilot"`),
		Entry("OpenCode", "OpenCode", `curlpipe: rm -f "$HOME/.opencode/bin/opencode"`),
		Entry("Kimi Code", "Kimi Code", `curlpipe: rm -f "$HOME/.kimi-code/bin/kimi" "$HOME/.kimi-code/bin/kimi.bak"`),
		Entry("Aider", "Aider", "mise: package-manager-mise removes its catalog item"),
		Entry("Goose", "Goose", `curlpipe: rm -f "$HOME/.local/bin/goose"`),
		Entry("Auggie CLI", "Auggie CLI", "mise: package-manager-mise removes its catalog item"),
		Entry("Bob", "Bob", "mise: package-manager-mise removes its catalog item"),
		Entry("Cline", "Cline", "mise: package-manager-mise removes its catalog item"),
		Entry("Codebuddy Code", "Codebuddy Code", `curlpipe: rm -f "$HOME/.local/bin/codebuddy" && rm -rf "$HOME/.local/share/codebuddy"`),
		Entry("DeepAgents", "DeepAgents", "mise: package-manager-mise removes its catalog item"),
		Entry("DimCode", "DimCode", "mise: package-manager-mise removes its catalog item"),
		Entry("Dirac", "Dirac", "mise: package-manager-mise removes its catalog item"),
		Entry("Factory Droid", "Factory Droid", `curlpipe: rm -f "$HOME/.local/bin/droid"`),
		Entry("Grok Build", "Grok Build", `curlpipe: for n in grok agent; do if [ "$(readlink "$HOME/.local/bin/$n" 2>/dev/null || true)" = "$HOME/.grok/bin/$n" ]; then rm -f "$HOME/.local/bin/$n" || exit 1; fi; case "$(readlink "$HOME/.grok/bin/$n" 2>/dev/null || true)" in ../downloads/* | "$HOME"/.grok/downloads/*) rm -f "$HOME/.grok/bin/$n" || exit 1 ;; esac; done; rm -f "$HOME/.config/fish/completions/grok.fish" && rm -rf "$HOME/.grok/downloads" "$HOME/.grok/completions" "$HOME/.grok/docs"`),
		Entry("MiniMax Code", "MiniMax Code", "mise: package-manager-mise removes its catalog item"),
		Entry("Nova", "Nova", "mise: package-manager-mise removes its catalog item"),
		Entry("Pi", "Pi", "mise: package-manager-mise removes its catalog item"),
		Entry("Qoder CLI", "Qoder CLI", `curlpipe: rm -f "$HOME/.local/bin/qodercli" && rm -rf "$HOME/.qoder/bin" "$HOME/.qoder/entry"`),
		Entry("Qwen Code", "Qwen Code", `curlpipe: rm -f "$HOME/.local/bin/qwen" && rm -rf "$HOME/.local/lib/qwen-code"`),
		Entry("siGit Code", "siGit Code", "mise: package-manager-mise removes its catalog item"),
		Entry("Amp", "Amp", `curlpipe: rm -f "$HOME/.local/bin/amp" "$HOME/.amp/bin/amp"`),
		Entry("Autohand Code", "Autohand Code", "mise: package-manager-mise removes its catalog item"),
		Entry("Cortex Code", "Cortex Code", `curlpipe: rm -f "$HOME/.local/bin/cortex" && rm -rf "$HOME/.local/share/cortex"`),
		Entry("crow-cli", "crow-cli", "mise: package-manager-mise removes its catalog item"),
		Entry("Cursor CLI", "Cursor CLI", `curlpipe: case "$(readlink "$HOME/.local/bin/agent" 2>/dev/null || true)" in "$HOME"/.local/share/cursor-agent/*) rm -f "$HOME/.local/bin/agent" || exit 1 ;; esac; rm -f "$HOME/.local/bin/cursor-agent" && rm -rf "$HOME/.local/share/cursor-agent"`),
		Entry("Devin", "Devin", "mise: package-manager-mise removes its catalog item"),
		Entry("fx", "fx", `curlpipe: rm -f "$HOME/.local/bin/fx"`),
		Entry("Harn", "Harn", `curlpipe: d="$(cat "$HOME/.harn/devex-install-dir" 2>/dev/null || true)"; if [ -z "$d" ]; then for c in ${XDG_BIN_DIR:+"$XDG_BIN_DIR"} "$HOME/bin" "$HOME/.local/bin" "$HOME/.harn/bin"; do if [ -e "$c/harn" ]; then p="$(CDPATH= cd -P -- "$c" && pwd -P)" || exit 1; if [ -n "$d" ] && [ "$p" != "$dp" ]; then echo "Harn is in both $d and $c, and DevEx did not record which it installed; remove that copy by hand." >&2; exit 1; fi; d="$c"; dp="$p"; fi; done; fi; if [ -n "$d" ]; then rm -f "$d/harn" "$d/harn-dap" "$d/harn-lsp" && rm -rf "$d/harn-licenses" || exit 1; fi; rm -f "$HOME/.harn/devex-install-dir"`),
		Entry("Junie", "Junie", `curlpipe: rm -f "$HOME/.local/bin/junie" && rm -rf "$HOME/.local/share/junie"`),
		Entry("Kilo", "Kilo", `curlpipe: rm -f "$HOME/.kilo/bin/kilo" && rm -rf "$HOME/.kilo/bin/tree-sitter" && case "$(readlink "$HOME/.local/bin/kilo" 2>/dev/null || true)" in */.kilo/bin/kilo) rm -f "$HOME/.local/bin/kilo" ;; esac`),
		Entry("Kimchi", "Kimchi", "mise: package-manager-mise removes its catalog item"),
		Entry("Kiro CLI", "Kiro CLI", `curlpipe: rm -f "$HOME/.local/bin/kiro-cli" "$HOME/.local/bin/kiro-cli-chat"`),
		Entry("Muse Code", "Muse Code", `curlpipe: B="$HOME/.local/bin"; [ -d "$B" ] || exit 0; L="$B/.muse-update-lock"; T="$B/.muse-uninstall.$$"; i=0; while :; do rm -rf "$T"; mkdir "$T" && echo "$$" > "$T/pid" || exit 1; if mv "$T" "$L" 2>/dev/null && [ ! -e "$L/.muse-uninstall.$$" ] && [ "$(cat "$L/pid" 2>/dev/null)" = "$$" ]; then break; fi; rm -rf "$L/.muse-uninstall.$$" "$T"; i=$((i + 1)); if [ "$i" -ge "${DEVEX_LOCK_WAIT_SECONDS:-60}" ]; then echo "Muse Code is updating itself; run the uninstall again shortly (if no update is running, remove $L first)." >&2; exit 1; fi; sleep 1; done; rc=0; rm -f "$B/muse" "$B/muse-bin" "$B/muse-bin-"* "$B/.muse-launcher.previous" "$B/.muse-launcher."* "$B/.muse-version" "$B/.muse-release-info.json" "$B/.muse-update-checked-at" "$B/.muse-update-notice" "$B/.muse-update."* "$B/.muse-state" || rc=1; rm -rf "$B/.muse-updater" "$B/.muse-install-lock" || rc=1; rm -rf "$L" || rc=1; exit "$rc"`),
		Entry("Poolside", "Poolside", "mise: package-manager-mise removes its catalog item"),
		Entry("Stakpak", "Stakpak", "mise: package-manager-mise removes its catalog item"),
		Entry("VT Code", "VT Code", `curlpipe: rm -f "$HOME/.local/bin/vtcode"`),
	)

	DescribeTable("plans dry-run uninstall and cross-platform channels for Python AI coding agents",
		func(name, wantInstall, wantUninstall string, wantBrewAlt bool) {
			app, ok := agents[name]
			Expect(ok).To(BeTrue(), "expected %s in ai-agents catalog", name)

			probes := []struct {
				label string
				osKey string
				det   platform.DetectionResult
			}{
				{"linux", "linux", platform.DetectionResult{OS: "linux", Distribution: "ubuntu", DistributionLike: []string{"debian"}, Version: "24.04", Architecture: "amd64"}},
				{"macos", "darwin", platform.DetectionResult{OS: "darwin", Architecture: "arm64"}},
				{"windows", "windows", platform.DetectionResult{OS: "windows", Architecture: "amd64"}},
			}
			for _, p := range probes {
				opt, hasOpt := app.SelectedOptionForPlatform(p.osKey, p.det)
				Expect(hasOpt).To(BeTrue(), "%s (%s)", name, p.label)
				Expect(opt.Provider).To(Equal("mise"), "%s (%s)", name, p.label)
				Expect(miseSpecs(opt)).To(Equal(wantInstall), "%s (%s)", name, p.label)
				Expect(miseRemovedTools(opt)).To(Equal(wantUninstall), "%s (%s)", name, p.label)
				Expect(opt.SelfUpdating).To(BeFalse(), "%s (%s)", name, p.label)
				Expect(opt.Official).To(BeTrue(), "%s (%s)", name, p.label)
				Expect(opt.DependsOn).To(Equal([]string{"mise"}), "%s (%s)", name, p.label)

				// Every matching option for a platform must have a unique option id.
				seen := map[string]bool{}
				for _, rawOpt := range app.Install {
					if !rawOpt.MatchesHost(p.osKey, p.det) {
						continue
					}
					Expect(seen[rawOpt.OptionID()]).To(BeFalse(), "%s (%s) duplicate channel %q", name, p.label, rawOpt.OptionID())
					seen[rawOpt.OptionID()] = true
				}
			}

			if wantBrewAlt {
				for _, p := range probes[:2] {
					var opts []types.InstallOption
					for _, rawOpt := range app.Install {
						if rawOpt.MatchesHost(p.osKey, p.det) {
							opts = append(opts, app.ResolvedOption(rawOpt))
						}
					}
					Expect(opts).To(HaveLen(2), "%s (%s)", name, p.label)
					Expect(opts[1].Provider).To(Equal("brew"), "%s (%s)", name, p.label)
					Expect(opts[1].Official).To(BeFalse(), "%s (%s)", name, p.label)
					Expect(opts[1].InstalledBinary()).To(Equal("vibe"), "%s (%s)", name, p.label)
				}
			}

			// Dry-run uninstall removes only the mise pipx package and leaves user config intact.
			repo := mocks.NewMockRepository()
			Expect(repo.AddApp(name)).To(Succeed())

			var uninstallOut bytes.Buffer
			uninstallCmd := commands.NewRootCmd("test", repo, settings)
			uninstallCmd.SetOut(&uninstallOut)
			uninstallCmd.SetErr(&uninstallOut)
			uninstallCmd.SetArgs([]string{"uninstall", "--app", name, "--dry-run"})
			Expect(uninstallCmd.Execute()).To(Succeed())
			Expect(uninstallOut.String()).To(ContainSubstring("Would uninstall " + name + " via mise: package-manager-mise removes its catalog item"))
			Expect(uninstallOut.String()).NotTo(ContainSubstring("Would remove configuration"))
			Expect(uninstallOut.String()).NotTo(ContainSubstring("Would remove data"))

			// Upgrade sends the app's mise item, whose plugin runs `mise
			// upgrade` on the tools uninstall removes; mise has no
			// metadata refresh, so update reports that explicitly.
			var upgradeOut bytes.Buffer
			upgradeCmd := commands.NewRootCmd("test", mocks.NewMockRepository(), settings)
			upgradeCmd.SetOut(&upgradeOut)
			upgradeCmd.SetErr(&upgradeOut)
			upgradeCmd.SetArgs([]string{"upgrade", name, "--dry-run"})
			Expect(upgradeCmd.Execute()).To(Succeed(), upgradeOut.String())
			Expect(upgradeOut.String()).To(ContainSubstring(`Plugin invocation: devex-plugin-package-manager-mise "upgrade" "` + name + `"`))

			var updateOut bytes.Buffer
			updateCmd := commands.NewRootCmd("test", mocks.NewMockRepository(), settings)
			updateCmd.SetOut(&updateOut)
			updateCmd.SetErr(&updateOut)
			updateCmd.SetArgs([]string{"update", name, "--dry-run"})
			Expect(updateCmd.Execute()).To(MatchError(ContainSubstring(`manager "mise" does not support safe update`)))
		},
		Entry("Aider", "Aider", "uv@latest pipx:aider-chat[python=3.12]@latest", "pipx:aider-chat", false),
		Entry("fast-agent", "fast-agent", "uv@latest pipx:fast-agent-mcp[python=3.12]@latest", "pipx:fast-agent-mcp", false),
		Entry("Minion Code", "Minion Code", "uv@latest pipx:minion-code[python=3.12]@latest", "pipx:minion-code", false),
		Entry("Mistral Vibe", "Mistral Vibe", "uv@latest pipx:mistral-vibe[python=3.14]@latest", "pipx:mistral-vibe", true),
	)

	It("resolves Ollama with system hook-driven install, curl/zstd dependencies, and full cleanup uninstall", func() {
		app, ok := agents["Ollama"]
		Expect(ok).To(BeTrue(), "expected Ollama in ai-agents catalog")

		ubuntu := platform.DetectionResult{
			OS:               "linux",
			Distribution:     "ubuntu",
			DistributionLike: []string{"debian"},
			Version:          "24.04",
			Architecture:     "amd64",
		}
		resolved, ok := app.SelectedOptionForPlatform("linux", ubuntu)
		Expect(ok).To(BeTrue())
		Expect(resolved.Provider).To(Equal("curlpipe"))
		Expect(resolved.Scope).To(BeEmpty())
		Expect(resolved.InstalledBinary()).To(Equal("/usr/local/bin/ollama"), "absolute so a mise ollama on PATH is not mistaken for the system install")
		Expect(resolved.DownloadURL()).To(BeEmpty())
		Expect(resolved.DependsOn).To(Equal([]string{"curl", "zstd"}))
		Expect(resolved.Hooks.PostInstall).To(HaveLen(2))
		Expect(resolved.Hooks.PostInstall[1].Scope).To(Equal("system"))
		Expect(resolved.Hooks.PostInstall[1].Shell).To(ContainSubstring("systemctl enable --now ollama"))
		Expect(resolved.Hooks.PostInstall[0].Scope).To(Equal("system"))
		Expect(resolved.Hooks.PostInstall[0].Shell).NotTo(ContainSubstring("install.sh"))
		Expect(resolved.UninstallCommand()).To(And(
			ContainSubstring("systemctl stop ollama"),
			ContainSubstring("systemctl disable ollama"),
			ContainSubstring("/etc/systemd/system/ollama.service"),
			ContainSubstring("/usr/local/bin/ollama"),
			ContainSubstring("/usr/local/lib/ollama"),
			ContainSubstring("userdel ollama"),
			ContainSubstring("groupdel ollama"),
			ContainSubstring("/usr/share/ollama"),
		))
		macOpt, hasMac := app.SelectedOptionForPlatform("darwin", platform.DetectionResult{OS: "darwin", Architecture: "arm64"})
		Expect(hasMac).To(BeTrue())
		Expect(macOpt.Provider).To(Equal("brew"))
		Expect(macOpt.InstallCommand()).To(Equal("ollama-app"))
		Expect(macOpt.Config).To(HaveKeyWithValue("cask", true))
		winOpt, hasWin := app.SelectedOptionForPlatform("windows", platform.DetectionResult{OS: "windows", Architecture: "amd64"})
		Expect(hasWin).To(BeTrue())
		Expect(winOpt.Provider).To(Equal("winget"))
		Expect(winOpt.InstallCommand()).To(Equal("Ollama.Ollama"))

		// On a host without curl and zstd, both install before Ollama (#721).
		GinkgoT().Setenv("PATH", GinkgoT().TempDir())
		plan, err := agentapi.PlanInstall(context.Background(), settings, agentapi.PlanRequest{Names: []string{"Ollama"}})
		Expect(err).NotTo(HaveOccurred())
		Expect(plan.DependencyOrder).To(Equal([]string{"curl", "zstd", "Ollama"}))

		var out bytes.Buffer
		cmd := commands.NewRootCmd("test", mocks.NewMockRepository(), settings)
		cmd.SetOut(&out)
		cmd.SetErr(&out)
		cmd.SetArgs([]string{"install", "--dry-run", "Ollama"})
		Expect(cmd.Execute()).To(Succeed())
		Expect(out.String()).To(ContainSubstring("Would install Ollama"))
	})

	It("resolves LM Studio to its .deb on Ubuntu and the AppImage on other Linux", func() {
		app, ok := agents["LM Studio"]
		Expect(ok).To(BeTrue(), "expected LM Studio in ai-agents catalog")

		fedora := platform.DetectionResult{
			OS:           "linux",
			Distribution: "fedora",
			Version:      "41",
			Architecture: "amd64",
		}
		// Not in the table above: its .deb is limited to Debian and Ubuntu, so the
		// host-detecting install plan would pick the AppImage on macOS CI.
		ubuntu := platform.DetectionResult{OS: "linux", Distribution: "ubuntu", DistributionLike: []string{"debian"}, Version: "24.04", Architecture: "amd64"}
		deb, hasDeb := app.SelectedOptionForPlatform("linux", ubuntu)
		Expect(hasDeb).To(BeTrue())
		Expect(deb.Provider).To(Equal("deb"))
		Expect(deb.DownloadURL()).To(Equal("https://lmstudio.ai/download/latest/linux/x64?format=deb"))
		Expect(deb.UninstallCommand()).To(Equal("lm-studio"))

		resolved, hasFedora := app.SelectedOptionForPlatform("linux", fedora)
		Expect(hasFedora).To(BeTrue())
		Expect(resolved.Provider).To(Equal("appimage"))
		Expect(resolved.DownloadURL()).To(Equal("https://lmstudio.ai/download/latest/linux/x64"))
		Expect(resolved.InstalledBinary()).To(Equal("LM-Studio.AppImage"))
		macOpt, hasMac := app.SelectedOptionForPlatform("darwin", platform.DetectionResult{OS: "darwin", Architecture: "arm64"})
		Expect(hasMac).To(BeTrue())
		Expect(macOpt.Provider).To(Equal("brew"))
		Expect(macOpt.InstallCommand()).To(Equal("lm-studio"))
		Expect(macOpt.Config).To(HaveKeyWithValue("cask", true))
		winOpt, hasWin := app.SelectedOptionForPlatform("windows", platform.DetectionResult{OS: "windows", Architecture: "amd64"})
		Expect(hasWin).To(BeTrue())
		Expect(winOpt.Provider).To(Equal("winget"))
		Expect(winOpt.InstallCommand()).To(Equal("ElementLabs.LMStudio"))
	})
})
