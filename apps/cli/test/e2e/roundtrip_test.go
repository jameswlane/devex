//go:build e2e

package e2e_test

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strings"
	"syscall"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

type fileRecord struct {
	SHA256 string
	Mode   os.FileMode
	UID    uint32
	GID    uint32
	Mtime  int64
	Type   string
}

const (
	roundtripOriginalBashrc       = "# user bashrc\nexport ROUNDTRIP_ORIGINAL=1\n"
	roundtripOriginalGitconfig    = "[core]\n\teditor = true\n"
	roundtripOriginalExistingConf = "roundtrip_existing=user-original\n"
)

func knownIssue(command string, useSudo bool, check string) (int, string) {
	distro := currentDistro()
	sudoOnOpenSUSE := useSudo && strings.HasPrefix(distro, "opensuse-")
	switch check {
	case "dry-run-root":
		if sudoOnOpenSUSE {
			return 1421, `dry run wrote DevEx's cache to /root/\.cache/devex`
		}
	case "real-run":
		if sudoOnOpenSUSE {
			return 1421, `elevated storage must remain beneath invoking user's home: /root/\.local/share/devex/plugins`
		}
	case "status-healthy":
		if strings.HasPrefix(distro, "centos") {
			return 1422, `unhealthy apps: roundtrip-dos2unix=warning \[Security updates available for dos2unix\], roundtrip-tree=warning \[Security updates available for tree\]\n`
		}
	case "dry-run-hooks":
		return 1409, `dry-run missing hooks/shell entries: roundtrip/pre-install, roundtrip/post-install, DEVEX_ROUNDTRIP=ready, \.local/share/roundtrip/bin`
	case "dry-run-git":
		if command == "setup" {
			return 1410, `dry-run missing git identity: Round Trip, roundtrip@example\.com`
		}
	case "dry-run-config-files":
		if useSudo {
			return 1361, `dry run planned both config_files copies, and no backup, in /root/\.config/roundtrip`
		}
	case "config-files":
		if useSudo {
			return 1361, `found config_files in /root/\.config/roundtrip and /root/\.local/state/devex/config-files`
		}
	case "git-config":
		if useSudo && command == "setup" {
			return 1411, `found git identity in /root/\.gitconfig`
		}
	case "uninstall-existing-conf":
		if !useSudo {
			return 1412, `existing\.conf not restored; original remains in \.devex-bak`
		}
	case "uninstall-bashrc":
		if !useSudo {
			return 1412, `only the DevEx block is left in \.bashrc after uninstall`
		}
	case "undo-bashrc":
		if !useSudo && command == "setup" {
			return 1413, `only the DevEx block is left in \.bashrc after undo`
		}
	}
	return 0, ""
}

func checkKnown(command string, useSudo bool, check string, assert func()) {
	GinkgoHelper()
	issue, signature := knownIssue(command, useSudo, check)
	if issue == 0 {
		assert()
		return
	}
	runKnownCheck(check, issue, signature, func(entry string) {
		AddReportEntry(entry, ReportEntryVisibilityAlways)
	}, assert)
}

func runKnownCheck(check string, issue int, signature string, report func(string), assert func()) {
	GinkgoHelper()
	err := InterceptGomegaFailure(assert)
	if err == nil {
		Expect(err).To(HaveOccurred(), "check %s passes; remove known issue #%d from roundtrip_test.go", check, issue)
		return
	}
	if regexp.MustCompile(signature).MatchString(err.Error()) {
		report(fmt.Sprintf("[known] %s fails: issue #%d", check, issue))
		return
	}
	Expect(err).NotTo(HaveOccurred(), "%s", err.Error())
}

var _ = Describe("Known issue helper", Label("roundtrip"), func() {
	It("accepts a known failure and rejects a pass or different failure", func() {
		var reports []string
		report := func(msg string) { reports = append(reports, msg) }

		// Known failure is accepted and recorded.
		err := InterceptGomegaFailure(func() {
			runKnownCheck("sample-known", 999, `expected bug signature`, report, func() {
				Expect(false).To(BeTrue(), "expected bug signature")
			})
		})
		Expect(err).NotTo(HaveOccurred())
		Expect(reports).To(Equal([]string{"[known] sample-known fails: issue #999"}))

		// A passing check is rejected so stale entries get removed.
		err = InterceptGomegaFailure(func() {
			runKnownCheck("sample-pass", 998, `expected bug signature`, report, func() {
				Expect(true).To(BeTrue())
			})
		})
		Expect(err).To(HaveOccurred())
		Expect(err.Error()).To(ContainSubstring("check sample-pass passes; remove known issue #998 from roundtrip_test.go"))

		// A different failure is rejected with its error.
		err = InterceptGomegaFailure(func() {
			runKnownCheck("sample-other", 997, `expected bug signature`, report, func() {
				Expect(false).To(BeTrue(), "unrelated regression boom")
			})
		})
		Expect(err).To(HaveOccurred())
		Expect(err.Error()).To(ContainSubstring("unrelated regression boom"))
		Expect(reports).To(HaveLen(1))
	})
})

