package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	sdk "github.com/jameswlane/devex/packages/plugin-sdk"
	"github.com/jameswlane/devex/packages/plugin-sdk/sdktest"
	"github.com/jameswlane/devex/packages/plugin-sdk/sdktest/testhost"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"howett.net/plist"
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

// mdsScriptAdapter runs the privileged script as the current user. Stand-ins
// replace the commands that restart mds; each restart changes the pid.
type mdsScriptAdapter struct {
	dir    string
	plist  string
	script *strings.Replacer
}

func newMdsScriptAdapter(dir string) *mdsScriptAdapter {
	a := &mdsScriptAdapter{dir: dir, plist: filepath.Join(dir, "VolumeConfiguration.plist")}
	bin := filepath.Join(dir, "bin")
	Expect(os.MkdirAll(bin, 0o755)).To(Succeed())
	pairs := append(make([]string, 0, 10), "sleep 2", ":", "sleep 1", ":")
	down := "'" + dir + "/down'"
	for path, body := range map[string]string{
		"/bin/launchctl":   "echo x >>'" + dir + "/restarts'",
		"/usr/bin/killall": "echo x >>'" + dir + "/restarts'; printf 'x\\nx\\n' >" + down,
		"/usr/bin/pgrep":   "[ -s " + down + " ] && { sed -i '' 1d " + down + "; exit 1; }; wc -l <'" + dir + "/restarts'",
	} {
		name := filepath.Base(path)
		stub := "#!/bin/sh\n[ -e '" + filepath.Join(dir, "fail-"+name) + "' ] && exit 1\n" + body + "\n"
		Expect(os.WriteFile(filepath.Join(bin, name), []byte(stub), 0o755)).To(Succeed())
		pairs = append(pairs, path, "'"+filepath.Join(bin, name)+"'")
	}
	a.script = strings.NewReplacer(pairs...)
	Expect(os.WriteFile(filepath.Join(dir, "restarts"), nil, 0o644)).To(Succeed())
	data, err := plist.Marshal(map[string]any{"Exclusions": []string{}}, plist.XMLFormat)
	Expect(err).NotTo(HaveOccurred())
	Expect(os.WriteFile(a.plist, data, 0o600)).To(Succeed())
	return a
}

// fail makes exactly the named commands fail from now on.
func (a *mdsScriptAdapter) fail(names ...string) {
	for _, name := range []string{"launchctl", "killall"} {
		_ = os.Remove(filepath.Join(a.dir, "fail-"+name))
	}
	for _, name := range names {
		Expect(os.WriteFile(filepath.Join(a.dir, "fail-"+name), nil, 0o644)).To(Succeed())
	}
}

func (a *mdsScriptAdapter) restarts() int {
	data, err := os.ReadFile(filepath.Join(a.dir, "restarts"))
	Expect(err).NotTo(HaveOccurred())
	return bytes.Count(data, []byte("\n"))
}

func (a *mdsScriptAdapter) exclusions() []string {
	data, err := os.ReadFile(a.plist)
	Expect(err).NotTo(HaveOccurred())
	var list struct{ Exclusions []string }
	_, err = plist.Unmarshal(data, &list)
	Expect(err).NotTo(HaveOccurred())
	return list.Exclusions
}

func (a *mdsScriptAdapter) Run(ctx context.Context, plan sdk.ExecutionPlan, streams sdk.OperationIO) error {
	args := append([]string{}, plan.Args...)
	args[1], args[3] = a.script.Replace(args[1]), a.plist
	cmd := exec.CommandContext(ctx, plan.Name, args...)
	cmd.Stdout, cmd.Stderr = streams.Stdout, streams.Stderr
	return cmd.Run()
}

