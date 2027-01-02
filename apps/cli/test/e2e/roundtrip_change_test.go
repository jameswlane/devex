//go:build e2e

package e2e_test

import (
	"encoding/json"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/jameswlane/devex/apps/cli/internal/testhelper"
)

const (
	changeOriginalBashrc = "# user bashrc\nexport CHANGE_ORIGINAL=1\n"
	changeLaterBashrc    = "# added after version 1\n"
	changeRelease        = "/usr/local/bin/git-lfs"
	changeReleaseVersion = "3.8.1"
)

var (
	// changePackages is the native package of each fixture app.
	changePackages = map[string]string{
		"change-stay": "tree",
		"change-drop": "dos2unix",
		"change-move": "git-lfs",
		"change-add":  "time",
	}
	changePins = map[string]string{"v1": "3.13.1", "v2": "3.12.0"}
)

// changeState is what is on the machine, apart from Apps, which is what devex
// status says is there.
type changeState struct {
	Apps       map[string]string   // app -> channel
	Packages   []string            // native packages of the fixture
	Release    string              // version of the git-lfs in /usr/local/bin
	Mise       bool                // mise is in the user's ~/.local/bin
	Shfmt      string              // version the user's shell runs
	Files      map[string][]string // file -> contents; the backups of a file share one key
	ShellLines []string            // DevEx block in ~/.bashrc, PATH entries as "PATH <dir>"
	Units      map[string]changeUnit
}

// changeUnit is a unit of the user's systemd. The containers have none, so a
// fake systemctl stands in for it.
type changeUnit struct {
	File    string // content of its file in ~/.config/systemd/user
	Enabled bool
	Active  bool
}

func (s changeState) clone() changeState {
	s.Apps = maps.Clone(s.Apps)
	s.Packages = slices.Clone(s.Packages)
	s.Files = maps.Clone(s.Files)
	for key, contents := range s.Files {
		s.Files[key] = slices.Clone(contents)
	}
	s.ShellLines = slices.Clone(s.ShellLines)
	s.Units = maps.Clone(s.Units)
	return s
}

func (s changeState) sorted() changeState {
	// append turns an empty slice into nil, so that both compare equal.
	s.Packages = append([]string(nil), s.Packages...)
	s.ShellLines = append([]string(nil), s.ShellLines...)
	slices.Sort(s.Packages)
	slices.Sort(s.ShellLines)
	for _, contents := range s.Files {
		slices.Sort(contents)
	}
	return s
}

var (
	changeBackupRe    = regexp.MustCompile(`\.\d{8}T[\d.]+\.devex-bak$`)
	changePathLineRe  = regexp.MustCompile(`^case ":\$PATH:" in \*":\$HOME/([^":]+):"\*\) ;; \*\) export PATH="\$HOME/([^":]+):\$PATH" ;; esac$`)
	changeMiseBlockRe = regexp.MustCompile(`(?s)\n# Mise configuration\nif command -v mise .*?\nfi\n`)

	changeInstallRe     = regexp.MustCompile(`^Would install (\S+) via channel (\S+) \(channels: .+\) \(scope: .+\)$`)
	changeConfigureRe   = regexp.MustCompile(`^Would configure (\S+) via channel config \(channels: config \(default\)\) \(installs no package\)$`)
	changeActivationRe  = regexp.MustCompile(`^Would append mise activation to (\S+)$`)
	changeCheckRe       = regexp.MustCompile(`^Would check https://(?:github\.com/jdx/mise/releases/latest/download/install\.sh|mise\.run) against signature https://github\.com/jdx/mise/releases/latest/download/install\.sh\.sig from key [0-9A-F]{40}$`)
	changeInstalledRe   = regexp.MustCompile(`^Already installed: (\S+)$`)
	changeSwitchRe      = regexp.MustCompile(`^Would switch (\S+) from channel (\S+) to (\S+) \(would uninstall (\S+) channel first, then install via (\S+)\)$`)
	changeUpdateRe      = regexp.MustCompile(`^Update (\S+) \(replacing DevEx's earlier copy\)$`)
	changeShellInitRe   = regexp.MustCompile(`^Post-install shell_init: add (.+) to (\S+)$`)
	changeAliasRe       = regexp.MustCompile(`^Post-install alias: add (alias .+) to (\S+)$`)
	changeAliasLineRe   = regexp.MustCompile(`^alias (change-\S+)='(.+)'$`)
	changePathRe        = regexp.MustCompile(`^Post-install PATH: add ~/(\S+) to (\S+)$`)
	changeRemoveLineRe  = regexp.MustCompile(`^Would remove from (\S+): (.+)$`)
	changeUninstallRe   = regexp.MustCompile(`^Would uninstall (\S+) via (\S+): .+$`)
	changeRemoveFileRe  = regexp.MustCompile(`^Would remove configuration: (\S+)$`)
	changeKeepFileRe    = regexp.MustCompile(`^Would keep configuration: (\S+): changed since DevEx copied it$`)
	changeKeepCopyRe    = regexp.MustCompile(`^Keep (\S+): changed since DevEx copied it$`)
	changeDroppedRe     = regexp.MustCompile(`(?m)^(\S+) is no longer in (\S+)\. It stays installed\. To uninstall it: devex uninstall --app (\S+)$`)
	changeOriginalRe    = regexp.MustCompile(`^The original is still at (\S+)$`)
	changeRestoreFileRe = regexp.MustCompile(`^Would restore configuration: (\S+) from (\S+)$`)
	changeUnitFileRe    = regexp.MustCompile(`^Post-install systemd_user: (install|update) (\S+) from (\S+)$`)
	changeUnitRe        = regexp.MustCompile(`^(?:Post-install systemd_user:|Would) (enable|disable|start|stop|restart) (change-\S+\.service)$`)
	changeUnitRemoveRe  = regexp.MustCompile(`^Would remove (\S+/change-\S+\.service)$`)
	changeUnitReloadRe  = regexp.MustCompile(`^(?:Post-install systemd_user:|Would) reload the unit files of the user's systemd$`)
	changeNoteRe        = regexp.MustCompile(`^(?:🔍 Checking for conflicts\.\.\.|Dependents were not checked: .+|Would clear installation records for .+|Package status, plugin-specific commands and privileges are unavailable .+)$`)
	changeUpgradeRe     = regexp.MustCompile(`^Plugin invocation: devex-plugin-package-manager-\S+ "upgrade"((?: "[^"]+")+)$`)
	changeRefusedRe     = regexp.MustCompile(`(?m)(\S+): manager "pacman" does not support safe upgrade through this CLI$`)
	changeBringBackRe   = regexp.MustCompile(`(?m)^To bring the (\S+) version back: devex (install change-move --channel (\S+))$`)
	changeUndoIDRe      = regexp.MustCompile(`(?m)^Undo the setup changes with: devex undo (setup-\S+)$`)
)