var _ = Describe("Configuration round trip", func() {
	for _, command := range []string{"install", "setup"} {
		for _, useSudo := range []bool{false, true} {
			actor := "tester"
			if useSudo {
				actor = "sudo"
			}

			Describe(fmt.Sprintf("%s as %s", command, actor), Ordered, Label("destructive", "roundtrip"), func() {
				var (
					home, absBinary               string
					configFile, failingConfigFile string
					fixtureAppConf, fixtureExist  []byte
					testerUID, testerGID          uint32
					pkgsBefore                    []string
					homeBefore, homeAfterRun      map[string]fileRecord
					fullHomeBefore, fullHomeAfter map[string]fileRecord
					rootBefore, rootAfter         map[string]string
					dryRunStdout                  string
					blockedBy                     int
				)

				// The container starts without a login session, so nothing else sets SHELL.
				testerEnv := map[string]string{"SHELL": "/bin/bash"}

				runTarget := func(targetHome string, args ...string) (string, string, error) {
					if !useSudo {
						return sandbox.runWithStderr(targetHome, sandbox.binary, packageInstallTimeout, testerEnv, args...)
					}
					sudoArgs := append([]string{
						"DEVEX_NONINTERACTIVE=1",
						"DEVEX_PLUGIN_REGISTRY_URL=" + sandbox.registry,
						absBinary,
					}, args...)
					return sandbox.runWithStderr(targetHome, "sudo", packageInstallTimeout, nil, sudoArgs...)
				}

				BeforeAll(func() {
					if os.Getenv("DEVEX_E2E_DESTRUCTIVE") != "1" {
						Skip("requires DEVEX_E2E_DESTRUCTIVE=1 in a disposable sandbox")
					}

					var err error
					absBinary, err = exec.LookPath(sandbox.binary)
					Expect(err).NotTo(HaveOccurred(), "resolve devex binary path")

					testerUID = uint32(os.Getuid())
					testerGID = uint32(os.Getgid())

					fixtureDir := fixturePath("roundtrip")
					configFile = filepath.Join(fixtureDir, "config.yaml")
					failingConfigFile = filepath.Join(fixtureDir, "failing-hook.yaml")
					fixtureAppConf, err = os.ReadFile(filepath.Join(fixtureDir, "app.conf"))
					Expect(err).NotTo(HaveOccurred())
					fixtureExist, err = os.ReadFile(filepath.Join(fixtureDir, "existing.conf"))
					Expect(err).NotTo(HaveOccurred())

					// Relative config_files sources resolve from the CLI's working directory (sandbox.work).
					stagedFixtures := filepath.Join(sandbox.work, "roundtrip")
					Expect(os.RemoveAll(stagedFixtures)).To(Succeed())
					Expect(os.CopyFS(stagedFixtures, os.DirFS(fixtureDir))).To(Succeed())

					if useSudo {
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
					} else {
						home = sandbox.isolatedHome()
					}

					pkgsBefore = installedPackages(home)
					Expect(packageNameSet(pkgsBefore)).NotTo(Or(HaveKey("dos2unix"), HaveKey("tree")), "the fixture's packages must not be pre-installed")
					DeferCleanup(func() { cleanupRoundtripPackages(home) })

					// Seed the user's pre-existing files before any DevEx invocation.
					Expect(os.WriteFile(filepath.Join(home, ".bashrc"), []byte(roundtripOriginalBashrc), 0640)).To(Succeed())
					Expect(os.Chmod(filepath.Join(home, ".bashrc"), 0640)).To(Succeed())
					Expect(os.WriteFile(filepath.Join(home, ".gitconfig"), []byte(roundtripOriginalGitconfig), 0600)).To(Succeed())
					Expect(os.Chmod(filepath.Join(home, ".gitconfig"), 0600)).To(Succeed())
					existingDir := filepath.Join(home, ".config/roundtrip")
					Expect(os.MkdirAll(existingDir, 0750)).To(Succeed())
					existingPath := filepath.Join(existingDir, "existing.conf")
					Expect(os.WriteFile(existingPath, []byte(roundtripOriginalExistingConf), 0640)).To(Succeed())
					Expect(os.Chmod(existingPath, 0640)).To(Succeed())

					homeBefore = snapshotHomeOutsideDevex(home)
					fullHomeBefore = snapshotHomeAll(home)
				})

				BeforeEach(func() {
					if blockedBy != 0 {
						Skip(fmt.Sprintf("the real run fails because of issue #%d", blockedBy))
					}
				})

				It("1. dry run changes nothing on the system", func() {
					cacheDir := sandbox.paths(home, nil).Cache
					before := snapshotHomeExcept(home, cacheDir)
					stdout, stderr, err := runTarget(home, command, "--non-interactive", "--config", configFile, "--dry-run")
					Expect(err).NotTo(HaveOccurred(), "dry run failed:\nstdout:\n%s\nstderr:\n%s", stdout, stderr)
					dryRunStdout = stdout

					Expect(installedPackages(home)).To(Equal(pkgsBefore), "dry run must not change installed packages")
					Expect(snapshotHomeExcept(home, cacheDir)).To(Equal(before), "dry run must not change anything but DevEx's cache")
					if useSudo {
						checkKnown(command, useSudo, "dry-run-root", func() {
							after := snapshotRoot(home)
							if len(unexpectedRootChanges(rootBefore, after, "/root/.cache/devex")) == 0 {
								Expect(after).To(Equal(rootBefore), "dry run wrote DevEx's cache to /root/.cache/devex")
							}
							Expect(after).To(Equal(rootBefore), "dry run must not touch /root")
						})
					}
				})

				It("2. dry run lists everything in the configuration and nothing else", func() {
					hookTokens := []string{"roundtrip/pre-install", "roundtrip/post-install", "DEVEX_ROUNDTRIP=ready", ".local/share/roundtrip/bin"}
					gitTokens := []string{"Round Trip", "roundtrip@example.com"}
					apps, copies, backups, other := parseDryRun(dryRunStdout)
					Expect(apps).To(Equal([]string{"roundtrip-tree via " + nativeMethod(), "roundtrip-dos2unix via " + nativeMethod()}))

					checkKnown(command, useSudo, "dry-run-config-files", func() {
						copiesTo := func(base string) []string {
							return []string{
								"roundtrip/app.conf -> " + base + "/.config/roundtrip/new/app.conf",
								"roundtrip/existing.conf -> " + base + "/.config/roundtrip/existing.conf",
							}
						}
						if slices.Equal(copies, copiesTo("/root")) && len(backups) == 0 {
							Expect(copies).To(Equal(copiesTo(home)), "dry run planned both config_files copies, and no backup, in /root/.config/roundtrip")
						}
						Expect(copies).To(Equal(copiesTo(home)))
						Expect(backups).To(Equal([]string{filepath.Join(home, ".config/roundtrip/existing.conf")}))
					})
					checkKnown(command, useSudo, "dry-run-hooks", func() {
						missing := missingFrom(dryRunStdout, hookTokens)
						Expect(missing).To(BeEmpty(), "dry-run missing hooks/shell entries: %s", strings.Join(missing, ", "))
					})
					if command == "setup" {
						checkKnown(command, useSudo, "dry-run-git", func() {
							missing := missingFrom(dryRunStdout, gitTokens)
							Expect(missing).To(BeEmpty(), "dry-run missing git identity: %s", strings.Join(missing, ", "))
						})
					}
					Expect(other).To(BeEmpty(), "every line of the plan must have a form that parseDryRun knows:\n%s", dryRunStdout)
				})

				It("3. real run installs exactly the listed packages, dependency first", func() {
					stdout, stderr, err := runTarget(home, command, "--non-interactive", "--config", configFile)
					combined := stdout + stderr
					checkKnown(command, useSudo, "real-run", func() {
						Expect(err).NotTo(HaveOccurred(), "real run failed:\n%s", combined)
					})
					if err != nil {
						Expect(installedPackages(home)).To(Equal(pkgsBefore), "blocked run must not change packages")
						Expect(snapshotHomeOutsideDevex(home)).To(Equal(homeBefore), "blocked run must not change the user's files")
						Expect(unexpectedRootChanges(rootBefore, snapshotRoot(home), "/root/.cache/devex", "/root/.local/state/devex")).To(BeEmpty(),
							"blocked run must not change anything in /root but DevEx's own files")
						blockedBy, _ = knownIssue(command, useSudo, "real-run")
						return
					}

					treeIdx := regexp.MustCompile(`(?m)^installed roundtrip-tree$`).FindStringIndex(combined)
					dosIdx := regexp.MustCompile(`(?m)^installed roundtrip-dos2unix$`).FindStringIndex(combined)
					Expect(treeIdx).NotTo(BeNil(), "must report roundtrip-tree installed:\n%s", combined)
					Expect(dosIdx).NotTo(BeNil(), "must report roundtrip-dos2unix installed:\n%s", combined)
					Expect(treeIdx[0]).To(BeNumerically("<", dosIdx[0]), "roundtrip-tree must install before roundtrip-dos2unix:\n%s", combined)
					Expect(combined).To(ContainSubstring("installed 2 of 2 applications"))

					pkgsAfterRun := installedPackages(home)
					Expect(addedPackageNames(pkgsBefore, pkgsAfterRun)).To(Equal([]string{"dos2unix", "tree"}))
					Expect(addedPackageNames(pkgsAfterRun, pkgsBefore)).To(BeEmpty(), "real run must not remove or replace packages")
					homeAfterRun = snapshotHomeOutsideDevex(home)
					fullHomeAfter = snapshotHomeAll(home)
					if useSudo {
						rootAfter = snapshotRoot(home)
					}
				})

				It("4. writes config files, backup, and hook outputs with expected permissions and ownership", func() {
					// Hook outputs always run as the invoking user in their home.
					hookDir := filepath.Join(home, "roundtrip")
					assertDirModeOwned(hookDir, 0750, testerUID, testerGID)
					assertFile(filepath.Join(hookDir, "pre-install"), []byte("dos2unix=absent\ntree=present\n"), 0640, testerUID, testerGID)
					assertFile(filepath.Join(hookDir, "post-install"), []byte("ready\n"), 0640, testerUID, testerGID)

					checkKnown(command, useSudo, "config-files", func() {
						appConfPath := filepath.Join(home, ".config/roundtrip/new/app.conf")
						existingPath := filepath.Join(home, ".config/roundtrip/existing.conf")
						if useSudo {
							if _, err := os.Stat(appConfPath); os.IsNotExist(err) {
								if rootHasConfigFiles(home, rootAfter, fixtureAppConf, fixtureExist) {
									Expect(appConfPath).To(BeAnExistingFile(),
										"found config_files in /root/.config/roundtrip and /root/.local/state/devex/config-files instead of %s", home)
								}
							}
						}
						assertDirModeOwned(filepath.Join(home, ".config/roundtrip/new"), 0700, testerUID, testerGID)
						assertFile(appConfPath, fixtureAppConf, 0600, testerUID, testerGID)
						assertFile(existingPath, fixtureExist, 0600, testerUID, testerGID)

						backups, err := filepath.Glob(filepath.Join(home, ".config/roundtrip/existing.conf.*.devex-bak"))
						Expect(err).NotTo(HaveOccurred())
						Expect(backups).To(HaveLen(1), "expected one backup of existing.conf")
						assertFile(backups[0], []byte(roundtripOriginalExistingConf), 0640, testerUID, testerGID)
					})
				})

				It("5. updates .bashrc and exposes shell_init and PATH in a new interactive bash", func() {
					bashrcPath := filepath.Join(home, ".bashrc")
					data, err := os.ReadFile(bashrcPath)
					Expect(err).NotTo(HaveOccurred())
					outside, entries := splitDevexBlock(string(data))
					Expect(outside).To(Equal(roundtripOriginalBashrc), ".bashrc must keep the user's lines and gain one DevEx block:\n%s", data)
					Expect(entries).To(HaveLen(2), "one line for shell_init and one for path:\n%s", data)
					Expect(entries).To(ContainElement("export DEVEX_ROUNDTRIP=ready"))
					assertModeOwned(bashrcPath, 0640, testerUID, testerGID)

					interactiveShell := func(shellHome string) []string {
						stdout, stderr, err := sandbox.runWithStderr(shellHome, "bash", 30*time.Second, map[string]string{"HISTFILE": "/dev/null"},
							"-ic", `printf '%s\n%s\n' "$DEVEX_ROUNDTRIP" "$PATH"`)
						Expect(err).NotTo(HaveOccurred(), "interactive bash failed:\nstdout:\n%s\nstderr:\n%s", stdout, stderr)
						return strings.Split(strings.TrimSuffix(stdout, "\n"), "\n")
					}
					plain := interactiveShell(sandbox.isolatedHome())
					Expect(plain).To(HaveLen(2))
					Expect(interactiveShell(home)).To(Equal([]string{"ready", filepath.Join(home, ".local/share/roundtrip/bin") + ":" + plain[1]}))
				})

				It("6. configures Git identity only for setup while preserving existing settings", func() {
					gitconfigPath := filepath.Join(home, ".gitconfig")
					if command == "install" {
						assertFile(gitconfigPath, []byte(roundtripOriginalGitconfig), 0600, testerUID, testerGID)
						return
					}

					assertModeOwned(gitconfigPath, 0600, testerUID, testerGID)
					gitEnv := map[string]string{"GIT_CONFIG_NOSYSTEM": "1"}
					editor, err := sandbox.run(home, "git", 30*time.Second, gitEnv, "config", "--global", "--get", "core.editor")
					Expect(err).NotTo(HaveOccurred(), "core.editor must still be set:\n%s", editor)
					Expect(editor).To(Equal("true\n"))

					checkKnown(command, useSudo, "git-config", func() {
						nameOut, nameErr := sandbox.run(home, "git", 30*time.Second, gitEnv, "config", "--global", "--get", "user.name")
						emailOut, emailErr := sandbox.run(home, "git", 30*time.Second, gitEnv, "config", "--global", "--get", "user.email")
						if useSudo && nameErr != nil && emailErr != nil && nameOut+emailOut == "" {
							if rootHasGitIdentity(home, "Round Trip", "roundtrip@example.com") {
								Expect(nameErr).NotTo(HaveOccurred(), "found git identity in /root/.gitconfig instead of %s/.gitconfig", home)
							}
						}
						Expect(nameErr).NotTo(HaveOccurred(), "git user.name missing:\n%s", nameOut)
						Expect(emailErr).NotTo(HaveOccurred(), "git user.email missing:\n%s", emailOut)
						Expect(nameOut).To(Equal("Round Trip\n"))
						Expect(emailOut).To(Equal("roundtrip@example.com\n"))
					})
				})

				It("7. leaves no unexpected files in home or /root and keeps tester ownership", func() {
					changed := diffChangedPaths(homeBefore, homeAfterRun)

					bashrcBackups, err := filepath.Glob(filepath.Join(home, ".bashrc.devex-bak-*"))
					Expect(err).NotTo(HaveOccurred())
					Expect(bashrcBackups).To(HaveLen(1), "expected one .bashrc.devex-bak-* backup")
					assertFile(bashrcBackups[0], []byte(roundtripOriginalBashrc), 0640, testerUID, testerGID)
					bashrcBackupRel, err := filepath.Rel(home, bashrcBackups[0])
					Expect(err).NotTo(HaveOccurred())

					expected := []string{
						".bashrc",
						bashrcBackupRel,
						"roundtrip",
						"roundtrip/pre-install",
						"roundtrip/post-install",
					}

					configFilesInRoot, _ := knownIssue(command, useSudo, "config-files")
					if configFilesInRoot == 0 {
						existBackups, err := filepath.Glob(filepath.Join(home, ".config/roundtrip/existing.conf.*.devex-bak"))
						Expect(err).NotTo(HaveOccurred())
						Expect(existBackups).To(HaveLen(1))
						existBackupRel, err := filepath.Rel(home, existBackups[0])
						Expect(err).NotTo(HaveOccurred())
						expected = append(expected,
							".config/roundtrip",
							".config/roundtrip/new",
							".config/roundtrip/new/app.conf",
							".config/roundtrip/existing.conf",
							existBackupRel,
						)
					}

					gitInRoot, _ := knownIssue(command, useSudo, "git-config")
					if command == "setup" && gitInRoot == 0 {
						expected = append(expected, ".gitconfig")
					}

					Expect(changed).To(ConsistOf(expected), "unexpected home changes outside DevEx dirs")

					if useSudo {
						for rel, rec := range fullHomeAfter {
							before, existed := fullHomeBefore[rel]
							if existed && before == rec {
								continue
							}
							Expect(rec.UID).To(Equal(testerUID), "path %s owned by uid %d instead of tester %d", rel, rec.UID, testerUID)
							Expect(rec.GID).To(Equal(testerGID), "path %s owned by gid %d instead of tester %d", rel, rec.GID, testerGID)
						}

						var known []string
						if configFilesInRoot != 0 {
							known = append(known, "/root/.config/roundtrip/new/app.conf", "/root/.config/roundtrip/existing.conf", "/root/.local/state/devex/config-files")
						}
						if gitInRoot != 0 {
							known = append(known, "/root/.gitconfig")
						}
						unexpectedRoot := unexpectedRootChanges(rootBefore, rootAfter, known...)
						Expect(unexpectedRoot).To(BeEmpty(), "unexpected additions/changes in /root: %v", unexpectedRoot)
					}
				})

				It("8. devex status reports both apps installed, healthy, and dependency linked", func() {
					output, err := sandbox.run(home, sandbox.binary, time.Minute, nil, "status", "--all", "--format", "json", "--config", configFile)
					Expect(err).NotTo(HaveOccurred(), "status failed:\n%s", output)
					location := jsonStart.FindStringIndex(output)
					Expect(location).NotTo(BeNil(), "status must print JSON:\n%s", output)

					var apps []struct {
						Name         string   `json:"name"`
						Installed    bool     `json:"installed"`
						Status       string   `json:"status"`
						Issues       []string `json:"issues"`
						Dependencies []struct {
							Name      string `json:"name"`
							Installed bool   `json:"installed"`
						} `json:"dependencies"`
					}
					Expect(json.Unmarshal([]byte(output[location[0]:]), &apps)).To(Succeed(), "decode status JSON:\n%s", output)
					Expect(apps).To(HaveLen(2), "status must report exactly two apps:\n%s", output)

					byName := make(map[string]int, len(apps))
					var unhealthy []string
					for i, app := range apps {
						byName[app.Name] = i
						Expect(app.Installed).To(BeTrue(), "%s must be installed", app.Name)
						if app.Status != "healthy" || len(app.Issues) > 0 {
							unhealthy = append(unhealthy, fmt.Sprintf("%s=%s %v", app.Name, app.Status, app.Issues))
						}
					}
					sort.Strings(unhealthy)
					checkKnown(command, useSudo, "status-healthy", func() {
						Expect(unhealthy).To(BeEmpty(), "unhealthy apps: %s\n", strings.Join(unhealthy, ", "))
					})
					Expect(byName).To(HaveKey("roundtrip-tree"))
					Expect(byName).To(HaveKey("roundtrip-dos2unix"))

					dos := apps[byName["roundtrip-dos2unix"]]
					foundDep := false
					for _, dep := range dos.Dependencies {
						if dep.Name == "roundtrip-tree" && dep.Installed {
							foundDep = true
						}
					}
					Expect(foundDep).To(BeTrue(), "roundtrip-dos2unix must list dependency roundtrip-tree as installed: %+v", dos.Dependencies)
				})

				It("9. second run skips both apps and changes nothing", func() {
					time.Sleep(1100 * time.Millisecond)
					pkgsPreSecond := installedPackages(home)
					homePreSecond := snapshotHomeForRepeat(home)
					var rootPreSecond map[string]string
					if useSudo {
						rootPreSecond = snapshotRoot(home)
					}

					stdout, stderr, err := runTarget(home, command, "--non-interactive", "--config", configFile)
					combined := stdout + stderr
					Expect(err).NotTo(HaveOccurred(), "second run failed:\n%s", combined)
					Expect(combined).To(ContainSubstring("skipped roundtrip-tree (already installed)"))
					Expect(combined).To(ContainSubstring("skipped roundtrip-dos2unix (already installed)"))
					Expect(combined).To(ContainSubstring("installed 0 of 2 applications"))

					Expect(installedPackages(home)).To(Equal(pkgsPreSecond), "second run must not change packages")
					Expect(installedApps(home, configFile)).To(ConsistOf("roundtrip-dos2unix", "roundtrip-tree"), "second run must keep both apps recorded")
					Expect(snapshotHomeForRepeat(home)).To(Equal(homePreSecond), "second run must not change home")
					if useSudo {
						Expect(snapshotRoot(home)).To(Equal(rootPreSecond), "second run must not change /root")
					}
				})

				if !useSudo {
					if command == "setup" {
						It("10. undo restores .gitconfig and .bashrc", func() {
							bashrcBefore, err := os.ReadFile(filepath.Join(home, ".bashrc"))
							Expect(err).NotTo(HaveOccurred())
							output, err := sandbox.run(home, sandbox.binary, time.Minute, testerEnv, "undo", "--force")
							Expect(err).NotTo(HaveOccurred(), "undo failed:\n%s", output)

							assertFile(filepath.Join(home, ".gitconfig"), []byte(roundtripOriginalGitconfig), 0600, testerUID, testerGID)

							assertModeOwned(filepath.Join(home, ".bashrc"), 0640, testerUID, testerGID)
							checkKnown(command, useSudo, "undo-bashrc", func() {
								assertOriginalBashrc(home, "undo", bashrcBefore)
							})
						})
					}

					It("11. uninstall removes packages, managed config files, and restores user files", func() {
						bashrcBefore, err := os.ReadFile(filepath.Join(home, ".bashrc"))
						Expect(err).NotTo(HaveOccurred())
						output, err := sandbox.run(home, sandbox.binary, packageInstallTimeout, testerEnv,
							"uninstall", "--apps", "roundtrip-dos2unix,roundtrip-tree", "--force", "--config", configFile)
						Expect(err).NotTo(HaveOccurred(), "uninstall failed:\n%s", output)

						Expect(installedPackages(home)).To(Equal(pkgsBefore), "uninstall must restore pre-run package set")
						_, err = os.Stat(filepath.Join(home, ".config/roundtrip/new/app.conf"))
						Expect(os.IsNotExist(err)).To(BeTrue(), "new/app.conf must be removed on uninstall")

						checkKnown(command, useSudo, "uninstall-existing-conf", func() {
							existingPath := filepath.Join(home, ".config/roundtrip/existing.conf")
							backups, err := filepath.Glob(existingPath + ".*.devex-bak")
							Expect(err).NotTo(HaveOccurred())
							if _, err := os.Lstat(existingPath); os.IsNotExist(err) && len(backups) == 1 {
								assertFile(backups[0], []byte(roundtripOriginalExistingConf), 0640, testerUID, testerGID)
								Expect(existingPath).To(BeAnExistingFile(), "existing.conf not restored; original remains in .devex-bak")
							}
							assertFile(existingPath, []byte(roundtripOriginalExistingConf), 0640, testerUID, testerGID)
						})

						assertFile(filepath.Join(home, ".gitconfig"), []byte(roundtripOriginalGitconfig), 0600, testerUID, testerGID)
						assertModeOwned(filepath.Join(home, ".bashrc"), 0640, testerUID, testerGID)
						checkKnown(command, useSudo, "uninstall-bashrc", func() {
							assertOriginalBashrc(home, "uninstall", bashrcBefore)
						})
					})

					It("12. failing hooks fail the run, leave apps untracked, and block pre-hook package install", func() {
						failHome := sandbox.isolatedHome()
						stdout, stderr, err := runTarget(failHome, command, "--non-interactive", "--config", failingConfigFile)
						combined := stdout + stderr
						var exitErr *exec.ExitError
						Expect(errors.As(err, &exitErr)).To(BeTrue(), "failing hooks must exit non-zero:\n%s", combined)
						Expect(exitErr.ExitCode()).NotTo(Equal(0))

						Expect(combined).To(MatchRegexp(`(?m)^failed roundtrip-pre-fails: .*pre-install.*exit status 3$`))
						Expect(combined).To(MatchRegexp(`(?m)^failed roundtrip-post-fails: .*post-install.*exit status 4$`))

						lines := nonEmptyLines(combined)
						Expect(lines).NotTo(BeEmpty())
						// Final error line(s) must name both failing apps.
						tail := strings.Join(lines[max(0, len(lines)-3):], "\n")
						Expect(tail).To(And(ContainSubstring("roundtrip-pre-fails"), ContainSubstring("roundtrip-post-fails")),
							"final error must name both failing apps:\n%s", combined)

						tracked := installedApps(failHome, failingConfigFile)
						Expect(tracked).NotTo(ContainElement("roundtrip-pre-fails"))
						Expect(tracked).NotTo(ContainElement("roundtrip-post-fails"))

						pkgsAfterFailure := installedPackages(failHome)
						Expect(addedPackageNames(pkgsBefore, pkgsAfterFailure)).To(Equal([]string{"tree"}),
							"only the app whose hook runs after the install may leave its package")
						Expect(addedPackageNames(pkgsAfterFailure, pkgsBefore)).To(BeEmpty(), "failing hooks must not remove or replace packages")
					})
				}
			})
		}
	}
})

