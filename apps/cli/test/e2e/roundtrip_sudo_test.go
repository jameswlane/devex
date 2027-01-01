//go:build e2e

package e2e_test

import (
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"time"

	managed "github.com/jameswlane/devex/packages/plugin-sdk/shellrc"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/jameswlane/devex/apps/cli/internal/setupundo"
	"github.com/jameswlane/devex/apps/cli/internal/testhelper"
	"github.com/jameswlane/devex/apps/cli/internal/undo"
)

var _ = Describe("Sudo invoking-user round trip", Label("destructive", "roundtrip"), func() {
	var (
		home, absBinary      string
		testerUID, testerGID uint32
		rootBefore           map[string]string
	)

	runSudo := func(preserveHome bool, args ...string) (string, string, error) {
		sudoArgs := []string{}
		if preserveHome {
			sudoArgs = append(sudoArgs, "--preserve-env=HOME")
		}
		sudoArgs = append(sudoArgs,
			"DEVEX_NONINTERACTIVE=1",
			"DEVEX_PLUGIN_REGISTRY_URL="+sandbox.registry,
			absBinary,
		)
		sudoArgs = append(sudoArgs, args...)
		return sandbox.runWithStderr(home, "sudo", time.Minute, nil, sudoArgs...)
	}

	assertAllTesterOwned := func() {
		GinkgoHelper()
		for rel, rec := range snapshotHomeAll(home) {
			Expect(rec.UID).To(Equal(testerUID), "path %s owned by uid %d instead of tester %d", rel, rec.UID, testerUID)
			Expect(rec.GID).To(Equal(testerGID), "path %s owned by gid %d instead of tester %d", rel, rec.GID, testerGID)
		}
	}

	assertRootUntouched := func() {
		GinkgoHelper()
		var changed []string
		after := snapshotRoot(home)
		for path, meta := range after {
			if rootBefore[path] != meta {
				changed = append(changed, path)
			}
		}
		for path := range rootBefore {
			if _, ok := after[path]; !ok {
				changed = append(changed, path)
			}
		}
		sort.Strings(changed)
		checkKnown("", true, "sudo-root", func() {
			Expect(changed).To(BeEmpty(), "paths changed in /root: %s", strings.Join(changed, ", "))
		})
	}

	BeforeEach(func() {
		if os.Getenv("DEVEX_E2E_DESTRUCTIVE") != "1" {
			Skip("requires DEVEX_E2E_DESTRUCTIVE=1 in a disposable sandbox")
		}

		var err error
		absBinary, err = exec.LookPath(sandbox.binary)
		Expect(err).NotTo(HaveOccurred(), "resolve devex binary path")

		testerUID = uint32(os.Getuid())
		testerGID = uint32(os.Getgid())

		home = sandbox.home
		rootBefore = snapshotRoot(home)
		savedHome, err := os.MkdirTemp(sandbox.work, "saved-home-")
		Expect(err).NotTo(HaveOccurred())
		moveDirEntries(home, savedHome)
		DeferCleanup(func() {
			clearDirWithSudo(home)
			moveDirEntries(savedHome, home)
			Expect(os.Remove(savedHome)).To(Succeed())
		})
		DeferCleanup(func() { cleanupRootAdditions(home, rootBefore) })
	})

	It("syncs, inspects, and rolls back dotfiles in tester's home under plain sudo and with HOME preserved", func() {
		repo := GinkgoT().TempDir()
		git := func(args ...string) {
			out, err := sandbox.run(home, "git", 30*time.Second, map[string]string{"GIT_CONFIG_NOSYSTEM": "1"},
				testhelper.GitArgs(repo, append([]string{"-c", "user.name=tester", "-c", "user.email=tester@example.com"}, args...)...)...)
			Expect(err).NotTo(HaveOccurred(), "git %v failed:\n%s", args, out)
		}
		git("init", "--quiet", "--initial-branch", "main")
		Expect(os.MkdirAll(filepath.Join(repo, "git"), 0o755)).To(Succeed())
		Expect(os.WriteFile(filepath.Join(repo, "zshrc"), []byte("export DOTFILES_SYNCED=1\n"), 0o600)).To(Succeed())
		Expect(os.WriteFile(filepath.Join(repo, "git", "config"), []byte("[user]\n\tname = Dotfiles\n"), 0o600)).To(Succeed())
		manifest := "files:\n  - source: zshrc\n    destination: ~/.zshrc\n  - source: git/config\n    destination: ~/.config/git/config\n"
		Expect(os.WriteFile(filepath.Join(repo, "devex-dotfiles.yaml"), []byte(manifest), 0o600)).To(Succeed())
		git("add", ".")
		git("commit", "--quiet", "-m", "initial dotfiles")

		// Only the tester's own Git configuration knows where this URL leads.
		const repoURL = "https://dotfiles.invalid/tester"
		Expect(os.WriteFile(filepath.Join(home, ".gitconfig"), []byte(fmt.Sprintf("[url %q]\n\tinsteadOf = %s\n", "file://"+repo, repoURL)), 0o600)).To(Succeed())

		originalZshrc := []byte("# original zshrc\n")
		zshrcPath := filepath.Join(home, ".zshrc")
		gitConfigPath := filepath.Join(home, ".config", "git", "config")

		for _, preserveHome := range []bool{false, true} {
			Expect(os.WriteFile(zshrcPath, originalZshrc, 0o640)).To(Succeed())
			Expect(os.Chmod(zshrcPath, 0o640)).To(Succeed())

			stdout, stderr, err := runSudo(preserveHome, "dotfiles", "sync", "--repo", repoURL, "--yes")
			Expect(err).NotTo(HaveOccurred(), "dotfiles sync (preserveHome=%v) failed:\nstdout:\n%s\nstderr:\n%s", preserveHome, stdout, stderr)
			Expect(stdout).To(ContainSubstring("Deployed 2 file(s)"))

			assertFile(zshrcPath, []byte("export DOTFILES_SYNCED=1\n"), 0o600, testerUID, testerGID)
			assertDirModeOwned(filepath.Join(home, ".config", "git"), 0o700, testerUID, testerGID)
			assertFile(gitConfigPath, []byte("[user]\n\tname = Dotfiles\n"), 0o600, testerUID, testerGID)

			backups, err := filepath.Glob(zshrcPath + ".*.devex-bak")
			Expect(err).NotTo(HaveOccurred())
			Expect(backups).To(HaveLen(1), "expected one backup of .zshrc")
			assertFile(backups[0], originalZshrc, 0o640, testerUID, testerGID)
			assertAllTesterOwned()
			assertRootUntouched()

			statusOut, statusErr, err := runSudo(preserveHome, "dotfiles", "status", "--format", "json")
			Expect(err).NotTo(HaveOccurred(), "dotfiles status failed:\nstdout:\n%s\nstderr:\n%s", statusOut, statusErr)
			var status struct {
				Files []struct {
					Destination string `json:"destination"`
					State       string `json:"state"`
				} `json:"files"`
			}
			Expect(json.Unmarshal([]byte(statusOut), &status)).To(Succeed())
			Expect(status.Files).To(HaveLen(2))
			for _, f := range status.Files {
				Expect(f.State).To(Equal("unchanged"))
				Expect(f.Destination).To(HavePrefix(home + string(os.PathSeparator)))
			}

			rbOut, rbErr, err := runSudo(preserveHome, "dotfiles", "rollback", "--yes")
			Expect(err).NotTo(HaveOccurred(), "dotfiles rollback failed:\nstdout:\n%s\nstderr:\n%s", rbOut, rbErr)
			assertFile(zshrcPath, originalZshrc, 0o640, testerUID, testerGID)
			Expect(gitConfigPath).NotTo(BeAnExistingFile())
			assertAllTesterOwned()
			assertRootUntouched()
		}
	})

	It("undoes a recorded setup operation in tester's home and keeps ~/.bashrc tester-owned", func() {
		bashrcPath := filepath.Join(home, ".bashrc")
		Expect(os.WriteFile(bashrcPath, []byte(roundtripOriginalBashrc), 0o640)).To(Succeed())
		Expect(os.Chmod(bashrcPath, 0o640)).To(Succeed())
		_, err := managed.Apply(bashrcPath, []string{"export SUDO_UNDO_PROBE=1"})
		Expect(err).NotTo(HaveOccurred())
		resolvedBashrc, err := filepath.EvalSymlinks(bashrcPath)
		Expect(err).NotTo(HaveOccurred())

		dirs := sandbox.paths(home, nil)
		Expect(os.MkdirAll(filepath.Join(dirs.Config, "config"), 0o750)).To(Succeed())
		Expect(os.MkdirAll(dirs.State, 0o750)).To(Succeed())

		encoded, err := setupundo.Encode([]setupundo.Change{{
			Kind:        setupundo.KindShellRC,
			Description: "DevEx block in " + bashrcPath,
			Path:        bashrcPath,
			Existed:     true,
			Target:      resolvedBashrc,
		}})
		Expect(err).NotTo(HaveOccurred())

		history := undo.UndoHistory{
			Operations: []*undo.UndoOperation{{
				ID:          "setup-e2e-sudo-1",
				Timestamp:   time.Now().UTC(),
				Operation:   setupundo.Operation,
				Description: "devex setup: 1 system changes",
				CanUndo:     true,
				Metadata:    map[string]interface{}{setupundo.MetadataKey: encoded},
			}},
		}
		historyBytes, err := json.MarshalIndent(history, "", "  ")
		Expect(err).NotTo(HaveOccurred())
		Expect(os.WriteFile(filepath.Join(dirs.State, undo.UndoHistoryFile), historyBytes, 0o600)).To(Succeed())

		stdout, stderr, err := runSudo(false, "undo", "setup-e2e-sudo-1", "--force")
		checkKnown("", true, "sudo-undo", func() {
			Expect(err).NotTo(HaveOccurred(), "sudo undo failed:\nstdout:\n%s\nstderr:\n%s", stdout, stderr)
			assertFile(bashrcPath, []byte(roundtripOriginalBashrc), 0o640, testerUID, testerGID)
		})
		assertAllTesterOwned()
		assertRootUntouched()
	})

	It("picks tester's login shell in setup --dry-run when root's shell differs", func() {
		passwd, err := os.ReadFile("/etc/passwd")
		Expect(err).NotTo(HaveOccurred())
		loginShellFor := func(username string) string {
			for _, line := range strings.Split(string(passwd), "\n") {
				fields := strings.Split(line, ":")
				if len(fields) >= 7 && fields[0] == username {
					return strings.TrimSpace(fields[6])
				}
			}
			return ""
		}
		origTesterShell := loginShellFor("tester")
		Expect(origTesterShell).NotTo(BeEmpty(), "read tester login shell from /etc/passwd")
		rootShell := loginShellFor("root")

		targetShell := "/usr/bin/zsh"
		if filepath.Base(rootShell) == "zsh" {
			targetShell = "/bin/bash"
		}
		out, err := sandbox.run(home, "sudo", 30*time.Second, nil, "usermod", "-s", targetShell, "tester")
		Expect(err).NotTo(HaveOccurred(), "usermod tester shell failed:\n%s", out)
		DeferCleanup(func() {
			restoreOut, restoreErr := sandbox.run(home, "sudo", 30*time.Second, nil, "usermod", "-s", origTesterShell, "tester")
			Expect(restoreErr).NotTo(HaveOccurred(), "restore tester shell failed:\n%s", restoreOut)
		})

		stdout, stderr, err := runSudo(false, "setup", "--non-interactive", "--dry-run", "--offline", "--no-defaults")
		Expect(err).NotTo(HaveOccurred(), "sudo setup --dry-run failed:\nstdout:\n%s\nstderr:\n%s", stdout, stderr)
		Expect(stdout).To(ContainSubstring("Shell: "+filepath.Base(targetShell)), "expected tester's login shell in setup plan:\n%s", stdout)
		Expect(snapshotRoot(home)).To(Equal(rootBefore), "sudo setup --dry-run must not touch /root")
	})

	It("uninstalls a sudo-installed app, removing its managed copy and leaving nothing root-owned in home", func() {
		srcDir := GinkgoT().TempDir()
		srcFile := filepath.Join(srcDir, "probe.conf")
		Expect(os.WriteFile(srcFile, []byte("probe=1\n"), 0o600)).To(Succeed())

		cfgPath := filepath.Join(srcDir, "sudo-uninstall.yaml")
		cfg := fmt.Sprintf(`applications:
  - name: sudo-uninstall-probe
    description: Minimal script app for sudo install/uninstall test
    category: Utilities
    install:
      - provider: script
        platforms: [linux]
        config_files:
          - source: %s
            destination: ~/.config/sudo-uninstall-probe/app.conf
        script:
          options:
            command: "true"
            uninstall_command: "true"
`, srcFile)
		Expect(os.WriteFile(cfgPath, []byte(cfg), 0o600)).To(Succeed())

		stdout, stderr, err := runSudo(false, "install", "--non-interactive", "--offline", "--config", cfgPath)
		Expect(err).NotTo(HaveOccurred(), "sudo install failed:\nstdout:\n%s\nstderr:\n%s", stdout, stderr)

		destPath := filepath.Join(home, ".config", "sudo-uninstall-probe", "app.conf")
		assertFile(destPath, []byte("probe=1\n"), 0o600, testerUID, testerGID)
		assertAllTesterOwned()

		uOut, uErr, err := runSudo(false, "uninstall", "--app", "sudo-uninstall-probe", "--force", "--offline", "--backup=false", "--stop-services=false", "--config", cfgPath)
		Expect(err).NotTo(HaveOccurred(), "sudo uninstall failed:\nstdout:\n%s\nstderr:\n%s", uOut, uErr)

		Expect(destPath).NotTo(BeAnExistingFile())
		assertAllTesterOwned()
		assertRootUntouched()
	})
})