// changeShellLine writes a PATH line of the DevEx block as "PATH <dir>".
func changeShellLine(line string) string {
	if m := changePathLineRe.FindStringSubmatch(line); m != nil && m[1] == m[2] {
		return "PATH " + m[1]
	}
	return line
}

// changeFileKey names a file below ~/.config/change without the timestamp of a
// backup.
func changeFileKey(home, path string) string {
	GinkgoHelper()
	rel, err := filepath.Rel(filepath.Join(home, ".config/change"), path)
	Expect(err).NotTo(HaveOccurred())
	Expect(rel).NotTo(HavePrefix(".."), "%s is not one of the fixture's files", path)
	return changeBackupRe.ReplaceAllString(rel, ".devex-bak")
}

// readBelow reads a file that must be inside dir.
func readBelow(dir, name string) []byte {
	GinkgoHelper()
	root, err := os.OpenRoot(dir)
	Expect(err).NotTo(HaveOccurred())
	defer root.Close()
	data, err := root.ReadFile(name)
	Expect(err).NotTo(HaveOccurred())
	return data
}

func changeUnitDir(home string) string { return filepath.Join(home, ".config/systemd/user") }

// changeFixture returns DevEx's copy of a file, such as stay/edited.conf, in one
// version.
func changeFixture(version, key string) string {
	GinkgoHelper()
	return string(readBelow(fixturePath("roundtrip-change"), filepath.Join(version, strings.ReplaceAll(key, "/", "-"))))
}

// planned returns the state that a dry run promises when s is the state before
// the run. It fails on a line that it doesn't know.
func (s changeState) planned(home, version, dryRun string) changeState {
	GinkgoHelper()
	bashrc := filepath.Join(home, ".bashrc")
	next := s.clone()
	removePackage := func(app string) {
		next.Packages = slices.DeleteFunc(next.Packages, func(pkg string) bool { return pkg == changePackages[app] })
	}
	removeApp := func(app, channel string) {
		Expect(s.Apps).To(HaveKeyWithValue(app, channel), "the dry run removes %s from a channel that devex status doesn't report", app)
		delete(next.Apps, app)
		switch channel {
		case "config": // it has no package
		case "mise":
			next.Shfmt = ""
		case "curlpipe":
			next.Release = ""
		default:
			removePackage(app)
		}
	}
	for _, line := range nonEmptyLines(dryRun) {
		if m := changeInstallRe.FindStringSubmatch(line); m != nil {
			app, channel := m[1], m[2]
			next.Apps[app] = channel
			switch {
			case app == "mise":
				next.Mise = true
			case channel == "mise":
				next.Shfmt = changePins[version]
			case channel == "curlpipe":
				next.Release = changeReleaseVersion
			default:
				Expect(channel).To(Equal(nativeMethod()))
				removePackage(app)
				next.Packages = append(next.Packages, changePackages[app])
			}
		} else if changeCheckRe.MatchString(line) {
			Expect(s.Mise).To(BeFalse(), "the dry run checks mise's installer although mise is there")
			Expect(strings.Count(dryRun, line)).To(Equal(1), "the dry run repeats a line")
		} else if m := changeConfigureRe.FindStringSubmatch(line); m != nil {
			next.Apps[m[1]] = "config"
		} else if m := changeInstalledRe.FindStringSubmatch(line); m != nil {
			Expect(s.Apps).To(HaveKey(m[1]), "the dry run says %s is installed, devex status doesn't", m[1])
		} else if m := changeSwitchRe.FindStringSubmatch(line); m != nil {
			Expect([]string{m[2], m[3]}).To(Equal([]string{m[4], m[5]}), line)
			removeApp(m[1], m[2])
		} else if m := changeUninstallRe.FindStringSubmatch(line); m != nil {
			removeApp(m[1], m[2])
		} else if m := dryRunBackupRe.FindStringSubmatch(line); m != nil && m[1] == m[2] {
			key := changeFileKey(home, m[1])
			Expect(s.Files).To(HaveKey(key), "the dry run backs up a file that isn't there")
			next.Files[key+".devex-bak"] = append(next.Files[key+".devex-bak"], s.Files[key]...)
		} else if m := dryRunCopyRe.FindStringSubmatch(line); m != nil {
			source, destination, _ := strings.Cut(m[1], " -> ")
			key := changeFileKey(home, destination)
			Expect(source).To(Equal(filepath.Join("roundtrip-change", version, strings.ReplaceAll(key, "/", "-"))))
			next.Files[key] = []string{changeFixture(version, key)}
		} else if m := changeUpdateRe.FindStringSubmatch(line); m != nil {
			key := changeFileKey(home, m[1])
			next.Files[key] = []string{changeFixture(version, key)}
		} else if m := changeShellInitRe.FindStringSubmatch(line); m != nil && m[2] == bashrc {
			next.ShellLines = append(next.ShellLines, m[1])
		} else if m := changeAliasRe.FindStringSubmatch(line); m != nil && m[2] == bashrc {
			next.ShellLines = append(next.ShellLines, m[1])
		} else if m := changeActivationRe.FindStringSubmatch(line); m != nil && m[1] == bashrc {
			Expect(changeMiseBlockRe.Match(readBelow(home, ".bashrc"))).To(BeFalse(), "the dry run lists the mise activation that is already there")
		} else if m := changePathRe.FindStringSubmatch(line); m != nil && m[2] == bashrc {
			next.ShellLines = append(next.ShellLines, "PATH "+m[1])
		} else if entry, ok := strings.CutPrefix(line, "| "); ok && changePathLineRe.MatchString(entry) {
			Expect(next.ShellLines).To(ContainElement(changeShellLine(entry)), "the PATH command must match the previewed directory")
		} else if m := changeRemoveLineRe.FindStringSubmatch(line); m != nil && m[1] == bashrc {
			entry := changeShellLine(m[2])
			Expect(next.ShellLines).To(ContainElement(entry), "the dry run removes a line that isn't there")
			next.ShellLines = slices.DeleteFunc(next.ShellLines, func(have string) bool { return have == entry })
		} else if m := changeRemoveFileRe.FindStringSubmatch(line); m != nil {
			delete(next.Files, changeFileKey(home, m[1]))
		} else if m := changeRestoreFileRe.FindStringSubmatch(line); m != nil {
			data, err := os.ReadFile(m[2])
			Expect(err).NotTo(HaveOccurred(), "the dry run restores a backup that isn't there")
			key := changeFileKey(home, m[1])
			next.Files[key] = []string{string(data)}
			backups := next.Files[key+".devex-bak"]
			index := slices.Index(backups, string(data))
			Expect(index).To(BeNumerically(">=", 0))
			if backups = slices.Delete(backups, index, index+1); len(backups) == 0 {
				delete(next.Files, key+".devex-bak")
			} else {
				next.Files[key+".devex-bak"] = backups
			}
		} else if m := changeOriginalRe.FindStringSubmatch(line); m != nil {
			Expect(m[1]).To(BeARegularFile())
		} else if m := changeUnitFileRe.FindStringSubmatch(line); m != nil {
			name := filepath.Base(m[2])
			have, known := next.Units[name]
			Expect(m[2]).To(Equal(filepath.Join(changeUnitDir(home), name)))
			Expect(m[3]).To(HaveSuffix(filepath.Join("/roundtrip-change", version, name)))
			Expect(known).To(Equal(m[1] == "update"), line)
			have.File = changeFixture(version, name)
			next.Units[name] = have
		} else if m := changeUnitRe.FindStringSubmatch(line); m != nil {
			have, known := next.Units[m[2]]
			Expect(known).To(BeTrue(), "the dry run has a unit that isn't there: %s", line)
			switch m[1] {
			case "enable", "disable":
				Expect(have.Enabled).To(Equal(m[1] == "disable"), line)
				have.Enabled = !have.Enabled
			case "restart":
				Expect(have.Active).To(BeTrue(), line)
			default:
				Expect(have.Active).To(Equal(m[1] == "stop"), line)
				have.Active = !have.Active
			}
			next.Units[m[2]] = have
		} else if m := changeUnitRemoveRe.FindStringSubmatch(line); m != nil {
			Expect(next.Units[filepath.Base(m[1])]).To(Equal(changeUnit{File: s.Units[filepath.Base(m[1])].File}), "the dry run removes a unit that still runs")
			delete(next.Units, filepath.Base(m[1]))
		} else if changeUnitReloadRe.MatchString(line) {
			continue
		} else if m := changeKeepCopyRe.FindStringSubmatch(line); m != nil {
			Expect(s.Files).To(HaveKey(changeFileKey(home, m[1])), "the dry run keeps a file that isn't there")
		} else if m := changeDroppedRe.FindStringSubmatch(line); m != nil {
			Expect(s.Apps).To(HaveKey(m[1]), "the dry run says %s stays installed, devex status doesn't know it", m[1])
		} else if !changeKeepFileRe.MatchString(line) && !changeNoteRe.MatchString(line) && !dryRunOriginRe.MatchString(line) && !dryRunScopeRe.MatchString(line) {
			Fail(fmt.Sprintf("the dry run has a line that this test doesn't know: %q\n%s", line, dryRun))
		}
	}
	return next.sorted()
}