// installedPackages returns sorted "name\tversion" entries from the native package manager.
func installedPackages(home string) []string {
	var entries []string
	switch nativeMethod() {
	case "apt":
		output, err := sandbox.run(home, "dpkg-query", 30*time.Second, nil, "-W", "-f", "${Package}\t${Version}\t${db:Status-Status}\n")
		Expect(err).NotTo(HaveOccurred(), "dpkg-query failed:\n%s", output)
		for _, line := range strings.Split(output, "\n") {
			fields := strings.Split(line, "\t")
			if len(fields) == 3 && fields[2] == "installed" {
				entries = append(entries, fields[0]+"\t"+fields[1])
			}
		}
	case "dnf", "zypper":
		output, err := sandbox.run(home, "rpm", 30*time.Second, nil, "-qa", "--qf", "%{NAME}\t%{VERSION}-%{RELEASE}\n")
		Expect(err).NotTo(HaveOccurred(), "rpm -qa failed:\n%s", output)
		for _, line := range strings.Split(output, "\n") {
			if line = strings.TrimSpace(line); line != "" {
				entries = append(entries, line)
			}
		}
	case "pacman":
		output, err := sandbox.run(home, "pacman", 30*time.Second, map[string]string{"LC_ALL": "C"}, "-Q")
		Expect(err).NotTo(HaveOccurred(), "pacman -Q failed:\n%s", output)
		for _, line := range strings.Split(output, "\n") {
			fields := strings.Fields(line)
			if len(fields) == 2 {
				entries = append(entries, fields[0]+"\t"+fields[1])
			}
		}
	default:
		Fail("unsupported native package manager: " + nativeMethod())
	}
	sort.Strings(entries)
	return entries
}

