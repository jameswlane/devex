package main_test

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	sdk "github.com/jameswlane/devex/packages/plugin-sdk"
	"github.com/jameswlane/devex/packages/plugin-sdk/sdktest"
	"github.com/jameswlane/devex/packages/plugin-sdk/sdktest/testhost"
	main "github.com/jameswlane/devex/packages/tool-shell"
)

type backupResultData struct {
	Shell      string   `json:"shell"`
	BackupPath string   `json:"backup_path"`
	Files      []string `json:"files"`
	Count      int      `json:"count"`
	Skipped    []string `json:"skipped"`
}

var _ = Describe("Shell Backup", func() {
	var plugin *main.ShellPlugin

	setupBackupEnv := func(shell string) string {
		home := GinkgoT().TempDir()
		testhost.SetHome(GinkgoT(), home)
		GinkgoT().Setenv("SHELL", shell)
		GinkgoT().Setenv("DEVEX_DATA_DIR", "")
		GinkgoT().Setenv("XDG_DATA_HOME", "")
		return home
	}

	BeforeEach(func() {
		plugin = main.NewShellPlugin()
	})

	Describe("handleBackup", func() {
		Context("when shell detection fails", func() {
			It("should return appropriate error", func() {
				Skip("Integration test - requires controlled shell environment")
			})
		})
	})

	Describe("Backup File Selection", func() {
		Context("for bash", func() {
			It("should include standard bash configuration files", func() {
				Skip("Integration test - requires bash-specific file handling")
			})
		})

		Context("for zsh", func() {
			It("should include standard zsh configuration files", func() {
				Skip("Integration test - requires zsh-specific file handling")
			})
		})

		Context("for fish", func() {
			It("copies config.fish and functions recursively", func() {
				home := setupBackupEnv("/usr/bin/fish")

				fishDir := filepath.Join(home, ".config", "fish")
				nestedDir := filepath.Join(fishDir, "functions", "nested")
				Expect(os.MkdirAll(nestedDir, 0o755)).To(Succeed())

				Expect(os.WriteFile(filepath.Join(fishDir, "config.fish"), []byte("# fish config\n"), 0o600)).To(Succeed())
				Expect(os.WriteFile(filepath.Join(fishDir, "functions", "a.fish"), []byte("function a\nend\n"), 0o644)).To(Succeed())
				Expect(os.WriteFile(filepath.Join(nestedDir, "b.fish"), []byte("function b\nend\n"), 0o600)).To(Succeed())

				resp, err := sdktest.RunProvider(context.Background(), plugin, sdktest.NewRequest("backup").Build())
				Expect(err).NotTo(HaveOccurred())
				Expect(resp.Results).To(HaveLen(1))
				Expect(resp.Results[0].Status).To(Equal(sdk.StatusInstalled))
				Expect(resp.Results[0].Changes).To(HaveLen(3))

				var data backupResultData
				Expect(json.Unmarshal(resp.Results[0].Data, &data)).To(Succeed())
				var raw map[string]any
				Expect(json.Unmarshal(resp.Results[0].Data, &raw)).To(Succeed())

				Expect(data.Shell).To(Equal("fish"))
				Expect(data.Count).To(Equal(3))
				Expect(raw).NotTo(HaveKey("skipped"))

				dstConfig := filepath.Join(data.BackupPath, "config.fish")
				dstA := filepath.Join(data.BackupPath, "functions", "a.fish")
				dstB := filepath.Join(data.BackupPath, "functions", "nested", "b.fish")
				Expect(data.Files).To(ConsistOf(dstConfig, dstA, dstB))

				Expect(os.ReadFile(dstConfig)).To(Equal([]byte("# fish config\n")))
				Expect(os.ReadFile(dstA)).To(Equal([]byte("function a\nend\n")))
				Expect(os.ReadFile(dstB)).To(Equal([]byte("function b\nend\n")))
			})

			It("follows a symlinked functions directory and symlinked files while recording broken symlinks as skipped", func() {
				if runtime.GOOS == "windows" {
					Skip("symlinks require elevated privileges on Windows")
				}

				home := setupBackupEnv("/usr/bin/fish")

				dotfilesDir := GinkgoT().TempDir()
				realFuncsDir := filepath.Join(dotfilesDir, "fish-functions")
				Expect(os.MkdirAll(realFuncsDir, 0o755)).To(Succeed())

				Expect(os.WriteFile(filepath.Join(realFuncsDir, "real.fish"), []byte("function real\nend\n"), 0o644)).To(Succeed())

				linkedTarget := filepath.Join(dotfilesDir, "linked-target.fish")
				Expect(os.WriteFile(linkedTarget, []byte("function linked\nend\n"), 0o600)).To(Succeed())
				testhost.Symlink(GinkgoT(), linkedTarget, filepath.Join(realFuncsDir, "linked.fish"))
				testhost.Symlink(GinkgoT(), filepath.Join(dotfilesDir, "does-not-exist.fish"), filepath.Join(realFuncsDir, "broken.fish"))

				fishDir := filepath.Join(home, ".config", "fish")
				Expect(os.MkdirAll(fishDir, 0o755)).To(Succeed())
				Expect(os.WriteFile(filepath.Join(fishDir, "config.fish"), []byte("# fish config\n"), 0o644)).To(Succeed())
				testhost.Symlink(GinkgoT(), realFuncsDir, filepath.Join(fishDir, "functions"))

				resp, err := sdktest.RunProvider(context.Background(), plugin, sdktest.NewRequest("backup").Build())
				Expect(err).NotTo(HaveOccurred())
				Expect(resp.Results).To(HaveLen(1))
				Expect(resp.Results[0].Status).To(Equal(sdk.StatusInstalled))
				Expect(resp.Results[0].Changes).To(HaveLen(3))

				var data backupResultData
				Expect(json.Unmarshal(resp.Results[0].Data, &data)).To(Succeed())

				Expect(data.Shell).To(Equal("fish"))
				Expect(data.Count).To(Equal(3))

				dstConfig := filepath.Join(data.BackupPath, "config.fish")
				dstReal := filepath.Join(data.BackupPath, "functions", "real.fish")
				dstLinked := filepath.Join(data.BackupPath, "functions", "linked.fish")
				Expect(data.Files).To(ConsistOf(dstConfig, dstReal, dstLinked))
				Expect(data.Skipped).To(ConsistOf(filepath.Join(fishDir, "functions", "broken.fish")))

				Expect(os.ReadFile(dstConfig)).To(Equal([]byte("# fish config\n")))
				Expect(os.ReadFile(dstReal)).To(Equal([]byte("function real\nend\n")))
				Expect(os.ReadFile(dstLinked)).To(Equal([]byte("function linked\nend\n")))

				targetInfo, err := os.Stat(linkedTarget)
				Expect(err).NotTo(HaveOccurred())
				dstLinkedInfo, err := os.Stat(dstLinked)
				Expect(err).NotTo(HaveOccurred())
				Expect(dstLinkedInfo.Mode().Perm()).To(Equal(targetInfo.Mode().Perm()))
			})
		})
	})

	Describe("Backup directory", func() {
		backup := func() backupResultData {
			resp, err := sdktest.RunProvider(context.Background(), plugin, sdktest.NewRequest("backup").Build())
			Expect(err).NotTo(HaveOccurred())
			Expect(resp.Results).To(HaveLen(1))
			var data backupResultData
			Expect(json.Unmarshal(resp.Results[0].Data, &data)).To(Succeed())
			return data
		}

		It("gives backups made in the same second their own directories", func() {
			bashrc := filepath.Join(setupBackupEnv("/bin/bash"), ".bashrc")
			contents := map[string]string{}
			for _, content := range []string{"# one\n", "# two\n", "# three\n"} {
				Expect(os.WriteFile(bashrc, []byte(content), 0o600)).To(Succeed())
				contents[backup().BackupPath] = content
			}

			Expect(contents).To(HaveLen(3))
			for path, content := range contents {
				Expect(os.ReadFile(filepath.Join(path, ".bashrc"))).To(BeEquivalentTo(content))
			}
		})

		It("leaves DevEx backups out when they are inside the fish functions directory", func() {
			functions := filepath.Join(setupBackupEnv("/usr/bin/fish"), ".config", "fish", "functions")
			GinkgoT().Setenv("DEVEX_DATA_DIR", filepath.Join(functions, "devex"))
			Expect(os.MkdirAll(functions, 0o755)).To(Succeed())
			Expect(os.WriteFile(filepath.Join(functions, "a.fish"), []byte("function a\nend\n"), 0o644)).To(Succeed())

			// The second backup must not copy the first one either.
			for range 2 {
				data := backup()
				Expect(data.Files).To(ConsistOf(filepath.Join(data.BackupPath, "functions", "a.fish")))
				Expect(data.Skipped).To(BeEmpty())
				Expect(filepath.Join(data.BackupPath, "functions", "devex", "backups")).NotTo(BeADirectory())
			}
		})
	})

	Describe("Backup Operations", func() {
		Context("when files exist", func() {
			It("preserves source permissions on a 0600 .bashrc backup", func() {
				home := setupBackupEnv("/bin/bash")

				bashrc := filepath.Join(home, ".bashrc")
				Expect(os.WriteFile(bashrc, []byte("export API_TOKEN=secret\n"), 0o600)).To(Succeed())
				srcInfo, err := os.Stat(bashrc)
				Expect(err).NotTo(HaveOccurred())

				resp, err := sdktest.RunProvider(context.Background(), plugin, sdktest.NewRequest("backup").Build())
				Expect(err).NotTo(HaveOccurred())
				Expect(resp.Results).To(HaveLen(1))
				Expect(resp.Results[0].Status).To(Equal(sdk.StatusInstalled))
				Expect(resp.Results[0].Changes).To(HaveLen(1))

				var data backupResultData
				Expect(json.Unmarshal(resp.Results[0].Data, &data)).To(Succeed())
				var raw map[string]any
				Expect(json.Unmarshal(resp.Results[0].Data, &raw)).To(Succeed())

				Expect(data.Shell).To(Equal("bash"))
				Expect(data.Count).To(Equal(1))
				Expect(data.Files).To(ConsistOf(filepath.Join(data.BackupPath, ".bashrc")))
				Expect(raw).NotTo(HaveKey("skipped"))

				dstInfo, err := os.Stat(data.Files[0])
				Expect(err).NotTo(HaveOccurred())
				Expect(dstInfo.Mode().Perm()).To(Equal(srcInfo.Mode().Perm()))
				Expect(os.ReadFile(data.Files[0])).To(Equal([]byte("export API_TOKEN=secret\n")))
			})
		})

		It("keeps source permissions that the umask would remove", func() {
			home := setupBackupEnv("/bin/bash")
			bashrc := filepath.Join(home, ".bashrc")
			Expect(os.WriteFile(bashrc, []byte("# rc\n"), 0o600)).To(Succeed())
			Expect(os.Chmod(bashrc, 0o666)).To(Succeed())

			resp, err := sdktest.RunProvider(context.Background(), plugin, sdktest.NewRequest("backup").Build())
			Expect(err).NotTo(HaveOccurred())
			info, err := os.Stat(resp.Results[0].Changes[0].Name)
			Expect(err).NotTo(HaveOccurred())
			Expect(info.Mode().Perm()).To(Equal(os.FileMode(0o666)))
		})

		It("explains how to take over a backup directory it cannot write to", func() {
			if runtime.GOOS == "windows" || os.Geteuid() == 0 {
				Skip("needs directory permissions that apply to the current user")
			}
			home := setupBackupEnv("/bin/bash")
			GinkgoT().Setenv("DEVEX_DATA_DIR", filepath.Join(home, "$data"))
			backups := filepath.Join(home, "$data", "backups")
			Expect(os.MkdirAll(backups, 0o755)).To(Succeed())
			Expect(os.Chmod(backups, 0o555)).To(Succeed())
			DeferCleanup(os.Chmod, backups, os.FileMode(0o755))

			_, err := sdktest.RunProvider(context.Background(), plugin, sdktest.NewRequest("backup").Build())
			Expect(err).To(MatchError(ContainSubstring(`sudo chown -R "$USER" '` + backups + `'`)))
		})

		Context("when nothing can be copied", func() {
			It("fails and names the source", func() {
				if runtime.GOOS == "windows" {
					Skip("symlinks require elevated privileges on Windows")
				}
				home := setupBackupEnv("/bin/bash")
				bashrc := filepath.Join(home, ".bashrc")
				testhost.Symlink(GinkgoT(), filepath.Join(home, "missing"), bashrc)

				_, err := sdktest.RunProvider(context.Background(), plugin, sdktest.NewRequest("backup").Build())
				Expect(err).To(MatchError(ContainSubstring("could not copy " + bashrc)))
			})
		})

		Context("when files don't exist", func() {
			It("should skip non-existent files gracefully", func() {
				Skip("Integration test - requires file existence checking")
			})

			It("should provide appropriate messaging", func() {
				Skip("Integration test - requires output verification")
			})
		})
	})

	Describe("Error Handling", func() {
		Context("directory creation failures", func() {
			It("should handle backup directory creation errors", func() {
				Skip("Integration test - requires permission error simulation")
			})
		})

		Context("file operations failures", func() {
			It("should handle file read errors gracefully", func() {
				Skip("Integration test - requires file permission scenarios")
			})

			It("should handle file write errors gracefully", func() {
				Skip("Integration test - requires disk space/permission scenarios")
			})
		})

		Context("home directory access", func() {
			It("should handle home directory access errors", func() {
				Skip("Integration test - requires environment manipulation")
			})
		})
	})

	Describe("Security Considerations", func() {
		Context("file path handling", func() {
			It("should safely construct backup paths", func() {
				Skip("Integration test - requires path traversal security testing")
			})

			It("should prevent directory traversal attacks", func() {
				Skip("Integration test - requires security boundary testing")
			})
		})

		Context("file operations", func() {
			It("should safely read configuration files", func() {
				Skip("Integration test - requires safe file operation verification")
			})

			It("should safely write backup files", func() {
				Skip("Integration test - requires secure write operation testing")
			})
		})
	})
})