// changeUnits returns the units of apps as an install of version leaves them.
func changeUnits(version string, apps ...string) map[string]changeUnit {
	GinkgoHelper()
	units := map[string]changeUnit{}
	for _, app := range apps {
		name := "change-" + app + ".service"
		units[name] = changeUnit{File: changeFixture(version, name), Enabled: true, Active: true}
	}
	return units
}

type changeAppStatus struct {
	Name      string   `json:"name"`
	Installed bool     `json:"installed"`
	Channel   string   `json:"channel"`
	Status    string   `json:"status"`
	Issues    []string `json:"issues"`
}

var _ = Describe("Changed configuration round trip", func() {
	for _, command := range []string{"install", "setup"} {
		for _, useSudo := range []bool{false, true} {
			actor := "tester"
			if useSudo {
				actor = "sudo"
			}

			Describe(fmt.Sprintf("%s as %s", command, actor), Ordered, Label("destructive", "roundtrip"), func() {
				var (
					home, absBinary      string
					testerUID, testerGID uint32
					homeBefore           map[string]fileRecord
					rootBefore           map[string]string
					userBashrc           string
					userContents         []string // what the user wrote into edited.conf files
					undoIDs              []string
					systemctl            testhelper.Systemctl
					blockBeforeLastSetup []string
					current              changeState                // from the last readState
					lastStatus           map[string]changeAppStatus // likewise
				)

				run := func(args ...string) (string, string, error) {
					if !useSudo {
						return sandbox.runWithStderr(home, sandbox.binary, packageInstallTimeout, map[string]string{"SHELL": "/bin/bash"}, args...)
					}
					return sandbox.runWithStderr(home, "sudo", packageInstallTimeout, nil, append([]string{
						"DEVEX_NONINTERACTIVE=1",
						"DEVEX_PLUGIN_REGISTRY_URL=" + sandbox.registry,
						absBinary,
					}, args...)...)
				}
				succeed := func(args ...string) (stdout, combined string) {
					GinkgoHelper()
					stdout, stderr, err := run(args...)
					Expect(err).NotTo(HaveOccurred(), "devex %v failed:\nstdout:\n%s\nstderr:\n%s", args, stdout, stderr)
					return stdout, stdout + stderr
				}

				edited := func(app string) string {
					return filepath.Join(home, ".config/change", app, "edited.conf")
				}
				// writeAsUser gives the file a mode that DevEx's own copies don't have.
				writeAsUser := func(app, content string) {
					GinkgoHelper()
					Expect(os.MkdirAll(filepath.Dir(edited(app)), 0750)).To(Succeed())
					Expect(os.WriteFile(edited(app), []byte(content), 0640)).To(Succeed())
					Expect(os.Chmod(edited(app), 0640)).To(Succeed())
					userContents = append(userContents, content)
				}
				// useVersion writes a version's configuration, with each pair of
				// changes replaced.
				useVersion := func(version string, changes ...string) {
					GinkgoHelper()
					data := readBelow(fixturePath("roundtrip-change"), filepath.Join(version, "config.yaml"))
					for i := 0; i < len(changes); i += 2 {
						Expect(string(data)).To(ContainSubstring(changes[i]))
						data = []byte(strings.ReplaceAll(string(data), changes[i], changes[i+1]))
					}
					config := filepath.Join(sandbox.paths(home, nil).Config, "config.yaml")
					Expect(os.MkdirAll(filepath.Dir(config), 0750)).To(Succeed())
					Expect(os.WriteFile(config, data, 0600)).To(Succeed())
				}

				status := func() map[string]changeAppStatus {
					GinkgoHelper()
					stdout, _ := succeed("status", "--all", "--format", "json")
					location := jsonStart.FindStringIndex(stdout)
					Expect(location).NotTo(BeNil(), "status must print JSON:\n%s", stdout)
					var apps []changeAppStatus
					Expect(json.Unmarshal([]byte(stdout[location[0]:]), &apps)).To(Succeed(), "decode status JSON:\n%s", stdout)
					byName := map[string]changeAppStatus{}
					for _, app := range apps {
						byName[app.Name] = app
					}
					return byName
				}

				readState := func() changeState {
					GinkgoHelper()
					state := changeState{Apps: map[string]string{}, Files: map[string][]string{}, Units: map[string]changeUnit{}}
					lastStatus = status()
					for name, app := range lastStatus {
						state.Apps[name] = app.Channel
						if name == "mise" {
							continue // a plugin step, which status can't check
						}
						Expect(app.Installed).To(BeTrue(), "%+v", app)
						Expect(app.Status).To(Equal("healthy"), "%+v", app)
					}

					installed := packageNameSet(installedPackages(home))
					for _, pkg := range changePackages {
						if _, ok := installed[pkg]; ok {
							state.Packages = append(state.Packages, pkg)
						}
					}
					if _, err := os.Lstat(changeRelease); err == nil {
						output, err := sandbox.run(home, changeRelease, 30*time.Second, nil, "version")
						Expect(err).NotTo(HaveOccurred(), "%s doesn't run:\n%s", changeRelease, output)
						state.Release, _, _ = strings.Cut(strings.TrimPrefix(output, "git-lfs/"), " ")
					}
					if _, err := os.Lstat(filepath.Join(home, ".local/bin/mise")); err == nil {
						state.Mise = true
					}

					files := filepath.Join(home, ".config/change")
					Expect(filepath.WalkDir(files, func(path string, d fs.DirEntry, err error) error {
						if err != nil || d.IsDir() {
							return err
						}
						data, err := os.ReadFile(path)
						if err != nil {
							return err
						}
						key := changeFileKey(home, path)
						state.Files[key] = append(state.Files[key], string(data))
						if strings.HasSuffix(key, ".devex-bak") {
							assertModeOwned(path, 0640, testerUID, testerGID)
						}
						return nil
					})).To(Succeed())

					units, err := os.ReadDir(changeUnitDir(home))
					if !os.IsNotExist(err) {
						Expect(err).NotTo(HaveOccurred())
					}
					for _, file := range units {
						name := file.Name()
						running := strings.Fields(systemctl.State(name))
						state.Units[name] = changeUnit{
							File:    string(readBelow(changeUnitDir(home), name)),
							Enabled: slices.Contains(running, "enabled"),
							Active:  slices.Contains(running, "active"),
						}
						assertModeOwned(filepath.Join(changeUnitDir(home), name), 0644, testerUID, testerGID)
					}

					data := readBelow(home, ".bashrc")
					outside, entries := splitDevexBlock(string(data))
					Expect(changeMiseBlockRe.ReplaceAllString(outside, "")).To(Equal(userBashrc), "the user's own lines in .bashrc changed:\n%s", data)
					var wantShell []string
					values := map[string]string{}
					for _, entry := range entries {
						line := changeShellLine(entry)
						state.ShellLines = append(state.ShellLines, line)
						if dir, ok := strings.CutPrefix(line, "PATH "); ok {
							wantShell = append(wantShell, "path="+filepath.Join(home, dir))
						} else if m := changeAliasLineRe.FindStringSubmatch(line); m != nil {
							values["alias "+m[1]] = strings.ReplaceAll(m[2], `'\''`, "'")
						} else if name, value, ok := strings.Cut(strings.TrimPrefix(line, "export "), "="); ok {
							values[name] = value
						}
					}
					for name, value := range values {
						wantShell = append(wantShell, name+"="+value)
					}

					// What a new terminal of the user has.
					stdout, stderr, err := sandbox.runWithStderr(home, "bash", time.Minute, map[string]string{"HISTFILE": "/dev/null"}, "-ic",
						`command -v shfmt >/dev/null && printf 'shfmt=%s\n' "$(shfmt --version)"
						for name in "${!DEVEX_CHANGE_@}"; do printf '%s=%s\n' "$name" "${!name}"; done
						for name in "${!BASH_ALIASES[@]}"; do case $name in change-*) printf 'alias %s=%s\n' "$name" "${BASH_ALIASES[$name]}";; esac; done
						IFS=:; for dir in $PATH; do case $dir in */.local/share/change/*) printf 'path=%s\n' "$dir";; esac; done`)
					Expect(err).NotTo(HaveOccurred(), "interactive bash failed:\nstdout:\n%s\nstderr:\n%s", stdout, stderr)
					var gotShell []string
					for _, line := range nonEmptyLines(stdout) {
						if version, ok := strings.CutPrefix(line, "shfmt="); ok {
							state.Shfmt = strings.TrimPrefix(version, "v")
							continue
						}
						gotShell = append(gotShell, line)
					}
					Expect(gotShell).To(ConsistOf(wantShell), "a new shell must have what the DevEx block sets")
					current = state.sorted()
					return current.clone()
				}

				assertUserContents := func(state changeState) {
					GinkgoHelper()
					var have []string
					for _, contents := range state.Files {
						have = append(have, contents...)
					}
					for _, content := range userContents {
						Expect(have).To(ContainElement(content), "the user's content is neither in place nor in a backup")
					}
				}
				// assertDropped checks that the output names change-drop, and no
				// other application, as gone from the configuration.
				assertDropped := func(output string) {
					GinkgoHelper()
					config := filepath.Join(sandbox.paths(home, nil).Config, "config.yaml")
					var named [][]string
					for _, m := range changeDroppedRe.FindAllStringSubmatch(output, -1) {
						named = append(named, m[1:])
					}
					Expect(named).To(Equal([][]string{{"change-drop", config, "change-drop"}}), "%s", output)
				}
				assertOwnership := func() {
					GinkgoHelper()
					if !useSudo {
						return
					}
					for rel, record := range snapshotHomeAll(home) {
						if homeBefore[rel] != record {
							Expect([]uint32{record.UID, record.GID}).To(Equal([]uint32{testerUID, testerGID}), "owner of %s", rel)
						}
					}
					Expect(unexpectedRootChanges(rootBefore, snapshotRoot(home))).To(BeEmpty(), "paths changed in /root")
				}

				// releaseSum is empty while the release isn't installed.
				releaseSum := func() string {
					if _, err := os.Lstat(changeRelease); os.IsNotExist(err) {
						return ""
					}
					return checksum(changeRelease)
				}

				// changedFiles leaves out mise's own cache, which any query of mise can
				// clean up.
				changedFiles := func(before, after map[string]fileRecord) []string {
					return slices.DeleteFunc(diffChangedPaths(before, after), func(path string) bool {
						return path == ".cache/mise" || strings.HasPrefix(path, ".cache/mise/")
					})
				}

				// preview runs a dry run and checks that it changes nothing since the
				// last readState.
				preview := func(args ...string) (stdout, stderr string, err error) {
					GinkgoHelper()
					cache := sandbox.paths(home, nil).Cache
					packages, files, release := installedPackages(home), snapshotHomeExcept(home, cache), releaseSum()
					var root map[string]string
					if useSudo {
						root = snapshotRoot(home)
					}
					systemctl.Calls()
					stdout, stderr, err = run(append(args, "--dry-run")...)
					Expect(systemctl.Calls()).To(BeEmpty(), "the dry run changed systemd user units")
					Expect(installedPackages(home)).To(Equal(packages), "the dry run changed packages")
					Expect(releaseSum()).To(Equal(release), "the dry run changed %s", changeRelease)
					Expect(changedFiles(files, snapshotHomeExcept(home, cache))).To(BeEmpty(), "the dry run changed files")
					if useSudo {
						Expect(unexpectedRootChanges(root, snapshotRoot(home))).To(BeEmpty(), "the dry run changed /root")
					}
					return stdout, stderr, err
				}

				// followPlan runs the command for real and checks the machine and
				// devex status against its dry run.
				followPlan := func(version string, args ...string) (combined string, before, after changeState) {
					GinkgoHelper()
					before = current.clone()
					plan, stderr, err := preview(args...)
					Expect(err).NotTo(HaveOccurred(), "the dry run of devex %v failed:\n%s%s", args, plan, stderr)
					want := before.planned(home, version, plan)
					packages := installedPackages(home)
					_, combined = succeed(args...)
					after = readState()

					Expect(after).To(Equal(want), "the machine or devex status differs from the dry run:\n%s", plan)

					now := installedPackages(home)
					wantAdded, wantRemoved := []string{}, []string{}
					for _, pkg := range want.Packages {
						if !slices.Contains(before.Packages, pkg) {
							wantAdded = append(wantAdded, pkg)
						}
					}
					for _, pkg := range before.Packages {
						if !slices.Contains(want.Packages, pkg) {
							wantRemoved = append(wantRemoved, pkg)
						}
					}
					Expect(addedPackageNames(packages, now)).To(ConsistOf(wantAdded), "packages added")
					Expect(addedPackageNames(now, packages)).To(ConsistOf(wantRemoved), "packages removed")
					assertUserContents(after)
					assertOwnership()
					return combined, before, after
				}

				BeforeAll(func() {
					if os.Getenv("DEVEX_E2E_DESTRUCTIVE") != "1" {
						Skip("requires DEVEX_E2E_DESTRUCTIVE=1 in a disposable sandbox")
					}
					var err error
					absBinary, err = exec.LookPath(sandbox.binary)
					Expect(err).NotTo(HaveOccurred(), "resolve devex binary path")
					testerUID, testerGID = uint32(os.Getuid()), uint32(os.Getgid())

					systemctl = testhelper.FakeSystemctl(GinkgoT())
					if useSudo {
						// sudo sets a PATH of its own, so the fake goes into its first folder.
						output, err := sandbox.run(sandbox.work, "sudo", time.Minute, nil, "sh", "-c",
							`link=${PATH%%:*}/systemctl; [ ! -e "$link" ] && ln -s "$1" "$link" && printf %s "$link"`, "sh", systemctl.Path("bin/systemctl"))
						Expect(err).NotTo(HaveOccurred(), "%s", output)
						DeferCleanup(func() {
							output, err := sandbox.run(sandbox.work, "sudo", time.Minute, nil, "rm", "-f", "--", output)
							Expect(err).NotTo(HaveOccurred(), "%s", output)
						})
					}

					// Relative config_files sources resolve from the CLI's working directory.
					staged := filepath.Join(sandbox.work, "roundtrip-change")
					Expect(os.RemoveAll(staged)).To(Succeed())
					Expect(os.CopyFS(staged, os.DirFS(fixturePath("roundtrip-change")))).To(Succeed())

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
						savedRoot := filepath.Join(sandbox.work, "saved-root")
						asRoot := func(args ...string) {
							output, err := sandbox.run(sandbox.work, "sudo", time.Minute, nil, args...)
							Expect(err).NotTo(HaveOccurred(), "%v:\n%s", args, output)
						}
						asRoot("cp", "-a", "/root", savedRoot)
						DeferCleanup(func() {
							cleanupRootAdditions(home, rootBefore)
							asRoot("cp", "-a", savedRoot+"/.", "/root/")
							asRoot("rm", "-rf", savedRoot)
						})
					} else {
						home = sandbox.isolatedHome()
					}

					installed := packageNameSet(installedPackages(home))
					for _, pkg := range changePackages {
						Expect(installed).NotTo(HaveKey(pkg), "the fixture's packages must not be pre-installed")
					}
					Expect(changeRelease).NotTo(BeAnExistingFile())
					DeferCleanup(func() {
						cleanupRoundtripPackages(home, slices.Collect(maps.Values(changePackages))...)
						output, err := sandbox.run(home, "sudo", time.Minute, nil, "rm", "-f", "--", changeRelease)
						Expect(err).NotTo(HaveOccurred(), "%s", output)
					})

					userBashrc = changeOriginalBashrc
					Expect(os.WriteFile(filepath.Join(home, ".bashrc"), []byte(userBashrc), 0640)).To(Succeed())
					for _, app := range []string{"stay", "move", "pin", "conf"} {
						writeAsUser(app, app+" original\n")
					}
					useVersion("v1")
					homeBefore = snapshotHomeAll(home)
				})

				It("1. installs version 1 as its dry run says", func() {
					Expect(readState().Apps).To(BeEmpty())
					combined, _, after := followPlan("v1", command, "--non-interactive")
					Expect(after.Apps).To(Equal(map[string]string{
						"change-stay": nativeMethod(), "change-drop": nativeMethod(), "change-move": nativeMethod(),
						"change-pin": "mise", "mise": "curlpipe", "change-conf": "config",
					}))
					Expect(combined).To(ContainSubstring("installed 6 of 6 applications"))
					Expect(after.Packages).To(Equal([]string{"dos2unix", "git-lfs", "tree"}))
					for _, app := range []string{"stay", "drop", "move", "pin", "conf"} {
						for _, file := range []string{"settings.conf", "edited.conf"} {
							key := app + "/" + file
							Expect(after.Files).To(HaveKeyWithValue(key, []string{changeFixture("v1", key)}))
						}
						Expect(after.ShellLines).To(ContainElements("export DEVEX_CHANGE_"+strings.ToUpper(app)+"=v1", "PATH .local/share/change/"+app+"-v1"))
					}
					Expect(after.ShellLines).To(ContainElements(`alias change-Dir='cd ..'`, `alias change-say='echo '\''it is'\'' "stay v1"'`, `alias change-conf='echo conf v1'`))
					Expect(after.Units).To(Equal(changeUnits("v1", "stay", "drop", "move", "pin", "conf")))
					if command == "setup" {
						undoIDs = append(undoIDs, changeUndoIDRe.FindStringSubmatch(combined)[1])
					}
				})

				It("2. reports the changed channel in devex status after the user's edits and the new configuration", func() {
					before := current.clone()
					for _, app := range []string{"stay", "drop", "move", "pin"} {
						writeAsUser(app, app+" edited by the user\n")
						before.Files[app+"/edited.conf"] = []string{app + " edited by the user\n"}
					}
					root, err := os.OpenRoot(home)
					Expect(err).NotTo(HaveOccurred())
					defer root.Close()
					bashrc, err := root.OpenFile(".bashrc", os.O_APPEND|os.O_WRONLY, 0)
					Expect(err).NotTo(HaveOccurred())
					_, err = bashrc.WriteString(changeLaterBashrc)
					Expect(err).NotTo(HaveOccurred())
					Expect(bashrc.Close()).To(Succeed())
					userBashrc += changeLaterBashrc
					useVersion("v2")

					Expect(readState()).To(Equal(before))
					for name, app := range lastStatus {
						switch name {
						case "mise":
						case "change-move":
							Expect(app.Issues).To(ContainElement(fmt.Sprintf(`Installed through channel %q, but your channels config now chooses "curlpipe"; to switch, run 'devex uninstall --app "change-move"', then 'devex install "change-move"'`, nativeMethod())))
						default:
							Expect(app.Issues).To(BeEmpty(), "%s", name)
						}
					}
				})

				if command == "setup" {
					It("3. refuses to switch the channel and changes nothing until the app is uninstalled", func() {
						refusal := fmt.Sprintf(`change-move is installed through channel %q; run 'devex uninstall --app "change-move"' first, then install it with --channel curlpipe`, nativeMethod())
						before := current.clone()
						for _, args := range [][]string{{command, "--non-interactive", "--dry-run"}, {command, "--non-interactive"}} {
							packages, files := installedPackages(home), snapshotHomeOutsideDevex(home)
							stdout, stderr, err := run(args...)
							Expect(err).To(HaveOccurred(), "devex %v must refuse:\n%s%s", args, stdout, stderr)
							Expect(stdout + stderr).To(ContainSubstring(refusal))
							Expect(installedPackages(home)).To(Equal(packages))
							Expect(changedFiles(files, snapshotHomeOutsideDevex(home))).To(BeEmpty())
						}
						Expect(readState()).To(Equal(before))
						assertOwnership()

						_, _, after := followPlan("v2", "uninstall", "--app", "change-move", "--force")
						Expect(after.Apps).NotTo(HaveKey("change-move"))
						Expect(after.Files).To(HaveKeyWithValue("move/edited.conf", []string{"move edited by the user\n"}))
						Expect(after.Files).NotTo(HaveKey("move/settings.conf"))
						Expect(after.Units).NotTo(HaveKey("change-move.service"))
						blockBeforeLastSetup = after.ShellLines
					})
				}

				if command == "install" {
					It("3a. keeps the installed channel when the new one can't be installed", func() {
						useVersion("v2", "destination: /usr/local/bin", "destination: ~/.local/bin")
						before := current.clone()
						packages, files := installedPackages(home), snapshotHomeOutsideDevex(home)
						reason := fmt.Sprintf("change-move on channel %s: channel curlpipe can't be installed here: ", nativeMethod())

						stdout, stderr, _ := preview("install", "change-move", "--non-interactive")
						Expect(stdout + stderr).To(ContainSubstring("Would keep " + reason))
						Expect(stdout + stderr).NotTo(MatchRegexp(`Would (switch|install) change-move`))

						stdout, stderr, err := run("install", "change-move", "--non-interactive")
						Expect(err).To(HaveOccurred(), "%s%s", stdout, stderr)
						Expect(stdout + stderr).To(ContainSubstring("kept " + reason))
						Expect(installedPackages(home)).To(Equal(packages))
						Expect(changedFiles(files, snapshotHomeOutsideDevex(home))).To(BeEmpty())
						Expect(readState()).To(Equal(before))
						assertOwnership()
					})

					It("3b. names the command that brings the old channel back when the new install fails", func() {
						sum := regexp.MustCompile(`sha256: (\w{64})`).FindSubmatch(readBelow(fixturePath("roundtrip-change"), "v1/config.yaml"))
						useVersion("v1", string(sum[1]), strings.Repeat("b", 64), "applications:\n", "channels: {change-move: curlpipe}\napplications:\n")
						before := current.clone()

						stdout, stderr, err := run("install", "change-move", "--non-interactive")
						Expect(err).To(HaveOccurred(), "%s%s", stdout, stderr)
						Expect(stdout + stderr).To(ContainSubstring(fmt.Sprintf("change-move isn't installed now: its %s version was removed, and installing it through curlpipe didn't finish.", nativeMethod())))
						lost := readState()
						Expect(lost.Apps).NotTo(HaveKey("change-move"))
						Expect(lost.Packages).NotTo(ContainElement("git-lfs"))
						Expect(lost.Release).To(BeEmpty())
						Expect(lost.Units["change-move.service"].Active).To(BeFalse(), "the unit of a program that is gone runs")
						assertUserContents(lost)

						back := changeBringBackRe.FindStringSubmatch(stdout + stderr)
						Expect(back).NotTo(BeNil(), "the run must name the command:\n%s%s", stdout, stderr)
						Expect([]string{back[1], back[3]}).To(Equal([]string{nativeMethod(), nativeMethod()}))
						succeed(append(strings.Fields(back[2]), "--non-interactive")...)
						after := readState()
						Expect(after.Apps).To(Equal(before.Apps))
						Expect(after.Packages).To(Equal(before.Packages))
						Expect(after.Release).To(BeEmpty())
						Expect(after.ShellLines).To(Equal(before.ShellLines))
						Expect(after.Units).To(Equal(before.Units))
						assertUserContents(after)
						assertOwnership()
						useVersion("v2")
					})
				}

				It("4. changes the machine to version 2 as its dry run says", func() {
					plan, _, _ := preview(command, "--non-interactive")
					assertDropped(plan)
					combined, before, after := followPlan("v2", command, "--non-interactive")

					// change-drop left the configuration, so it stays as it was.
					assertDropped(combined)
					Expect(after.Apps).To(HaveKeyWithValue("change-drop", nativeMethod()))
					Expect(after.Packages).To(ContainElement("dos2unix"))
					for _, file := range []string{"drop/settings.conf", "drop/edited.conf", "drop/edited.conf.devex-bak"} {
						Expect(after.Files[file]).To(Equal(before.Files[file]), file)
					}
					Expect(after.ShellLines).To(ContainElements("export DEVEX_CHANGE_DROP=v1", "PATH .local/share/change/drop-v1"))
					Expect(after.Apps).To(HaveKeyWithValue("change-add", nativeMethod()))
					Expect(after.Packages).To(ContainElement("time"))
					Expect(after.Apps).To(HaveKeyWithValue("change-move", "curlpipe"))
					Expect(after.Packages).NotTo(ContainElement("git-lfs"))
					Expect(after.Release).To(Equal(changeReleaseVersion))
					units := changeUnits("v2", "stay", "move", "add", "conf")
					maps.Copy(units, changeUnits("v1", "drop"))
					Expect(after.Units).To(Equal(units))
					// change-stay stays installed, so only its files and lines change.
					Expect(after.Apps).To(HaveKeyWithValue("change-stay", nativeMethod()))
					Expect(after.Packages).To(ContainElement("tree"))
					Expect(after.Files).To(HaveKeyWithValue("stay/settings.conf", []string{changeFixture("v2", "stay/settings.conf")}))
					Expect(after.Files).To(HaveKeyWithValue("stay/edited.conf", []string{"stay edited by the user\n"}))
					Expect(after.Files).To(HaveKeyWithValue("stay/edited.conf.devex-bak", []string{"stay original\n"}))
					Expect(combined).To(ContainSubstring("Keep " + edited("stay") + ": changed since DevEx copied it"))
					Expect(combined).To(ContainSubstring("updated change-stay (already installed)"))
					// change-conf has no package, so the run updates what it placed.
					Expect(after.Apps).To(HaveKeyWithValue("change-conf", "config"))
					Expect(after.Files).To(HaveKeyWithValue("conf/edited.conf.devex-bak", []string{"conf original\n"}))
					Expect(combined).To(ContainSubstring("updated change-conf (already installed)"))
					Expect(after.ShellLines).NotTo(ContainElement("alias change-conf='echo conf v1'"))
					for _, app := range []string{"stay", "move", "pin", "conf"} {
						Expect(after.ShellLines).NotTo(ContainElement("export DEVEX_CHANGE_" + strings.ToUpper(app) + "=v1"))
						Expect(after.ShellLines).NotTo(ContainElement("PATH .local/share/change/" + app + "-v1"))
					}
					Expect(after.ShellLines).To(ContainElements(`alias change-Dir='cd ..'`, `alias change-say='echo '\''it is'\'' "stay v2"'`, `alias change-conf='echo conf v2'`))
					Expect(after.ShellLines).NotTo(ContainElement(ContainSubstring("stay v1")))
					Expect(after.Apps).To(HaveKeyWithValue("change-pin", "mise"))
					Expect(after.Mise).To(BeTrue(), "mise must be in ~/.local/bin")
					Expect(after.Shfmt).To(Equal(changePins["v2"]))
					for _, app := range []string{"move", "pin", "add", "conf"} {
						for _, file := range []string{"settings.conf", "edited.conf"} {
							if key := app + "/" + file; key != "add/edited.conf" {
								Expect(after.Files).To(HaveKeyWithValue(key, []string{changeFixture("v2", key)}))
							}
						}
					}
					for _, app := range []string{"stay", "move", "pin", "add", "conf"} {
						Expect(after.ShellLines).To(ContainElements("export DEVEX_CHANGE_"+strings.ToUpper(app)+"=v2", "PATH .local/share/change/"+app+"-v2"))
					}
					for _, app := range []string{"move", "pin"} {
						Expect(after.Files[app+"/edited.conf.devex-bak"]).To(ConsistOf(app+" original\n", app+" edited by the user\n"))
					}
					for name, app := range lastStatus {
						if name != "mise" {
							Expect(app.Issues).To(BeEmpty(), "%s", name)
						}
					}
					if command == "setup" {
						undoIDs = append(undoIDs, changeUndoIDRe.FindStringSubmatch(combined)[1])
					}
				})

				It("5. changes nothing when version 2 runs again", func() {
					before := current.clone()
					packages, files, release := installedPackages(home), snapshotHomeForRepeat(home), releaseSum()
					systemctl.Calls()
					_, combined := succeed(command, "--non-interactive")
					Expect(systemctl.Calls()).To(BeEmpty(), "the units were changed")
					Expect(installedPackages(home)).To(Equal(packages))
					Expect(releaseSum()).To(Equal(release))
					changed := changedFiles(files, snapshotHomeForRepeat(home))
					Expect(changed).To(BeEmpty(), "files changed")
					for _, app := range []string{"change-stay", "change-move", "change-pin", "change-add", "change-conf"} {
						Expect(combined).To(ContainSubstring("skipped " + app + " (already installed)"))
					}
					Expect(combined).To(ContainSubstring("installed 0 of 5 applications"))
					assertDropped(combined)
					Expect(combined).To(ContainSubstring("Keep " + edited("stay") + ": changed since DevEx copied it"))
					Expect(readState()).To(Equal(before))
					assertOwnership()
				})

				It("6. upgrades only what the dry run lists and keeps the pinned versions", func() {
					before := current.clone()
					stdout, stderr, planErr := preview("upgrade", "--non-interactive")
					plan := stdout + stderr
					var listed []string
					for _, line := range nonEmptyLines(plan) {
						if m := changeUpgradeRe.FindStringSubmatch(line); m != nil {
							for _, arg := range strings.Fields(m[1]) {
								listed = append(listed, strings.Trim(arg, `"`))
							}
						}
					}
					Expect(listed).To(ContainElements("change-move", "change-pin"))
					Expect(listed).NotTo(ContainElement("change-conf"))
					Expect(plan).To(ContainSubstring("change-conf installs no package"))

					packages := installedPackages(home)
					stdout, stderr, err := run("upgrade", "--non-interactive")
					if nativeMethod() == "pacman" {
						// DevEx refuses pacman's apps, and the docs don't say so. The dry
						// run must refuse the same ones.
						refused := func(output string) []string {
							var apps []string
							for _, m := range changeRefusedRe.FindAllStringSubmatch(output, -1) {
								apps = append(apps, m[1])
							}
							slices.Sort(apps)
							return slices.Compact(apps)
						}
						Expect(refused(stdout + stderr)).To(Equal(refused(plan)))
						Expect(err != nil).To(Equal(planErr != nil), "the exit codes of the dry run and the real run differ")
						if err != nil {
							Expect(refused(plan)).NotTo(BeEmpty(), "upgrade failed:\n%s%s", stdout, stderr)
						}
					} else {
						Expect(planErr).NotTo(HaveOccurred(), "the dry run failed:\n%s", plan)
						Expect(err).NotTo(HaveOccurred(), "upgrade failed:\n%s%s", stdout, stderr)
						Expect(listed).To(ContainElements("tree", "time"))
					}
					for _, pkg := range addedPackageNames(packages, installedPackages(home)) {
						Expect(listed).To(ContainElement(pkg), "the dry run doesn't list the upgrade of %s", pkg)
					}
					after := readState()
					Expect(after).To(Equal(before))
					assertUserContents(after)
					assertOwnership()
				})

				It("7. uninstalls every app and keeps or restores the user's files", func() {
					// mise has no uninstall command in the catalog, so it stays.
					_, before, after := followPlan("v2", "uninstall", "--apps",
						"change-stay,change-drop,change-move,change-pin,change-add,change-conf", "--force")
					Expect(slices.Collect(maps.Keys(after.Apps))).To(ConsistOf("mise"))
					Expect(after.Packages).To(BeEmpty())
					Expect(after.Release).To(BeEmpty())
					Expect(after.Shfmt).To(BeEmpty())
					Expect(after.Units).To(BeEmpty())
					for _, app := range []string{"stay", "drop", "move", "pin", "add", "conf"} {
						Expect(systemctl.State("change-" + app + ".service")).To(BeEmpty())
					}

					for key, contents := range before.Files {
						if strings.HasSuffix(key, ".devex-bak") {
							continue
						}
						if slices.Contains(userContents, contents[0]) {
							Expect(after.Files).To(HaveKeyWithValue(key, contents), "uninstall must keep a file the user changed")
						} else if backups := before.Files[key+".devex-bak"]; len(backups) == 0 {
							Expect(after.Files).NotTo(HaveKey(key), "uninstall must remove DevEx's copy")
						} else {
							Expect(after.Files).To(HaveKey(key), "uninstall must put a backup back")
							Expect(backups).To(ContainElement(after.Files[key][0]))
							assertModeOwned(filepath.Join(home, ".config/change", key), 0640, testerUID, testerGID)
						}
					}
					Expect(after.Files).To(HaveKeyWithValue("conf/edited.conf", []string{"conf original\n"}), "uninstall must put the user's own file back")
					Expect(after.ShellLines).To(BeEmpty(), "startup lines left: %s", strings.Join(after.ShellLines, ", "))
				})

				if command == "setup" {
					It("8. undo restores the DevEx block from before each setup run", func() {
						Expect(undoIDs).To(HaveLen(2))
						want := current.clone()
						for _, step := range []struct {
							id    string
							block []string
						}{{undoIDs[1], blockBeforeLastSetup}, {undoIDs[0], nil}} {
							succeed("undo", step.id, "--force")
							want.ShellLines = step.block
							want = want.sorted()
							after := readState()
							Expect(after).To(Equal(want), "undo %s", step.id)
							assertUserContents(after)
							assertOwnership()
						}
					})
				} else {
					It("8. undo loses nothing the user wrote", func() {
						// The docs don't say what undo does after a plain install.
						before := current.clone()
						stdout, stderr, _ := run("undo", "--force")
						after := readState()
						if strings.Contains(stdout+stderr, "No operations available to undo") {
							Expect(after).To(Equal(before))
						}
						assertUserContents(after)
						assertOwnership()
					})
				}
			})
		}
	}
})