func packageNameSet(entries []string) map[string]struct{} {
	set := make(map[string]struct{}, len(entries))
	for _, entry := range entries {
		name, _, _ := strings.Cut(entry, "\t")
		set[name] = struct{}{}
	}
	return set
}

func addedPackageNames(before, after []string) []string {
	counts := make(map[string]int, len(before))
	for _, entry := range before {
		counts[entry]++
	}
	var added []string
	for _, entry := range after {
		if counts[entry] > 0 {
			counts[entry]--
			continue
		}
		name, _, _ := strings.Cut(entry, "\t")
		added = append(added, name)
	}
	sort.Strings(added)
	return added
}

func cleanupRoundtripPackages(home string) {
	installed := packageNameSet(installedPackages(home))
	var toRemove []string
	for _, pkg := range []string{"dos2unix", "tree"} {
		if _, ok := installed[pkg]; ok {
			toRemove = append(toRemove, pkg)
		}
	}
	if len(toRemove) == 0 {
		return
	}
	var args []string
	switch nativeMethod() {
	case "apt":
		args = append([]string{"DEBIAN_FRONTEND=noninteractive", "apt-get", "remove", "--purge", "-y"}, toRemove...)
	case "dnf":
		args = append([]string{"dnf", "remove", "-y"}, toRemove...)
	case "zypper":
		args = append([]string{"zypper", "--non-interactive", "remove"}, toRemove...)
	case "pacman":
		args = append([]string{"pacman", "-R", "--noconfirm"}, toRemove...)
	}
	output, err := sandbox.run(home, "sudo", 3*time.Minute, nil, args...)
	Expect(err).NotTo(HaveOccurred(), "cleanup packages %v failed:\n%s", toRemove, output)
}

