package main

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"os/user"
	"path/filepath"
	"strings"
	"time"

	sdk "github.com/jameswlane/devex/packages/plugin-sdk"
	"github.com/jameswlane/devex/packages/plugin-sdk/sdktest"
	"github.com/jameswlane/devex/packages/plugin-sdk/sdktest/testhost"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

// scriptAdapter records each plan and answers like the privileged script.
type scriptAdapter struct {
	plans  []sdk.ExecutionPlan
	stdout string
	stderr string
	err    error
}

func (a *scriptAdapter) Run(_ context.Context, plan sdk.ExecutionPlan, streams sdk.OperationIO) error {
	a.plans = append(a.plans, plan)
	if streams.Stdout != nil {
		_, _ = io.WriteString(streams.Stdout, a.stdout)
	}
	if streams.Stderr != nil {
		_, _ = io.WriteString(streams.Stderr, a.stderr)
	}
	return a.err
}

var _ = Describe("macOS Spotlight configuration", func() {
	var (
		plugin      *SystemSetupPlugin
		adapter     *scriptAdapter
		home        string
		projects    string
		indexing    map[string]string
		mounts      map[string]string
		transitions int
		oldAdapter  sdk.PrivilegeAdapter
		oldResolver func() sdk.PrivilegeResolver
	)

	userConfig := func() string {
		return filepath.Join(home, ".config", "devex", "config", "system", "macos", "config.yaml")
	}
	writeConfig := func(content string) {
		Expect(os.MkdirAll(filepath.Dir(userConfig()), 0o755)).To(Succeed())
		Expect(os.WriteFile(userConfig(), []byte(content), 0o644)).To(Succeed())
	}
	scriptOps := func(plan sdk.ExecutionPlan) []string {
		Expect(plan.Name).To(Equal("/bin/sh"))
		Expect(plan.Args[:4]).To(Equal([]string{"-c", spotlightScript, "devex-spotlight", spotlightPrivacyPlist}))
		return plan.Args[4:]
	}
	records := func() []string {
		matches, err := filepath.Glob(filepath.Join(home, ".local", "share", "devex", "backups", "system", "spotlight-*.json"))
		Expect(err).NotTo(HaveOccurred())
		return matches
	}
	readRecord := func(path string) spotlightRecord {
		data, err := os.ReadFile(path)
		Expect(err).NotTo(HaveOccurred())
		var record spotlightRecord
		Expect(json.Unmarshal(data, &record)).To(Succeed())
		return record
	}

	BeforeEach(func() {
		home = GinkgoT().TempDir()
		for _, key := range []string{"XDG_CONFIG_HOME", "XDG_DATA_HOME", "XDG_STATE_HOME", "XDG_CACHE_HOME", "DEVEX_CONFIG_DIR", "DEVEX_DATA_DIR", "DEVEX_STATE_DIR", "DEVEX_CACHE_DIR", "DEVEX_DRY_RUN"} {
			GinkgoT().Setenv(key, "")
		}
		projects = filepath.Join(home, "Projects")
		Expect(os.MkdirAll(projects, 0o755)).To(Succeed())
		indexing = map[string]string{"/": "/:\n\tIndexing enabled. \n"}
		mounts = map[string]string{}

		transitions = 0
		plugin = NewSystemSetupPlugin()
		plugin.goos = "darwin"
		plugin.dockSettle = time.Nanosecond
		plugin.commandOutput = func(_ context.Context, name string, args ...string) ([]byte, error) {
			Expect(name).To(Equal("mdutil"))
			Expect(args).To(HaveLen(2))
			Expect(args[0]).To(Equal("-s"))
			if transitions > 0 {
				transitions--
				return []byte(args[1] + ":\n\tError: unexpected indexing state.  kMDConfigSearchLevelTransitioning\n"), nil
			}
			if out, ok := indexing[args[1]]; ok {
				return []byte(out), nil
			}
			return []byte("Error: invalid path `" + args[1] + "'.\n"), nil
		}
		plugin.mountPoint = func(path string) (string, error) {
			if mount, ok := mounts[path]; ok {
				return mount, nil
			}
			if path == "/Volumes/Gone" {
				return "", &os.PathError{Op: "statfs", Path: path, Err: os.ErrNotExist}
			}
			if path == "/" || strings.HasPrefix(path, "/Volumes/") {
				return path, nil
			}
			return dataVolumePrefix, nil
		}

		adapter = &scriptAdapter{}
		oldAdapter = sdk.DefaultPrivilegeAdapter
		oldResolver = sdk.NewPrivilegeResolver
		sdk.DefaultPrivilegeAdapter = adapter
		sdk.NewPrivilegeResolver = func() sdk.PrivilegeResolver {
			return sdk.PrivilegeResolver{
				CurrentUser: func() (*user.User, error) {
					return &user.User{Username: "alice", Uid: "501", Gid: "20", HomeDir: home}, nil
				},
				LookupUser: func(string) (*user.User, error) { return nil, errors.New("unexpected account lookup") },
				Getenv:     func(string) string { return "" },
			}
		}
		testhost.SkipOnWindows(GinkgoT(), "the macOS Spotlight configuration uses POSIX paths")
	})

	AfterEach(func() {
		sdk.DefaultPrivilegeAdapter = oldAdapter
		sdk.NewPrivilegeResolver = oldResolver
	})

	runSpotlight := func(settings map[string]any) error {
		b := sdktest.NewRequest("spotlight")
		if len(settings) > 0 {
			b = b.Settings(settings)
		}
		_, err := sdktest.RunProvider(context.Background(), plugin, b.Build())
		return err
	}

	It("changes nothing when no spotlight: section is set", func() {
		writeConfig("spotlight: null\n")
		Expect(runSpotlight(map[string]any{"apply": true})).To(Succeed())
		Expect(adapter.plans).To(BeEmpty())
		Expect(records()).To(BeEmpty())
	})

	It("only previews without --apply and supports describe", func() {
		writeConfig("spotlight:\n  indexing:\n    /: false\n  exclude:\n    - ~/Projects\n")
		Expect(runSpotlight(nil)).To(Succeed())
		desc, err := sdktest.DescribeProvider(context.Background(), plugin, sdktest.NewRequest("spotlight").Build())
		Expect(err).NotTo(HaveOccurred())
		Expect(desc.Validate()).To(Succeed())
		Expect(desc.Actions).To(HaveLen(2))
		Expect(adapter.plans).To(BeEmpty())
	})

	It("honors --dry-run and DEVEX_DRY_RUN with --apply", func() {
		writeConfig("spotlight:\n  indexing:\n    /: false\n")
		Expect(runSpotlight(map[string]any{"apply": true, "dry_run": true})).To(Succeed())
		_, err := sdktest.RunProvider(context.Background(), plugin, sdktest.NewRequest("spotlight").Settings(map[string]any{"apply": true}).DryRun(true).Build())
		Expect(err).NotTo(HaveOccurred())
		GinkgoT().Setenv("DEVEX_DRY_RUN", "true")
		Expect(runSpotlight(map[string]any{"apply": true})).To(Succeed())
		Expect(adapter.plans).To(BeEmpty())
	})

	It("applies indexing and exclusions as root in one authorization and records what changed", func() {
		writeConfig("spotlight:\n  indexing:\n    /: false\n  exclude:\n    - ~/Projects\n")
		adapter.stdout = "DEVEX_SPOTLIGHT index-off /\rDEVEX_SPOTLIGHT excluded " + projects + "\rDEVEX_SPOTLIGHT restarted mds\rDEVEX_SPOTLIGHT exit 0"
		Expect(runSpotlight(map[string]any{"apply": true})).To(Succeed())

		Expect(adapter.plans).To(HaveLen(1))
		Expect(adapter.plans[0].Privilege.Scope).To(Equal(sdk.ScopeSystem))
		Expect(adapter.plans[0].Elevate).To(BeTrue())
		Expect(scriptOps(adapter.plans[0])).To(Equal([]string{"index", "/", "off", "exclude", projects}))

		Expect(records()).To(HaveLen(1))
		enabled := true
		Expect(readRecord(records()[0])).To(Equal(spotlightRecord{Version: 1, Indexing: map[string]*bool{"/": &enabled}, Excluded: []string{projects}}))
	})

	It("does not record directories that were already excluded", func() {
		writeConfig("spotlight:\n  exclude:\n    - " + projects + "\n")
		adapter.stdout = "DEVEX_SPOTLIGHT present " + projects + "\nDEVEX_SPOTLIGHT exit 0\n"
		Expect(runSpotlight(map[string]any{"apply": true})).To(Succeed())
		Expect(adapter.plans).To(HaveLen(1))
		Expect(records()).To(BeEmpty())
	})

	It("skips the authorization when every volume already matches", func() {
		writeConfig("spotlight:\n  indexing:\n    /: true\n")
		Expect(runSpotlight(map[string]any{"apply": true})).To(Succeed())
		Expect(adapter.plans).To(BeEmpty())
		Expect(records()).To(BeEmpty())
	})

	It("waits out the transitioning state mdutil reports after mds restarts", func() {
		transitions = 3
		writeConfig("spotlight:\n  indexing:\n    /: true\n")
		Expect(runSpotlight(map[string]any{"apply": true})).To(Succeed())
		Expect(transitions).To(BeZero())
		Expect(adapter.plans).To(BeEmpty())
	})

	It("gives up on a volume that stays in transition", func() {
		transitions = spotlightStatusAttempts
		writeConfig("spotlight:\n  indexing:\n    /: true\n")
		Expect(runSpotlight(map[string]any{"apply": true})).To(MatchError(ContainSubstring("kMDConfigSearchLevelTransitioning")))
		Expect(transitions).To(BeZero())
	})

	It("reads disabled volumes and turns them back on", func() {
		indexing["/Volumes/Work"] = "/Volumes/Work:\n\tIndexing and searching disabled.\n"
		writeConfig("spotlight:\n  indexing:\n    /Volumes/Work: true\n")
		adapter.stdout = "DEVEX_SPOTLIGHT index-on /Volumes/Work\nDEVEX_SPOTLIGHT exit 0\n"
		Expect(runSpotlight(map[string]any{"apply": true})).To(Succeed())
		Expect(scriptOps(adapter.plans[0])).To(Equal([]string{"index", "/Volumes/Work", "on"}))
		disabled := false
		Expect(readRecord(records()[0]).Indexing).To(Equal(map[string]*bool{"/Volumes/Work": &disabled}))
	})

	It("records the changes made before a failure so they can be restored", func() {
		other := filepath.Join(home, "Code")
		Expect(os.MkdirAll(other, 0o755)).To(Succeed())
		writeConfig("spotlight:\n  exclude:\n    - ~/Projects\n    - ~/Code\n")
		adapter.stdout = "DEVEX_SPOTLIGHT excluded " + projects + "\radd " + other + " to the Privacy list failed\rDEVEX_SPOTLIGHT restarted mds\rDEVEX_SPOTLIGHT exit 1"

		err := runSpotlight(map[string]any{"apply": true})
		Expect(err).To(MatchError(ContainSubstring("to the Privacy list failed")))
		Expect(err).To(MatchError(ContainSubstring("changes made so far are recorded in")))
		Expect(records()).To(HaveLen(1))
		Expect(readRecord(records()[0]).Excluded).To(Equal([]string{projects}))
	})

	It("does not record a volume the script found already switched", func() {
		writeConfig("spotlight:\n  indexing:\n    /: false\n")
		adapter.stdout = "DEVEX_SPOTLIGHT index-same /\nDEVEX_SPOTLIGHT exit 0\n"
		Expect(runSpotlight(map[string]any{"apply": true})).To(Succeed())
		Expect(records()).To(BeEmpty())
	})

	It("fails when the script reports no result", func() {
		writeConfig("spotlight:\n  indexing:\n    /: false\n")
		adapter.stdout = "DEVEX_SPOTLIGHT index-off /\n"
		Expect(runSpotlight(map[string]any{"apply": true})).To(MatchError(ContainSubstring("reported no result")))
		Expect(records()).To(HaveLen(1))
	})

	It("changes nothing when it cannot write the restore record", func() {
		writeConfig("spotlight:\n  indexing:\n    /: false\n")
		backups := filepath.Join(home, ".local", "share", "devex", "backups")
		Expect(os.MkdirAll(filepath.Dir(backups), 0o755)).To(Succeed())
		Expect(os.WriteFile(backups, nil, 0o644)).To(Succeed())
		Expect(runSpotlight(map[string]any{"apply": true})).To(MatchError(ContainSubstring("create backup directory")))
		Expect(adapter.plans).To(BeEmpty())
	})

	It("explains a denied administrator prompt", func() {
		writeConfig("spotlight:\n  indexing:\n    /: false\n")
		adapter.err = sdk.NewAuthorizationDeniedError("authorization canceled", -128, errors.New("User canceled"))
		req := sdktest.NewRequest("spotlight").Settings(map[string]any{"apply": true}).Build()
		_, err := plugin.ExecuteRequest(context.Background(), req, nil)
		var authorization *sdk.AuthorizationError
		Expect(errors.As(err, &authorization)).To(BeTrue())
		Expect(err).To(MatchError(ContainSubstring("need administrator rights")))
		Expect(records()).To(BeEmpty())
	})

	DescribeTable("rejects configurations it cannot apply safely",
		func(section, message string) {
			writeConfig("spotlight:\n" + section)
			Expect(runSpotlight(map[string]any{"apply": true})).To(MatchError(ContainSubstring(message)))
			Expect(adapter.plans).To(BeEmpty())
		},
		Entry("unknown key", "  excludes:\n    - ~/Projects\n", `unknown key "excludes"; use indexing or exclude`),
		Entry("relative path", "  exclude:\n    - Projects\n", "must be an absolute path"),
		Entry("whole disk", "  exclude:\n    - /System/Volumes/Data\n", "whole startup disk"),
		Entry("duplicate", "  exclude:\n    - ~/Projects\n    - ~/Projects/\n", "listed twice"),
		Entry("missing volume", "  indexing:\n    /Volumes/Gone: true\n", "/Volumes/Gone does not exist"),
		Entry("unclean volume", "  indexing:\n    /Volumes/Work/: true\n", "clean absolute mount point"),
		Entry("volume with a line break", "  indexing:\n    \"/Volumes/Work\\nArchive\": true\n", "clean absolute mount point"),
		Entry("non-boolean", "  indexing:\n    /: maybe\n", "parse spotlight section"),
		Entry("empty volume value", "  indexing:\n    /:\n", "needs true or false"),
	)

	It("rejects a directory that is not on the startup disk", func() {
		mounts[projects] = "/Volumes/Work"
		writeConfig("spotlight:\n  exclude:\n    - ~/Projects\n")
		Expect(runSpotlight(map[string]any{"apply": true})).To(MatchError(ContainSubstring("only directories on the startup disk")))
	})

	It("rejects a directory that is not a volume for indexing", func() {
		writeConfig("spotlight:\n  indexing:\n    /Users: false\n")
		Expect(runSpotlight(map[string]any{"apply": true})).To(MatchError(ContainSubstring("not a volume mount point")))
	})

	It("rejects a file and skips a missing directory", func() {
		file := filepath.Join(home, "notes.txt")
		Expect(os.WriteFile(file, nil, 0o644)).To(Succeed())
		writeConfig("spotlight:\n  exclude:\n    - " + file + "\n")
		Expect(runSpotlight(map[string]any{"apply": true})).To(MatchError(ContainSubstring("is not a directory")))

		writeConfig("spotlight:\n  exclude:\n    - ~/Missing\n")
		Expect(runSpotlight(map[string]any{"apply": true})).To(Succeed())
		Expect(adapter.plans).To(BeEmpty())
	})

	It("passes a path with spaces and quotes as one argument", func() {
		odd := filepath.Join(home, `My "dev" $HOME; projects`)
		Expect(os.MkdirAll(odd, 0o755)).To(Succeed())
		writeConfig("spotlight:\n  exclude:\n    - '" + odd + "'\n")
		adapter.stdout = "DEVEX_SPOTLIGHT present " + odd + "\nDEVEX_SPOTLIGHT exit 0\n"
		Expect(runSpotlight(map[string]any{"apply": true})).To(Succeed())
		Expect(scriptOps(adapter.plans[0])).To(Equal([]string{"exclude", odd}))
	})

	It("rejects paths with line breaks, which the script cannot match", func() {
		Expect(os.MkdirAll(filepath.Join(home, "a\nb"), 0o755)).To(Succeed())
		writeConfig("spotlight:\n  exclude:\n    - \"" + home + "/a\\nb\"\n")
		Expect(runSpotlight(map[string]any{"apply": true})).To(MatchError(ContainSubstring("control character")))
	})

	It("drops the data volume prefix Spotlight ignores", func() {
		excludes, err := plugin.normalizeSpotlightExcludes([]string{dataVolumePrefix + projects}, home)
		Expect(err).NotTo(HaveOccurred())
		Expect(excludes).To(Equal([]string{projects}))
	})

	It("is only available on macOS", func() {
		plugin.goos = "linux"
		Expect(runSpotlight(nil)).To(MatchError(ContainSubstring("only available on macOS")))
	})

	Describe("restore", func() {
		writeRecord := func(content string) string {
			path := filepath.Join(home, "spotlight.json")
			Expect(os.WriteFile(path, []byte(content), 0o600)).To(Succeed())
			return path
		}

		It("switches volumes back and removes only the recorded exclusions", func() {
			path := writeRecord(`{"version":1,"indexing":{"/":true},"excluded":["` + projects + `"]}`)
			adapter.stdout = "DEVEX_SPOTLIGHT index-on /\nDEVEX_SPOTLIGHT included " + projects + "\nDEVEX_SPOTLIGHT exit 0\n"
			Expect(runSpotlight(map[string]any{"restore": path})).To(Succeed())
			Expect(adapter.plans).To(HaveLen(1))
			Expect(adapter.plans[0].Elevate).To(BeTrue())
			Expect(scriptOps(adapter.plans[0])).To(Equal([]string{"index", "/", "on", "include", projects}))
		})

		It("previews with --dry-run", func() {
			path := writeRecord(`{"version":1,"excluded":["` + projects + `"]}`)
			Expect(runSpotlight(map[string]any{"restore": path, "dry_run": true})).To(Succeed())
			Expect(adapter.plans).To(BeEmpty())
		})

		DescribeTable("rejects files that are not DevEx records",
			func(content string) {
				path := writeRecord(content)
				Expect(runSpotlight(map[string]any{"restore": path})).To(MatchError(ContainSubstring("is not a DevEx Spotlight record")))
				Expect(adapter.plans).To(BeEmpty())
			},
			Entry("a plist", "<?xml version=\"1.0\"?><plist/>"),
			Entry("another version", `{"version":2}`),
			Entry("unknown fields", `{"version":1,"apps":[]}`),
			Entry("relative path", `{"version":1,"excluded":["Projects"]}`),
			Entry("line break", `{"version":1,"excluded":["/a\nb"]}`),
			Entry("null state", `{"version":1,"indexing":{"/":null}}`),
			Entry("volume with a line break", `{"version":1,"indexing":{"/Volumes/Work\nArchive":true}}`),
		)
	})

	DescribeTable("parses mdutil -s output",
		func(output string, enabled bool, message string) {
			got, err := parseMdutilStatus("/", output)
			if message != "" {
				Expect(err).To(MatchError(ContainSubstring(message)))
				return
			}
			Expect(err).NotTo(HaveOccurred())
			Expect(got).To(Equal(enabled))
		},
		Entry("enabled", "/:\n\tIndexing enabled. ", true, ""),
		Entry("disabled", "/:\n\tIndexing disabled.", false, ""),
		Entry("searching disabled", "/x:\n\tIndexing and searching disabled.", false, ""),
		Entry("volume name with status words", "/Volumes/Indexing disabled. backup:\n\tIndexing enabled. ", true, ""),
		Entry("transitioning", "/x:\n\tError: unexpected indexing state.  kMDConfigSearchLevelTransitioning", false, "unexpected mdutil -s output"),
	)
})
