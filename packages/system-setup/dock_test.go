package main

import (
	"context"
	"errors"
	"io"
	"os"
	"os/user"
	"path/filepath"
	"time"

	sdk "github.com/jameswlane/devex/packages/plugin-sdk"
	"github.com/jameswlane/devex/packages/plugin-sdk/sdktest"
	"github.com/jameswlane/devex/packages/plugin-sdk/sdktest/testhost"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"howett.net/plist"
)

func dockTile(location string) map[string]any {
	return map[string]any{
		"tile-type": "file-tile",
		"tile-data": map[string]any{
			"file-data":  map[string]any{"_CFURLString": location, "_CFURLStringType": 15},
			"file-label": filepath.Base(location),
			"book":       []byte{1, 2, 3},
		},
	}
}

func dockPaths(items []any) []string {
	out := make([]string, 0, len(items))
	for _, item := range items {
		out = append(out, dockItemLabel(item))
	}
	return out
}

var _ = Describe("macOS Dock management", func() {
	var (
		plugin      *SystemSetupPlugin
		adapter     *recordingPrivilegeAdapter
		imported    [][]byte
		home        string
		current     map[string]any
		live        []byte
		dockReverts int
		lateReverts int
		killErr     error
		exports     int
		existing    map[string]bool
		pathErrors  map[string]error
		oldAdapter  sdk.PrivilegeAdapter
		oldResolver func() sdk.PrivilegeResolver
	)

	writeConfig := func(path, content string) {
		Expect(os.MkdirAll(filepath.Dir(path), 0o755)).To(Succeed())
		Expect(os.WriteFile(path, []byte(content), 0o644)).To(Succeed())
	}
	userConfig := func() string {
		return filepath.Join(home, ".config", "devex", "config", "system", "macos", "config.yaml")
	}
	defaultConfig := func() string {
		return filepath.Join(home, ".local", "share", "devex", "config", "system", "macos", "config.yaml")
	}
	lastImport := func() map[string]any {
		Expect(imported).NotTo(BeEmpty())
		var domain map[string]any
		_, err := plist.Unmarshal(imported[len(imported)-1], &domain)
		Expect(err).NotTo(HaveOccurred())
		return domain
	}

	BeforeEach(func() {
		home = GinkgoT().TempDir()
		for _, key := range []string{"XDG_CONFIG_HOME", "XDG_DATA_HOME", "XDG_STATE_HOME", "XDG_CACHE_HOME", "DEVEX_CONFIG_DIR", "DEVEX_DATA_DIR", "DEVEX_STATE_DIR", "DEVEX_CACHE_DIR", "DEVEX_DRY_RUN"} {
			GinkgoT().Setenv(key, "")
		}
		current = map[string]any{
			"autohide": true,
			"persistent-apps": []any{
				dockTile("file:///System/Applications/Music.app/"),
				dockTile("file:///Applications/Safari.app/"),
				map[string]any{"tile-type": "spacer-tile", "tile-data": map[string]any{}},
				dockTile("file:///System/Applications/Mail.app/"),
			},
			"persistent-others": []any{dockTile("file:///Users/alice/Downloads/")},
		}
		existing = map[string]bool{"/Applications/Safari.app": true, "/System/Applications/Mail.app": true, "/System/Applications/Music.app": true, "/Applications/Ghostty.app": true, "/Applications/Visual Studio Code.app": true, filepath.Join(home, "Projects"): true}
		pathErrors = map[string]error{}
		imported = nil

		plugin = NewSystemSetupPlugin()
		plugin.goos = "darwin"
		plugin.pathExists = func(path string) (bool, error) {
			if err := pathErrors[path]; err != nil {
				return false, err
			}
			return existing[path], nil
		}
		plugin.commandOutput = func(_ context.Context, name string, args ...string) ([]byte, error) {
			Expect(name).To(Equal("defaults"))
			Expect(args).To(Equal([]string{"export", "com.apple.dock", "-"}))
			// A late revert: the Dock saves its old items after the first check.
			if exports++; lateReverts > 0 && exports == 2 {
				live = nil
				lateReverts--
			}
			if live != nil {
				return live, nil
			}
			return plist.MarshalIndent(current, plist.XMLFormat, "\t")
		}
		plugin.dockSettle = time.Nanosecond
		live, dockReverts, lateReverts, exports, killErr = nil, 0, 0, 0, nil
		adapter = &recordingPrivilegeAdapter{}
		oldAdapter = sdk.DefaultPrivilegeAdapter
		oldResolver = sdk.NewPrivilegeResolver
		sdk.DefaultPrivilegeAdapter = &importCapturingAdapter{inner: adapter, imported: &imported, killErr: &killErr, onRestart: func() {
			// The restarted Dock keeps the import unless a revert is queued.
			exports = 0
			if dockReverts > 0 {
				dockReverts--
				return
			}
			live = imported[len(imported)-1]
		}}
		sdk.NewPrivilegeResolver = func() sdk.PrivilegeResolver {
			return sdk.PrivilegeResolver{
				CurrentUser: func() (*user.User, error) {
					return &user.User{Username: "alice", Uid: "501", Gid: "20", HomeDir: home}, nil
				},
				LookupUser: func(string) (*user.User, error) { return nil, errors.New("unexpected account lookup") },
				Getenv:     func(string) string { return "" },
			}
		}
		testhost.SkipOnWindows(GinkgoT(), "the macOS Dock configuration uses POSIX paths")
	})

	AfterEach(func() {
		sdk.DefaultPrivilegeAdapter = oldAdapter
		sdk.NewPrivilegeResolver = oldResolver
	})

	runDock := func(settings map[string]any) error {
		b := sdktest.NewRequest("dock")
		if len(settings) > 0 {
			b = b.Settings(settings)
		}
		_, err := sdktest.RunProvider(context.Background(), plugin, b.Build())
		return err
	}

	It("puts configured items first, keeps other items in order and drops removed ones", func() {
		writeConfig(userConfig(), `dock:
  apps:
    - /Applications/Ghostty.app
    - /Applications/Safari.app
    - /Applications/Missing.app
  folders:
    - ~/Projects
  remove:
    - /System/Applications/Music.app
`)
		Expect(runDock(map[string]any{"apply": true})).To(Succeed())

		domain := lastImport()
		Expect(dockPaths(dockItems(domain["persistent-apps"]))).To(Equal([]string{
			"/Applications/Ghostty.app", "/Applications/Safari.app", "(spacer-tile)", "/System/Applications/Mail.app",
		}))
		Expect(dockPaths(dockItems(domain["persistent-others"]))).To(Equal([]string{filepath.Join(home, "Projects"), "/Users/alice/Downloads"}))
		Expect(domain["autohide"]).To(BeTrue())

		apps := dockItems(domain["persistent-apps"])
		safari := apps[1].(map[string]any)["tile-data"].(map[string]any)
		Expect(safari["book"]).To(Equal([]byte{1, 2, 3}), "existing tiles keep the data the Dock stored")
		ghostty := apps[0].(map[string]any)
		Expect(ghostty["tile-type"]).To(Equal("file-tile"))
		Expect(ghostty["tile-data"].(map[string]any)["file-data"].(map[string]any)["_CFURLString"]).To(Equal("file:///Applications/Ghostty.app/"))
		folder := dockItems(domain["persistent-others"])[0].(map[string]any)
		Expect(folder["tile-type"]).To(Equal("directory-tile"))

		Expect(adapter.plans).To(HaveLen(2))
		for _, plan := range adapter.plans {
			Expect(plan.Privilege.Scope).To(Equal(sdk.ScopeUser))
			Expect(plan.Elevate).To(BeFalse())
		}
		Expect(adapter.plans[0].Args).To(Equal([]string{"import", "com.apple.dock", "-"}), "a temporary file made under sudo is unreadable to the user")
		Expect(adapter.plans[0].Name).To(Equal("defaults"))
		Expect(adapter.plans[1].Name).To(Equal("killall"))
		Expect(adapter.plans[1].Args).To(Equal([]string{"Dock"}))

		backups, err := filepath.Glob(filepath.Join(home, ".local", "share", "devex", "backups", "system", "com.apple.dock-*.plist"))
		Expect(err).NotTo(HaveOccurred())
		Expect(backups).To(HaveLen(1))
		var saved map[string]any
		data, err := os.ReadFile(backups[0])
		Expect(err).NotTo(HaveOccurred())
		_, err = plist.Unmarshal(data, &saved)
		Expect(err).NotTo(HaveOccurred())
		Expect(dockPaths(dockItems(saved["persistent-apps"]))[0]).To(Equal("/System/Applications/Music.app"))
	})

	It("skips a listed app that was deleted even though its tile is still in the Dock", func() {
		delete(existing, "/Applications/Safari.app")
		writeConfig(userConfig(), "dock:\n  apps: [/Applications/Safari.app, /System/Applications/Mail.app]\n")
		Expect(runDock(map[string]any{"apply": true})).To(Succeed())
		Expect(dockPaths(dockItems(lastImport()["persistent-apps"]))).To(Equal([]string{"/System/Applications/Mail.app", "/System/Applications/Music.app", "(spacer-tile)"}))
	})

	It("stops before the backup when a listed path can't be checked", func() {
		pathErrors["/System/Applications/Mail.app"] = &os.PathError{Op: "stat", Path: "/System/Applications/Mail.app", Err: os.ErrPermission}
		for _, section := range []string{
			"  replace: true\n  apps: [/Applications/Safari.app, /System/Applications/Mail.app]\n",
			"  replace: true\n  folders: [/System/Applications/Mail.app]\n",
		} {
			writeConfig(userConfig(), "dock:\n"+section)
			Expect(runDock(map[string]any{"apply": true})).To(MatchError(ContainSubstring("stat /System/Applications/Mail.app: permission denied")))
			_, err := sdktest.DescribeProvider(context.Background(), plugin, sdktest.NewRequest("dock").Build())
			Expect(err).To(MatchError(ContainSubstring("permission denied")))
		}
		Expect(adapter.plans).To(BeEmpty())
		Expect(filepath.Join(home, ".local", "share", "devex", "backups")).NotTo(BeADirectory())
	})

	It("reads a permission error from the disk as an error, not as a missing path", func() {
		if os.Geteuid() == 0 {
			Skip("root can read every directory")
		}
		locked := filepath.Join(home, "locked")
		Expect(os.MkdirAll(filepath.Join(locked, "Tool.app"), 0o755)).To(Succeed())
		Expect(os.Chmod(locked, 0)).To(Succeed())
		DeferCleanup(os.Chmod, locked, os.FileMode(0o755))
		plugin.pathExists = nil
		_, err := plugin.exists(filepath.Join(locked, "Tool.app"))
		Expect(err).To(MatchError(os.ErrPermission))
		found, err := plugin.exists(filepath.Join(home, "Missing.app"))
		Expect(err).NotTo(HaveOccurred())
		Expect(found).To(BeFalse())
	})

	It("stops when a path to remove can't be checked, unless the Dock stores that path", func() {
		pathErrors["/locked/Mail.app"] = &os.PathError{Op: "stat", Path: "/locked/Mail.app", Err: os.ErrPermission}
		pathErrors["/System/Applications/Music.app"] = os.ErrPermission
		writeConfig(userConfig(), "dock:\n  remove: [/locked/Mail.app]\n")
		Expect(runDock(map[string]any{"apply": true})).To(MatchError(ContainSubstring("stat /locked/Mail.app: permission denied")))
		Expect(adapter.plans).To(BeEmpty())

		writeConfig(userConfig(), "dock:\n  remove: [/System/Applications/Music.app]\n")
		Expect(runDock(map[string]any{"apply": true})).To(Succeed())
		Expect(dockPaths(dockItems(lastImport()["persistent-apps"]))).NotTo(ContainElement("/System/Applications/Music.app"))
	})

	It("restarts the Dock on the next run when a restart failed", func() {
		writeConfig(userConfig(), "dock:\n  remove: [/System/Applications/Music.app]\n")
		killErr = errors.New("Operation not permitted")
		Expect(runDock(map[string]any{"apply": true})).To(MatchError(And(ContainSubstring("restart the Dock"), ContainSubstring("Operation not permitted"))))
		Expect(live).NotTo(BeNil(), "the saved Dock already matches the configuration")

		desc, err := sdktest.DescribeProvider(context.Background(), plugin, sdktest.NewRequest("dock").Build())
		Expect(err).NotTo(HaveOccurred())
		Expect(desc.AlreadySatisfied).To(BeFalse())

		killErr, adapter.plans = nil, nil
		Expect(runDock(map[string]any{"apply": true})).To(Succeed())
		Expect(adapter.plans).To(HaveLen(2))
		Expect(adapter.plans[1].Name).To(Equal("killall"))

		adapter.plans = nil
		Expect(runDock(map[string]any{"apply": true})).To(Succeed())
		Expect(adapter.plans).To(BeEmpty())
	})

	It("does nothing on a rerun once the Dock matches", func() {
		writeConfig(userConfig(), "dock:\n  apps: [/Applications/Ghostty.app]\n  remove: [/System/Applications/Music.app]\n")
		Expect(runDock(map[string]any{"apply": true})).To(Succeed())
		current, live = lastImport(), nil
		adapter.plans = nil

		Expect(runDock(map[string]any{"apply": true})).To(Succeed())
		Expect(adapter.plans).To(BeEmpty())
	})

	It("holds exactly the listed items in replace mode", func() {
		writeConfig(userConfig(), "dock:\n  replace: true\n  apps: [/Applications/Visual Studio Code.app, /System/Applications/Mail.app]\n  folders: []\n")
		Expect(runDock(map[string]any{"apply": true})).To(Succeed())
		domain := lastImport()
		Expect(dockPaths(dockItems(domain["persistent-apps"]))).To(Equal([]string{"/Applications/Visual Studio Code.app", "/System/Applications/Mail.app"}))
		Expect(dockItems(domain["persistent-others"])).To(BeEmpty())
		vscode := dockItems(domain["persistent-apps"])[0].(map[string]any)["tile-data"].(map[string]any)
		Expect(vscode["file-data"].(map[string]any)["_CFURLString"]).To(Equal("file:///Applications/Visual%20Studio%20Code.app/"))
	})

	It("previews without --apply, honors dry_run, ignores DEVEX_DRY_RUN alone, and supports describe", func() {
		writeConfig(userConfig(), "dock:\n  remove: [/System/Applications/Music.app]\n")
		Expect(runDock(nil)).To(Succeed())
		Expect(runDock(map[string]any{"apply": true, "dry_run": true})).To(Succeed())
		_, err := sdktest.RunProvider(context.Background(), plugin, sdktest.NewRequest("dock").Settings(map[string]any{"apply": true}).DryRun(true).Build())
		Expect(err).NotTo(HaveOccurred())
		desc, err := sdktest.DescribeProvider(context.Background(), plugin, sdktest.NewRequest("dock").Build())
		Expect(err).NotTo(HaveOccurred())
		Expect(desc.Validate()).To(Succeed())
		Expect(desc.Actions).To(HaveLen(1))
		Expect(adapter.plans).To(BeEmpty())
		backups, _ := filepath.Glob(filepath.Join(home, ".local", "share", "devex", "backups", "system", "*"))
		Expect(backups).To(BeEmpty())

		// The CLI resolves DEVEX_DRY_RUN into request.Options.DryRun; an
		// inherited DEVEX_DRY_RUN=true alone must not block an explicit false.
		GinkgoT().Setenv("DEVEX_DRY_RUN", "true")
		_, err = sdktest.RunProvider(context.Background(), plugin, sdktest.NewRequest("dock").Settings(map[string]any{"apply": true}).DryRun(false).Build())
		Expect(err).NotTo(HaveOccurred())
		Expect(adapter.plans).To(HaveLen(2))
	})

	It("prefers the user override, skips a null dock and reads the shipped defaults", func() {
		writeConfig(defaultConfig(), "dock:\n  remove: [/System/Applications/Mail.app]\n")
		writeConfig(userConfig(), "dock: null\n")
		Expect(runDock(map[string]any{"apply": true})).To(Succeed())
		Expect(dockPaths(dockItems(lastImport()["persistent-apps"]))).NotTo(ContainElement("/System/Applications/Mail.app"))
		Expect(dockPaths(dockItems(lastImport()["persistent-apps"]))).To(ContainElement("/System/Applications/Music.app"))

		live = nil
		writeConfig(userConfig(), "dock:\n  remove: [/System/Applications/Music.app]\n")
		Expect(runDock(map[string]any{"apply": true})).To(Succeed())
		Expect(dockPaths(dockItems(lastImport()["persistent-apps"]))).To(ContainElement("/System/Applications/Mail.app"))
		Expect(dockPaths(dockItems(lastImport()["persistent-apps"]))).NotTo(ContainElement("/System/Applications/Music.app"))
	})

	It("changes nothing when no dock section is configured", func() {
		writeConfig(defaultConfig(), "platforms: [macos]\ndock: null\n")
		Expect(runDock(map[string]any{"apply": true})).To(Succeed())
		Expect(adapter.plans).To(BeEmpty())
	})

	It("rejects relative paths, empty or whitespace-only entries, and items listed twice", func() {
		writeConfig(userConfig(), "dock:\n  apps: [Applications/Safari.app]\n")
		Expect(runDock(map[string]any{"apply": true})).To(MatchError(ContainSubstring("must be an absolute path")))
		writeConfig(userConfig(), "dock:\n  apps: [\"\"]\n")
		Expect(runDock(map[string]any{"apply": true})).To(MatchError(ContainSubstring("must be an absolute path")))
		writeConfig(userConfig(), "dock:\n  folders: [\"   \"]\n")
		Expect(runDock(map[string]any{"apply": true})).To(MatchError(ContainSubstring("must be an absolute path")))
		writeConfig(userConfig(), "dock:\n  apps: [/Applications/Safari.app]\n  remove: [/Applications/Safari.app/]\n")
		Expect(runDock(map[string]any{"apply": true})).To(MatchError(ContainSubstring("listed in both apps and remove")))
		Expect(adapter.plans).To(BeEmpty())
	})

	It("preserves a trailing space in quoted paths", func() {
		plain := filepath.Join(home, "Projects")
		spaced := filepath.Join(home, "Projects ")
		Expect(os.MkdirAll(plain, 0o755)).To(Succeed())
		Expect(os.MkdirAll(spaced, 0o755)).To(Succeed())
		plainApp := filepath.Join(home, "Tool.app")
		spacedApp := filepath.Join(home, "Tool.app ")
		Expect(os.MkdirAll(plainApp, 0o755)).To(Succeed())
		Expect(os.MkdirAll(spacedApp, 0o755)).To(Succeed())
		plugin.pathExists = nil

		writeConfig(userConfig(), "dock:\n  apps:\n    - \"~/Tool.app \"\n  folders:\n    - \"~/Projects \"\n")
		Expect(runDock(map[string]any{"apply": true})).To(Succeed())
		domain := lastImport()
		Expect(dockPaths(dockItems(domain["persistent-apps"]))[0]).To(Equal(spacedApp))
		Expect(dockPaths(dockItems(domain["persistent-others"]))[0]).To(Equal(spaced))
		folder := dockItems(domain["persistent-others"])[0].(map[string]any)["tile-data"].(map[string]any)
		Expect(folder["file-data"].(map[string]any)["_CFURLString"]).To(HaveSuffix("/Projects%20/"))
	})

	It("restores a backup through defaults import", func() {
		backup := filepath.Join(home, "dock.plist")
		data, err := plist.MarshalIndent(current, plist.XMLFormat, "\t")
		Expect(err).NotTo(HaveOccurred())
		Expect(os.WriteFile(backup, data, 0o600)).To(Succeed())

		Expect(runDock(map[string]any{"restore": backup, "dry_run": true})).To(Succeed())
		Expect(adapter.plans).To(BeEmpty())

		Expect(runDock(map[string]any{"restore": backup})).To(Succeed())
		Expect(adapter.plans).To(HaveLen(2))
		Expect(imported[0]).To(Equal(data))
		Expect(adapter.plans[1].Name).To(Equal("killall"))

		Expect(os.WriteFile(backup, []byte("not a plist"), 0o600)).To(Succeed())
		Expect(runDock(map[string]any{"restore": backup})).To(MatchError(ContainSubstring("not a Dock preferences plist")))
	})

	It("matches a configured path to the file the Dock stores under another path", func() {
		cryptex := "/System/Volumes/Preboot/Cryptexes/App/System/Applications/Safari.app"
		current["persistent-apps"] = append(dockItems(current["persistent-apps"]), dockTile("file://"+cryptex+"/"))
		current["persistent-apps"] = dockItems(current["persistent-apps"])[2:] // spacer, Mail, Safari (Cryptex)
		plugin.sameFile = func(a, b string) bool {
			return (a == cryptex && b == "/Applications/Safari.app") || (b == cryptex && a == "/Applications/Safari.app")
		}
		writeConfig(userConfig(), "dock:\n  apps: [/System/Applications/Mail.app]\n  remove: [/Applications/Safari.app]\n")
		Expect(runDock(map[string]any{"apply": true})).To(Succeed())
		Expect(dockPaths(dockItems(lastImport()["persistent-apps"]))).To(Equal([]string{"/System/Applications/Mail.app", "(spacer-tile)"}))

		live = nil
		writeConfig(userConfig(), "dock:\n  apps: [/Applications/Safari.app]\n")
		Expect(runDock(map[string]any{"apply": true})).To(Succeed())
		Expect(dockPaths(dockItems(lastImport()["persistent-apps"]))).To(Equal([]string{cryptex, "(spacer-tile)", "/System/Applications/Mail.app"}))
	})

	It("rejects unknown keys so a typo cannot empty the Dock", func() {
		writeConfig(userConfig(), "dock:\n  replace: true\n  app: [/Applications/Safari.app]\n")
		Expect(runDock(map[string]any{"apply": true})).To(MatchError(ContainSubstring(`unknown key "app"`)))
		Expect(adapter.plans).To(BeEmpty())
	})

	It("accepts YAML aliases defined outside the dock section", func() {
		writeConfig(userConfig(), "shared: &apps [/Applications/Ghostty.app]\ndock:\n  apps: *apps\n")
		Expect(runDock(map[string]any{"apply": true})).To(Succeed())
		Expect(dockPaths(dockItems(lastImport()["persistent-apps"]))[0]).To(Equal("/Applications/Ghostty.app"))
	})

	It("rejects two spellings of one app listed in apps and remove", func() {
		plugin.sameFile = func(a, b string) bool {
			return (a == "/Applications/Safari.app" && b == "/System/Cryptexes/App/System/Applications/Safari.app") || (b == "/Applications/Safari.app" && a == "/System/Cryptexes/App/System/Applications/Safari.app")
		}
		writeConfig(userConfig(), "dock:\n  apps: [/Applications/Safari.app]\n  remove: [/System/Cryptexes/App/System/Applications/Safari.app]\n")
		Expect(runDock(map[string]any{"apply": true})).To(MatchError(ContainSubstring("listed in both apps and remove")))
		writeConfig(userConfig(), "dock:\n  apps: [/Applications/Safari.app, /System/Cryptexes/App/System/Applications/Safari.app]\n")
		Expect(runDock(map[string]any{"apply": true})).To(MatchError(ContainSubstring("listed twice in apps")))
		Expect(adapter.plans).To(BeEmpty())
	})

	It("refuses to change a Dock whose backup could not be restored", func() {
		delete(current, "persistent-apps")
		writeConfig(userConfig(), "dock:\n  apps: [/Applications/Ghostty.app]\n")
		Expect(runDock(map[string]any{"apply": true})).To(MatchError(ContainSubstring("no persistent-apps")))
		Expect(adapter.plans).To(BeEmpty())
	})

	It("refuses to restore a plist that is not a Dock backup", func() {
		finder := filepath.Join(home, "com.apple.finder.plist")
		data, err := plist.MarshalIndent(map[string]any{"AppleShowAllFiles": true}, plist.XMLFormat, "\t")
		Expect(err).NotTo(HaveOccurred())
		Expect(os.WriteFile(finder, data, 0o600)).To(Succeed())
		Expect(runDock(map[string]any{"restore": finder})).To(MatchError(ContainSubstring("no persistent-apps list")))
		Expect(adapter.plans).To(BeEmpty())
	})

	It("imports again when the restarting Dock keeps its old items", func() {
		writeConfig(userConfig(), "dock:\n  remove: [/System/Applications/Music.app]\n")
		dockReverts = 1
		Expect(runDock(map[string]any{"apply": true})).To(Succeed())
		Expect(imported).To(HaveLen(2))
		Expect(dockPaths(dockItems(lastImport()["persistent-apps"]))).NotTo(ContainElement("/System/Applications/Music.app"))
	})

	It("imports again when the Dock saves its old items after a first matching check", func() {
		writeConfig(userConfig(), "dock:\n  remove: [/System/Applications/Music.app]\n")
		lateReverts = 1
		Expect(runDock(map[string]any{"apply": true})).To(Succeed())
		Expect(imported).To(HaveLen(2))
	})

	It("compares the kept Dock by file identity", func() {
		plugin.sameFile = func(a, b string) bool {
			return (a == "/Applications/Safari.app") != (b == "/Applications/Safari.app") && (a == "/System/Cryptexes/App/System/Applications/Safari.app" || b == "/System/Cryptexes/App/System/Applications/Safari.app")
		}
		Expect(plugin.sameLayout([]string{"/Applications/Safari.app", "|"}, []string{"/System/Cryptexes/App/System/Applications/Safari.app", "|"})).To(BeTrue())
		Expect(plugin.sameLayout([]string{"/Applications/Mail.app", "|"}, []string{"|", "/Applications/Mail.app"})).To(BeFalse())
	})

	It("checks keys merged into the dock section", func() {
		writeConfig(userConfig(), "dock:\n  <<: {apps: [/Applications/Ghostty.app]}\n")
		Expect(runDock(map[string]any{"apply": true})).To(Succeed())
		Expect(dockPaths(dockItems(lastImport()["persistent-apps"]))[0]).To(Equal("/Applications/Ghostty.app"))
		writeConfig(userConfig(), "base: &base {app: [/Applications/Ghostty.app]}\ndock:\n  <<: [*base]\n  replace: true\n")
		Expect(runDock(map[string]any{"apply": true})).To(MatchError(ContainSubstring(`unknown key "app"`)))
		imports := len(imported)
		writeConfig(userConfig(), "dock:\n  \"<<\": {apps: [/Applications/Ghostty.app]}\n  replace: true\n")
		Expect(runDock(map[string]any{"apply": true})).To(MatchError(ContainSubstring(`unknown key "<<"`)))
		Expect(imported).To(HaveLen(imports))

		writeConfig(userConfig(), "dock:\n  !!merge app: [/Applications/Ghostty.app]\n  replace: true\n")
		Expect(runDock(map[string]any{"apply": true})).To(MatchError(ContainSubstring(`unknown key "app"`)))
		Expect(imported).To(HaveLen(imports))

		writeConfig(userConfig(), "a: &a\n  <<: *a\ndock: *a\n")
		Expect(runDock(map[string]any{"apply": true})).To(HaveOccurred())
		Expect(imported).To(HaveLen(imports))
	})

	It("checks the kept Dock instead of failing when the Dock is between restarts", func() {
		writeConfig(userConfig(), "dock:\n  remove: [/System/Applications/Music.app]\n")
		killErr = errors.New("No matching processes belonging to you were found")
		Expect(runDock(map[string]any{"apply": true})).To(Succeed())
		Expect(imported).To(HaveLen(1))
	})

	It("fails instead of reporting success when the Dock never keeps the import", func() {
		backup := filepath.Join(home, "dock.plist")
		data, err := plist.MarshalIndent(current, plist.XMLFormat, "\t")
		Expect(err).NotTo(HaveOccurred())
		Expect(os.WriteFile(backup, data, 0o600)).To(Succeed())
		live, err = plist.MarshalIndent(map[string]any{"persistent-apps": []any{}}, plist.XMLFormat, "\t")
		Expect(err).NotTo(HaveOccurred())
		dockReverts = 99
		Expect(runDock(map[string]any{"restore": backup})).To(MatchError(ContainSubstring("did not keep the new items after 3 attempts")))
		Expect(imported).To(HaveLen(3))
	})

	It("refuses to run outside macOS", func() {
		plugin.goos = "linux"
		Expect(runDock(nil)).To(MatchError(ContainSubstring("only available on macOS")))
	})
})

// importCapturingAdapter records the plist passed to defaults import on stdin.
type importCapturingAdapter struct {
	inner     *recordingPrivilegeAdapter
	imported  *[][]byte
	onRestart func()
	killErr   *error
}

func (a *importCapturingAdapter) Run(ctx context.Context, plan sdk.ExecutionPlan, streams sdk.OperationIO) error {
	if plan.Name == "defaults" && len(plan.Args) == 3 && plan.Args[0] == "import" {
		data, err := io.ReadAll(streams.Stdin)
		if err != nil {
			return err
		}
		*a.imported = append(*a.imported, data)
	}
	if plan.Name == "killall" && a.onRestart != nil {
		a.onRestart()
	}
	if plan.Name == "killall" && a.killErr != nil && *a.killErr != nil {
		_ = a.inner.Run(ctx, plan, streams)
		return *a.killErr
	}
	return a.inner.Run(ctx, plan, streams)
}