func snapshotHomeAll(home string) map[string]fileRecord {
	return walkHome(home, nil)
}

func snapshotHomeOutsideDevex(home string) map[string]fileRecord {
	dirs := sandbox.paths(home, nil)
	return snapshotHomeExcept(home, dirs.Config, dirs.Data, dirs.State, dirs.Cache)
}

func snapshotHomeExcept(home string, excluded ...string) map[string]fileRecord {
	// XDG parent dirs may be created or have their mtime updated when DevEx creates its own dirs.
	ancestors := xdgAncestorSet(home, excluded)
	return walkHome(home, func(fullPath, rel string, d fs.DirEntry) (skipDir bool, omit bool) {
		for _, dir := range excluded {
			if fullPath == dir || strings.HasPrefix(fullPath, dir+string(os.PathSeparator)) {
				return d.IsDir(), true
			}
		}
		if d.IsDir() {
			if _, isAncestor := ancestors[rel]; isAncestor {
				return false, true
			}
		}
		return false, false
	})
}

func snapshotHomeForRepeat(home string) map[string]fileRecord {
	dirs := sandbox.paths(home, nil)
	logsDir := dirs.Logs()
	cacheDir := dirs.Cache
	stateDir := dirs.State
	return walkHome(home, func(fullPath, _ string, d fs.DirEntry) (skipDir bool, omit bool) {
		if fullPath == logsDir || strings.HasPrefix(fullPath, logsDir+string(os.PathSeparator)) {
			return d.IsDir(), true
		}
		if fullPath == cacheDir || strings.HasPrefix(fullPath, cacheDir+string(os.PathSeparator)) {
			return d.IsDir(), true
		}
		if filepath.Dir(fullPath) == stateDir && strings.HasPrefix(filepath.Base(fullPath), "state.db") {
			return false, true
		}
		return false, false
	})
}