var _ = Describe("macOS Spotlight configuration", func() {
	var (
		plugin          *SystemSetupPlugin
		adapter         *scriptAdapter
		home            string
		projects        string
		indexing        map[string]string
		mounts          map[string]string
		volumeUUIDs     map[string]string
		diskutilQueries []string
		transitions     int
		oldAdapter      sdk.PrivilegeAdapter
		oldResolver     func() sdk.PrivilegeResolver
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
		Expect(plan.Args[:5]).To(Equal([]string{"-c", spotlightScript, "devex-spotlight", spotlightPrivacyPlist, plugin.spotlightPending}))
		return plan.Args[5:]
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
		volumeUUIDs = map[string]string{
			dataVolumePrefix: "DATA-UUID-1",
			"/Volumes/Work":  "WORK-UUID-1",
		}
		diskutilQueries = nil

		transitions = 0
		plugin = NewSystemSetupPlugin()
		plugin.goos = "darwin"
		plugin.dockSettle = time.Nanosecond
		plugin.spotlightPending = filepath.Join(home, "restart-pending")
		plugin.commandOutput = func(_ context.Context, name string, args ...string) ([]byte, error) {
			switch name {
			case "mdutil":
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
			case "diskutil":
				Expect(args).To(HaveLen(3))
				Expect(args[0]).To(Equal("info"))
				Expect(args[1]).To(Equal("-plist"))
				diskutilQueries = append(diskutilQueries, args[2])
				if uuid, ok := volumeUUIDs[args[2]]; ok {
					return plist.MarshalIndent(map[string]any{"VolumeUUID": uuid}, plist.XMLFormat, "\t")
				}
				return nil, errors.New("exit status 1: Could not find disk: " + args[2])
			default:
				Fail("unexpected command: " + name)
				return nil, nil
			}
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

	runSpotlightResp := func(settings map[string]any) (sdk.Response, string, error) {
		b := sdktest.NewRequest("spotlight")
		if len(settings) > 0 {
			b = b.Settings(settings)
		}
		orig := os.Stdout
		r, w, pipeErr := os.Pipe()
		Expect(pipeErr).NotTo(HaveOccurred())
		os.Stdout = w
		resp, err := sdktest.RunProvider(context.Background(), plugin, b.Build())
		_ = w.Close()
		os.Stdout = orig
		var buf bytes.Buffer
		_, _ = io.Copy(&buf, r)
		_ = r.Close()
		return resp, buf.String(), err
	}
	runSpotlight := func(settings map[string]any) error {
		_, _, err := runSpotlightResp(settings)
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

	It("honors --dry-run and ignores DEVEX_DRY_RUN alone with --apply", func() {
		writeConfig("spotlight:\n  indexing:\n    /: false\n")
		Expect(runSpotlight(map[string]any{"apply": true, "dry_run": true})).To(Succeed())
		_, err := sdktest.RunProvider(context.Background(), plugin, sdktest.NewRequest("spotlight").Settings(map[string]any{"apply": true}).DryRun(true).Build())
		Expect(err).NotTo(HaveOccurred())
		Expect(adapter.plans).To(BeEmpty())

		// The CLI resolves DEVEX_DRY_RUN into request.Options.DryRun; an
		// inherited DEVEX_DRY_RUN=true alone must not block an explicit false.
		GinkgoT().Setenv("DEVEX_DRY_RUN", "true")
		adapter.stdout = "DEVEX_SPOTLIGHT index-off /\nDEVEX_SPOTLIGHT exit 0\n"
		_, err = sdktest.RunProvider(context.Background(), plugin, sdktest.NewRequest("spotlight").Settings(map[string]any{"apply": true}).DryRun(false).Build())
		Expect(err).NotTo(HaveOccurred())
		Expect(adapter.plans).To(HaveLen(1))
	})

	It("applies indexing and exclusions as root in one authorization and records what changed", func() {
		writeConfig("spotlight:\n  indexing:\n    /: false\n  exclude:\n    - ~/Projects\n")
		adapter.stdout = "DEVEX_SPOTLIGHT index-off /\rDEVEX_SPOTLIGHT excluded " + projects + "\rDEVEX_SPOTLIGHT restarted mds\rDEVEX_SPOTLIGHT exit 0"
		Expect(runSpotlight(map[string]any{"apply": true})).To(Succeed())

		Expect(adapter.plans).To(HaveLen(1))
		Expect(adapter.plans[0].Privilege.Scope).To(Equal(sdk.ScopeSystem))
		Expect(adapter.plans[0].Elevate).To(BeTrue())
		Expect(scriptOps(adapter.plans[0])).To(Equal([]string{"index", "/", "off", "DATA-UUID-1", "exclude", projects}))
		Expect(diskutilQueries).To(Equal([]string{dataVolumePrefix}))

		Expect(records()).To(HaveLen(1))
		enabled := true
		Expect(readRecord(records()[0])).To(Equal(spotlightRecord{
			Version:     1,
			Indexing:    map[string]*bool{"/": &enabled},
			VolumeUUIDs: map[string]string{"/": "DATA-UUID-1"},
			Excluded:    []string{projects},
		}))
	})

	It("still applies and warns when a switched volume's UUID cannot be read", func() {
		delete(volumeUUIDs, dataVolumePrefix)
		writeConfig("spotlight:\n  indexing:\n    /: false\n")
		adapter.stdout = "DEVEX_SPOTLIGHT index-off /\nDEVEX_SPOTLIGHT exit 0\n"
		_, out, err := runSpotlightResp(map[string]any{"apply": true})
		Expect(err).NotTo(HaveOccurred())
		Expect(adapter.plans).To(HaveLen(1))
		Expect(out).To(ContainSubstring("--restore will not switch it back"))
		Expect(records()).To(HaveLen(1))
		enabled := true
		Expect(readRecord(records()[0])).To(Equal(spotlightRecord{
			Version:  1,
			Indexing: map[string]*bool{"/": &enabled},
		}))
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
		Expect(scriptOps(adapter.plans[0])).To(Equal([]string{"index", "/Volumes/Work", "on", "WORK-UUID-1"}))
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
		Entry("empty path", "  exclude:\n    - \"\"\n", "must be an absolute path"),
		Entry("whitespace-only path", "  exclude:\n    - \"   \"\n", "must be an absolute path"),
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

	It("preserves a trailing space in quoted exclude paths across apply, record and restore", func() {
		spaced := filepath.Join(home, "Projects ")
		Expect(os.MkdirAll(spaced, 0o755)).To(Succeed())
		writeConfig("spotlight:\n  exclude:\n    - \"~/Projects \"\n")
		adapter.stdout = "DEVEX_SPOTLIGHT excluded " + spaced + "\rDEVEX_SPOTLIGHT restarted mds\rDEVEX_SPOTLIGHT exit 0"
		Expect(runSpotlight(map[string]any{"apply": true})).To(Succeed())
		Expect(scriptOps(adapter.plans[0])).To(Equal([]string{"exclude", spaced}))
		Expect(records()).To(HaveLen(1))
		Expect(readRecord(records()[0]).Excluded).To(Equal([]string{spaced}))

		adapter.plans = nil
		adapter.stdout = "DEVEX_SPOTLIGHT included " + spaced + "\nDEVEX_SPOTLIGHT exit 0\n"
		Expect(runSpotlight(map[string]any{"restore": records()[0]})).To(Succeed())
		Expect(scriptOps(adapter.plans[0])).To(Equal([]string{"include", spaced}))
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

	Describe("a restart an earlier run did not finish", func() {
		BeforeEach(func() {
			Expect(os.WriteFile(plugin.spotlightPending, []byte("0:0 600\n"), 0o600)).To(Succeed())
			writeConfig("spotlight:\n  indexing:\n    /: true\n")
			adapter.stdout = "DEVEX_SPOTLIGHT restarted mds\nDEVEX_SPOTLIGHT exit 0\n"
		})

		It("is done by an apply that has nothing to change", func() {
			resp, _, err := runSpotlightResp(map[string]any{"apply": true})
			Expect(err).NotTo(HaveOccurred())
			Expect(adapter.plans).To(HaveLen(1))
			Expect(scriptOps(adapter.plans[0])).To(BeEmpty())
			Expect(resp.Results).To(Equal([]sdk.Result{{Item: "spotlight", Status: sdk.StatusInstalled, Changes: []sdk.Change{spotlightRestartChange}}}))
			Expect(records()).To(BeEmpty())
		})

		It("is done by a restore that has nothing to restore", func() {
			record := filepath.Join(home, "spotlight.json")
			Expect(os.WriteFile(record, []byte(`{"version":1}`), 0o600)).To(Succeed())
			resp, _, err := runSpotlightResp(map[string]any{"restore": record})
			Expect(err).NotTo(HaveOccurred())
			Expect(adapter.plans).To(HaveLen(1))
			Expect(resp.Results[0].Status).To(Equal(sdk.StatusInstalled))
		})

		It("is only announced by a preview", func() {
			resp, out, err := runSpotlightResp(map[string]any{"apply": true, "dry_run": true})
			Expect(err).NotTo(HaveOccurred())
			Expect(out).To(ContainSubstring("Spotlight did not restart after an earlier change"))
			Expect(resp.Results[0].Status).To(Equal(sdk.StatusPlanned))
			desc, err := sdktest.DescribeProvider(context.Background(), plugin, sdktest.NewRequest("spotlight").Build())
			Expect(err).NotTo(HaveOccurred())
			Expect(desc.Actions).To(HaveLen(1))
			Expect(desc.Actions[0].Kind).To(Equal(sdk.ActionService))
			Expect(adapter.plans).To(BeEmpty())
		})
	})

	// Runs the real script on a temporary Privacy list with stand-ins for the
	// commands that restart mds.
	Describe("the script's mds restart", func() {
		var runner *mdsScriptAdapter

		BeforeEach(func() {
			if runtime.GOOS != "darwin" {
				Skip("the script uses macOS commands")
			}
			runner = newMdsScriptAdapter(home)
			sdk.DefaultPrivilegeAdapter = runner
			writeConfig("spotlight:\n  exclude:\n    - ~/Projects\n")
		})
		apply := func() (sdk.Result, error) {
			resp, _, err := runSpotlightResp(map[string]any{"apply": true})
			if len(resp.Results) == 0 {
				return sdk.Result{}, err
			}
			return resp.Results[0], err
		}

		It("is retried on the next run after it failed, then not again", func() {
			runner.fail("launchctl", "killall")
			_, err := apply()
			Expect(err).To(MatchError(ContainSubstring("restart mds failed")))
			Expect(runner.exclusions()).To(Equal([]string{projects}))
			Expect(runner.restarts()).To(BeZero())
			_, err = apply()
			Expect(err).To(MatchError(ContainSubstring("restart mds failed")), "a retry that fails is remembered too")

			// The failed run may also have left plutil's owner and mode.
			Expect(os.Chmod(runner.plist, 0o644)).To(Succeed())
			runner.fail()
			result, err := apply()
			Expect(err).NotTo(HaveOccurred())
			Expect(result.Status).To(Equal(sdk.StatusInstalled))
			Expect(runner.restarts()).To(Equal(1))
			info, err := os.Stat(runner.plist)
			Expect(err).NotTo(HaveOccurred())
			Expect(info.Mode().Perm()).To(Equal(os.FileMode(0o600)))

			result, err = apply()
			Expect(err).NotTo(HaveOccurred())
			Expect(result.Status).To(Equal(sdk.StatusAlreadyInstalled))
			Expect(runner.restarts()).To(Equal(1))
		})

		It("is retried by a restore whose entries are already gone", func() {
			_, err := apply()
			Expect(err).NotTo(HaveOccurred())
			record := records()[0]
			runner.fail("launchctl", "killall")
			Expect(runSpotlight(map[string]any{"restore": record})).To(MatchError(ContainSubstring("restart mds failed")))
			Expect(runner.exclusions()).To(BeEmpty())
			runner.fail()
			Expect(runSpotlight(map[string]any{"restore": record})).To(Succeed())
			Expect(runner.restarts()).To(Equal(2))
		})

		It("uses a signal when System Integrity Protection refuses launchctl", func() {
			runner.fail("launchctl")
			result, err := apply()
			Expect(err).NotTo(HaveOccurred())
			Expect(result.Status).To(Equal(sdk.StatusInstalled))
			Expect(runner.restarts()).To(Equal(1))
			Expect(os.ReadFile(filepath.Join(home, "down"))).To(BeEmpty(), "it waits until mds runs again")
		})

		It("waits for an mds that launchd has not started yet", func() {
			Expect(os.WriteFile(filepath.Join(home, "down"), []byte("x\nx\n"), 0o644)).To(Succeed())
			runner.fail("launchctl", "killall")
			result, err := apply()
			Expect(err).NotTo(HaveOccurred())
			Expect(result.Status).To(Equal(sdk.StatusInstalled))
			Expect(plugin.spotlightPending).NotTo(BeAnExistingFile())
		})

		It("changes nothing when it can't record the restart", func() {
			Expect(os.Mkdir(plugin.spotlightPending, 0o755)).To(Succeed())
			_, err := apply()
			Expect(err).To(MatchError(ContainSubstring("record the mds restart")))
			Expect(runner.exclusions()).To(BeEmpty())
		})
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

		It("switches volumes back when UUIDs match and removes only the recorded exclusions", func() {
			path := writeRecord(`{"version":1,"indexing":{"/":true},"volume_uuids":{"/":"DATA-UUID-1"},"excluded":["` + projects + `"]}`)
			adapter.stdout = "DEVEX_SPOTLIGHT index-on /\nDEVEX_SPOTLIGHT included " + projects + "\nDEVEX_SPOTLIGHT exit 0\n"
			resp, out, err := runSpotlightResp(map[string]any{"restore": path})
			Expect(err).NotTo(HaveOccurred())
			Expect(adapter.plans).To(HaveLen(1))
			Expect(adapter.plans[0].Elevate).To(BeTrue())
			Expect(scriptOps(adapter.plans[0])).To(Equal([]string{"index", "/", "on", "DATA-UUID-1", "include", projects}))
			Expect(diskutilQueries).To(Equal([]string{dataVolumePrefix}))
			Expect(out).To(ContainSubstring("Spotlight restored"))
			Expect(resp.Results).To(HaveLen(1))
			Expect(resp.Results[0].Item).To(Equal("spotlight"))
			Expect(resp.Results[0].Status).To(Equal(sdk.StatusInstalled))
		})

		It("skips a volume whose UUID no longer matches without elevating", func() {
			path := writeRecord(`{"version":1,"indexing":{"/Volumes/Work":true},"volume_uuids":{"/Volumes/Work":"OLD-UUID"}}`)
			resp, out, err := runSpotlightResp(map[string]any{"restore": path})
			Expect(err).NotTo(HaveOccurred())
			Expect(adapter.plans).To(BeEmpty())
			Expect(out).To(ContainSubstring("/Volumes/Work"))
			Expect(out).To(ContainSubstring("another volume is mounted there"))
			Expect(out).NotTo(ContainSubstring("Spotlight restored"))
			Expect(resp.Results).To(Equal([]sdk.Result{
				{Item: "/Volumes/Work", Status: sdk.StatusSkipped, Error: "another volume is mounted there (UUID WORK-UUID-1, recorded OLD-UUID)"},
				{Item: "spotlight", Status: sdk.StatusSkipped},
			}))
		})

		It("restores matching volumes and exclusions while skipping a mismatched volume", func() {
			path := writeRecord(`{"version":1,"indexing":{"/":true,"/Volumes/Work":false},"volume_uuids":{"/":"DATA-UUID-1","/Volumes/Work":"OTHER-UUID"},"excluded":["` + projects + `"]}`)
			adapter.stdout = "DEVEX_SPOTLIGHT index-on /\nDEVEX_SPOTLIGHT included " + projects + "\nDEVEX_SPOTLIGHT exit 0\n"
			resp, out, err := runSpotlightResp(map[string]any{"restore": path})
			Expect(err).NotTo(HaveOccurred())
			Expect(adapter.plans).To(HaveLen(1))
			Expect(scriptOps(adapter.plans[0])).To(Equal([]string{"index", "/", "on", "DATA-UUID-1", "include", projects}))
			Expect(diskutilQueries).To(Equal([]string{dataVolumePrefix, "/Volumes/Work"}))
			Expect(out).To(ContainSubstring("/Volumes/Work"))
			Expect(out).To(ContainSubstring("volumes skipped: 1"))
			Expect(resp.Results).To(HaveLen(2))
			Expect(resp.Results[0]).To(Equal(sdk.Result{
				Item:   "/Volumes/Work",
				Status: sdk.StatusSkipped,
				Error:  "another volume is mounted there (UUID WORK-UUID-1, recorded OTHER-UUID)",
			}))
			Expect(resp.Results[1].Item).To(Equal("spotlight"))
			Expect(resp.Results[1].Status).To(Equal(sdk.StatusInstalled))
		})

		It("skips a recorded volume that has no recorded UUID without elevating", func() {
			path := writeRecord(`{"version":1,"indexing":{"/Volumes/Work":true}}`)
			resp, out, err := runSpotlightResp(map[string]any{"restore": path})
			Expect(err).NotTo(HaveOccurred())
			Expect(adapter.plans).To(BeEmpty())
			Expect(diskutilQueries).To(BeEmpty())
			Expect(out).To(ContainSubstring("/Volumes/Work"))
			Expect(out).To(ContainSubstring("the record has no volume UUID"))
			Expect(out).NotTo(ContainSubstring("Spotlight restored"))
			Expect(resp.Results).To(Equal([]sdk.Result{
				{Item: "/Volumes/Work", Status: sdk.StatusSkipped, Error: "the record has no volume UUID"},
				{Item: "spotlight", Status: sdk.StatusSkipped},
			}))
		})

		It("skips an unmounted volume whose UUID cannot be read without elevating", func() {
			path := writeRecord(`{"version":1,"indexing":{"/Volumes/Backup":true},"volume_uuids":{"/Volumes/Backup":"BACKUP-UUID"}}`)
			resp, out, err := runSpotlightResp(map[string]any{"restore": path})
			Expect(err).NotTo(HaveOccurred())
			Expect(adapter.plans).To(BeEmpty())
			Expect(out).To(ContainSubstring("/Volumes/Backup"))
			Expect(out).To(ContainSubstring("is it mounted?"))
			Expect(out).NotTo(ContainSubstring("Spotlight restored"))
			Expect(resp.Results).To(HaveLen(2))
			Expect(resp.Results[0].Item).To(Equal("/Volumes/Backup"))
			Expect(resp.Results[0].Status).To(Equal(sdk.StatusSkipped))
			Expect(resp.Results[0].Error).To(ContainSubstring("is it mounted?"))
			Expect(resp.Results[1]).To(Equal(sdk.Result{Item: "spotlight", Status: sdk.StatusSkipped}))
		})

		It("previews with --dry-run and checks volume UUIDs during dry-run", func() {
			path := writeRecord(`{"version":1,"indexing":{"/":true,"/Volumes/Work":false},"volume_uuids":{"/":"DATA-UUID-1","/Volumes/Work":"OTHER-UUID"},"excluded":["` + projects + `"]}`)
			resp, out, err := runSpotlightResp(map[string]any{"restore": path, "dry_run": true})
			Expect(err).NotTo(HaveOccurred())
			Expect(adapter.plans).To(BeEmpty())
			Expect(out).To(ContainSubstring("/Volumes/Work"))
			Expect(out).To(ContainSubstring("volumes skipped: 1"))
			Expect(resp.Results).To(HaveLen(2))
			Expect(resp.Results[0].Item).To(Equal("/Volumes/Work"))
			Expect(resp.Results[0].Status).To(Equal(sdk.StatusSkipped))
			Expect(resp.Results[1]).To(Equal(sdk.Result{Item: "spotlight", Status: sdk.StatusPlanned}))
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
			Entry("bad excluded path alongside volume without UUID", `{"version":1,"indexing":{"/Volumes/Work":true},"excluded":["Projects"]}`),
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