func xdgAncestorSet(home string, dirs []string) map[string]struct{} {
	ancestors := map[string]struct{}{}
	for _, dir := range dirs {
		cur := filepath.Dir(dir)
		for cur != home && cur != "/" && cur != "." && strings.HasPrefix(cur, home+string(os.PathSeparator)) {
			rel, err := filepath.Rel(home, cur)
			if err == nil {
				ancestors[rel] = struct{}{}
			}
			cur = filepath.Dir(cur)
		}
	}
	return ancestors
}

func walkHome(home string, filter func(fullPath, rel string, d fs.DirEntry) (skipDir, omit bool)) map[string]fileRecord {
	records := map[string]fileRecord{}
	err := filepath.WalkDir(home, func(path string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			if os.IsPermission(walkErr) {
				rel, _ := filepath.Rel(home, path)
				records[rel] = fileRecord{Type: "unreadable"}
				return nil
			}
			return walkErr
		}
		if path == home {
			return nil
		}
		rel, err := filepath.Rel(home, path)
		if err != nil {
			return err
		}
		if filter != nil {
			skipDir, omit := filter(path, rel, d)
			if skipDir {
				return filepath.SkipDir
			}
			if omit {
				return nil
			}
		}
		info, err := os.Lstat(path)
		if err != nil {
			return err
		}
		stat, ok := info.Sys().(*syscall.Stat_t)
		Expect(ok).To(BeTrue(), "expected syscall.Stat_t for %s", path)
		rec := fileRecord{
			Mode:  info.Mode().Perm(),
			UID:   stat.Uid,
			GID:   stat.Gid,
			Mtime: info.ModTime().UnixNano(),
		}
		switch {
		case info.Mode().IsRegular():
			rec.Type = "file"
			f, openErr := os.Open(path)
			if openErr != nil {
				if os.IsPermission(openErr) {
					rec.SHA256 = "<permission-denied>"
				} else {
					return openErr
				}
			} else {
				_ = f.Close()
				rec.SHA256 = checksum(path)
			}
		case info.IsDir():
			rec.Type = "dir"
		case info.Mode()&os.ModeSymlink != 0:
			rec.Type = "symlink"
			target, err := os.Readlink(path)
			if err != nil {
				return err
			}
			rec.SHA256 = target
		default:
			rec.Type = "other"
		}
		records[rel] = rec
		return nil
	})
	Expect(err).NotTo(HaveOccurred(), "walk %s", home)
	return records
}

func diffChangedPaths(before, after map[string]fileRecord) []string {
	var changed []string
	for path, rec := range after {
		if prev, ok := before[path]; !ok || prev != rec {
			changed = append(changed, path)
		}
	}
	for path := range before {
		if _, ok := after[path]; !ok {
			changed = append(changed, path)
		}
	}
	sort.Strings(changed)
	return changed
}

// snapshotRoot lists /root using bash globstar/dotglob/nullglob + coreutils stat
// because find and diff are not installed on minimal openSUSE images.
func snapshotRoot(home string) map[string]string {
	script := `shopt -s globstar dotglob nullglob
for p in /root/**; do
  p="${p%/}"
  [[ "$p" == /root ]] && continue
  stat -c '%n|%a|%u:%g|%s|%.9Y|%F' -- "$p"
done | LC_ALL=C sort`
	output, err := sandbox.run(home, "sudo", 30*time.Second, nil, "bash", "-c", script)
	Expect(err).NotTo(HaveOccurred(), "snapshot /root failed:\n%s", output)
	entries := map[string]string{}
	for _, line := range strings.Split(output, "\n") {
		if line == "" {
			continue
		}
		path, meta, ok := strings.Cut(line, "|")
		Expect(ok).To(BeTrue(), "unexpected stat output line: %q", line)
		entries[path] = meta
	}
	return entries
}

func cleanupRootAdditions(home string, before map[string]string) {
	after := snapshotRoot(home)
	var added []string
	for path := range after {
		if _, existed := before[path]; !existed {
			added = append(added, path)
		}
	}
	if len(added) == 0 {
		return
	}
	// Remove top-most new paths so nested children go with their new parent dirs.
	sort.Strings(added)
	var topLevel []string
	for _, path := range added {
		nested := false
		for _, parent := range topLevel {
			if strings.HasPrefix(path, parent+"/") {
				nested = true
				break
			}
		}
		if !nested && strings.HasPrefix(path, "/root/") {
			topLevel = append(topLevel, path)
		}
	}
	if len(topLevel) == 0 {
		return
	}
	args := append([]string{"rm", "-rf", "--"}, topLevel...)
	output, err := sandbox.run(home, "sudo", 30*time.Second, nil, args...)
	Expect(err).NotTo(HaveOccurred(), "cleanup /root additions %v failed:\n%s", topLevel, output)
}

func moveDirEntries(src, dst string) {
	entries, err := os.ReadDir(src)
	Expect(err).NotTo(HaveOccurred(), "read dir %s", src)
	for _, entry := range entries {
		from := filepath.Join(src, entry.Name())
		to := filepath.Join(dst, entry.Name())
		// mv preserves mtimes across overlayfs layers where os.Rename fails with EXDEV.
		output, err := exec.Command("mv", "--", from, to).CombinedOutput()
		Expect(err).NotTo(HaveOccurred(), "mv %s %s failed:\n%s", from, to, string(output))
	}
}

func clearDirWithSudo(dir string) {
	entries, err := os.ReadDir(dir)
	Expect(err).NotTo(HaveOccurred(), "read dir %s for cleanup", dir)
	if len(entries) == 0 {
		return
	}
	args := []string{"rm", "-rf", "--"}
	for _, entry := range entries {
		args = append(args, filepath.Join(dir, entry.Name()))
	}
	output, err := sandbox.run(dir, "sudo", 30*time.Second, nil, args...)
	Expect(err).NotTo(HaveOccurred(), "clear %s failed:\n%s", dir, output)
}

var (
	dryRunInstallRe = regexp.MustCompile(`^Would install (\S+) via channel (\S+) \(channels: [^()]+ \(default\)\) \(scope: [^()]+\)$`)
	dryRunCopyRe    = regexp.MustCompile(`^Copy (\S+ -> \S+)(?: \(create parent directories\))?$`)
	dryRunBackupRe  = regexp.MustCompile(`^Back up (\S+) -> (\S+)\.\d{8}T[\d.]+\.devex-bak$`)
	dryRunScopeRe   = regexp.MustCompile(`^Hooks and configuration copies: scope=user, intended user=tester$`)
)

// parseDryRun sorts every line of the plan; lines of an unknown form end up in
// other. When the plan starts to show hooks (#1409) or the Git identity (#1410),
// add the exact form of those lines here.
func parseDryRun(stdout string) (apps, copies, backups, other []string) {
	for _, line := range nonEmptyLines(stdout) {
		if m := dryRunInstallRe.FindStringSubmatch(line); m != nil {
			apps = append(apps, m[1]+" via "+m[2])
		} else if m := dryRunCopyRe.FindStringSubmatch(line); m != nil {
			copies = append(copies, m[1])
		} else if m := dryRunBackupRe.FindStringSubmatch(line); m != nil && m[1] == m[2] {
			backups = append(backups, m[1])
		} else if !dryRunScopeRe.MatchString(line) {
			other = append(other, line)
		}
	}
	return apps, copies, backups, other
}

func missingFrom(text string, values []string) []string {
	var missing []string
	for _, value := range values {
		if !strings.Contains(text, value) {
			missing = append(missing, value)
		}
	}
	return missing
}

// splitDevexBlock returns the startup file without DevEx's block, and the
// block's lines without comments.
func splitDevexBlock(content string) (outside string, entries []string) {
	before, rest, found := strings.Cut(content, "# >>> devex >>>\n")
	block, after, closed := strings.Cut(rest, "# <<< devex <<<\n")
	if !found || !closed {
		return content, nil
	}
	for _, line := range nonEmptyLines(block) {
		if !strings.HasPrefix(line, "#") {
			entries = append(entries, line)
		}
	}
	return before + after, entries
}

// assertOriginalBashrc names the known leftover only when the action didn't
// touch the file that the install wrote.
func assertOriginalBashrc(home, action string, beforeAction []byte) {
	GinkgoHelper()
	got, err := os.ReadFile(filepath.Join(home, ".bashrc"))
	Expect(err).NotTo(HaveOccurred())
	if outside, _ := splitDevexBlock(string(got)); outside == roundtripOriginalBashrc && bytes.Equal(got, beforeAction) {
		Expect(string(got)).To(Equal(roundtripOriginalBashrc), "only the DevEx block is left in .bashrc after %s", action)
	}
	Expect(string(got)).To(Equal(roundtripOriginalBashrc))
}

func rootHasConfigFiles(home string, rootSnapshot map[string]string, appConf, existConf []byte) bool {
	appPath := "/root/.config/roundtrip/new/app.conf"
	existPath := "/root/.config/roundtrip/existing.conf"
	statePath := "/root/.local/state/devex/config-files"
	if _, ok := rootSnapshot[appPath]; !ok {
		return false
	}
	if _, ok := rootSnapshot[existPath]; !ok {
		return false
	}
	if _, ok := rootSnapshot[statePath]; !ok {
		return false
	}
	for _, path := range []string{appPath, existPath} {
		if !strings.HasPrefix(rootSnapshot[path], "600|0:0|") {
			return false
		}
	}
	gotApp, err := sandbox.run(home, "sudo", 15*time.Second, nil, "cat", appPath)
	if err != nil || !bytes.Equal([]byte(gotApp), appConf) {
		return false
	}
	gotExist, err := sandbox.run(home, "sudo", 15*time.Second, nil, "cat", existPath)
	if err != nil || !bytes.Equal([]byte(gotExist), existConf) {
		return false
	}
	return true
}

func rootHasGitIdentity(home, wantName, wantEmail string) bool {
	nameOut, nameErr := sandbox.run(home, "sudo", 15*time.Second, nil, "git", "config", "--file", "/root/.gitconfig", "--get", "user.name")
	emailOut, emailErr := sandbox.run(home, "sudo", 15*time.Second, nil, "git", "config", "--file", "/root/.gitconfig", "--get", "user.email")
	return nameErr == nil && emailErr == nil && nameOut == wantName+"\n" && emailOut == wantEmail+"\n"
}

// unexpectedRootChanges returns what changed in /root, except the known paths and
// anything below them. The directories that lead to them may be new or have new
// entries, but an existing one must keep its type, mode and owner.
func unexpectedRootChanges(before, after map[string]string, known ...string) []string {
	unexpected := []string{}
	identity := func(meta string) []string {
		fields := strings.Split(meta, "|") // mode, owner, size, mtime, type
		return []string{fields[0], fields[1], fields[4]}
	}
	add := func(path string) {
		prev, existed := before[path]
		now, exists := after[path]
		if !slices.ContainsFunc(known, func(k string) bool {
			if strings.HasPrefix(k, path+"/") {
				return exists && strings.HasSuffix(now, "|directory") && (!existed || slices.Equal(identity(prev), identity(now)))
			}
			return path == k || strings.HasPrefix(path, k+"/")
		}) {
			unexpected = append(unexpected, path)
		}
	}
	for path, meta := range after {
		if before[path] != meta {
			add(path)
		}
	}
	for path := range before {
		if _, ok := after[path]; !ok {
			add(path)
		}
	}
	sort.Strings(unexpected)
	return unexpected
}

func assertFile(path string, wantBytes []byte, wantMode os.FileMode, wantUID, wantGID uint32) {
	GinkgoHelper()
	got, err := os.ReadFile(path)
	Expect(err).NotTo(HaveOccurred(), "read %s", path)
	Expect(got).To(Equal(wantBytes), "unexpected content in %s", path)
	assertModeOwned(path, wantMode, wantUID, wantGID)
}

func assertModeOwned(path string, wantMode os.FileMode, wantUID, wantGID uint32) {
	GinkgoHelper()
	info, err := os.Lstat(path)
	Expect(err).NotTo(HaveOccurred(), "stat %s", path)
	Expect(info.Mode().Perm()).To(Equal(wantMode), "mode of %s", path)
	stat, ok := info.Sys().(*syscall.Stat_t)
	Expect(ok).To(BeTrue(), "expected Stat_t for %s", path)
	Expect(stat.Uid).To(Equal(wantUID), "uid of %s", path)
	Expect(stat.Gid).To(Equal(wantGID), "gid of %s", path)
}

func assertDirModeOwned(path string, wantMode os.FileMode, wantUID, wantGID uint32) {
	GinkgoHelper()
	info, err := os.Lstat(path)
	Expect(err).NotTo(HaveOccurred(), "stat %s", path)
	Expect(info.IsDir()).To(BeTrue(), "%s must be a directory", path)
	assertModeOwned(path, wantMode, wantUID, wantGID)
}

func nonEmptyLines(text string) []string {
	var lines []string
	for _, line := range strings.Split(text, "\n") {
		if trimmed := strings.TrimSpace(line); trimmed != "" {
			lines = append(lines, trimmed)
		}
	}
	return lines
}
