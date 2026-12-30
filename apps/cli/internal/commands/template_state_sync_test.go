package commands

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"github.com/spf13/viper"

	"github.com/jameswlane/devex/apps/cli/internal/bootstrap"
	"github.com/jameswlane/devex/apps/cli/internal/config"
	"github.com/jameswlane/devex/apps/cli/internal/installers"
	"github.com/jameswlane/devex/apps/cli/internal/mocks"
	"github.com/jameswlane/devex/apps/cli/internal/state"
	"github.com/jameswlane/devex/apps/cli/internal/templateexec"
	"github.com/jameswlane/devex/apps/cli/internal/templates"
	"github.com/jameswlane/devex/apps/cli/internal/testhelper"
	"github.com/jameswlane/devex/apps/cli/internal/tui"
	"github.com/jameswlane/devex/apps/cli/internal/types"
	sdk "github.com/jameswlane/devex/packages/plugin-sdk"
)

// machinePlugin stands in for a plugin and the machine it changes. Like many
// real tools, it refuses to uninstall something that isn't there.
type machinePlugin struct {
	present map[string]bool
	fail    map[string]bool
	calls   []string
}

func (m *machinePlugin) RunPlugin(_ context.Context, _ string, req sdk.Request, _ templateexec.PluginExecOptions) (sdk.Response, error) {
	names, err := itemNames(req)
	if err != nil {
		return sdk.Response{}, err
	}
	call := strings.Join(append([]string{req.Command}, names...), " ")
	m.calls = append(m.calls, call)
	if m.fail[call] {
		return sdk.Response{}, fmt.Errorf("simulated failure: %s", call)
	}
	for _, name := range names {
		switch req.Command {
		case "provision":
			m.present[name] = true
		case "uninstall", "teardown":
			if !m.present[name] {
				return sdk.Response{}, fmt.Errorf("%s: no such resource %q", req.Command, name)
			}
			delete(m.present, name)
		}
	}
	return sdk.Response{}, nil
}

func itemNames(req sdk.Request) ([]string, error) {
	names := make([]string, len(req.Items))
	for i, raw := range req.Items {
		var item sdk.PackagesItem
		if err := json.Unmarshal(raw, &item); err != nil {
			return nil, err
		}
		names[i] = item.ID
	}
	return names, nil
}

// templateMachine runs real template commands against a real state store and a
// machinePlugin.
type templateMachine struct {
	plugin   *machinePlugin
	template string
	id       string
	answers  []string
	lookPath func(string) (string, error)
	stderr   string
}

func newTemplateMachine(id, lifecycle string) *templateMachine {
	GinkgoHelper()
	dir := GinkgoT().TempDir()
	testhelper.SetProfileEnv(GinkgoT(), filepath.Join(dir, "home"))
	viper.Reset()
	DeferCleanup(viper.Reset)
	viper.Set(state.DBPathConfigKey, filepath.Join(dir, "state.db"))

	m := &templateMachine{
		plugin:   &machinePlugin{present: map[string]bool{}, fail: map[string]bool{}},
		template: filepath.Join(dir, "template.yaml"),
		id:       id,
		lookPath: func(string) (string, error) { return "", exec.ErrNotFound },
	}
	m.write(lifecycle)

	templateResolverTestMu.Lock()
	DeferCleanup(templateResolverTestMu.Unlock)
	oldInstall, oldLifecycle, oldLookPath := templateInstallPluginExecutorResolver, templatePluginExecutorResolver, resumeCommandLookPath
	DeferCleanup(func() {
		templateInstallPluginExecutorResolver, templatePluginExecutorResolver, resumeCommandLookPath = oldInstall, oldLifecycle, oldLookPath
	})
	templateInstallPluginExecutorResolver = func(pluginBootstrapProvider, bool) (templateexec.PluginExecutor, error) { return m.plugin, nil }
	templatePluginExecutorResolver = func(pluginBootstrapProvider) (templateexec.PluginExecutor, error) { return m.plugin, nil }
	resumeCommandLookPath = func(name string) (string, error) { return m.lookPath(name) }
	return m
}

func (m *templateMachine) write(lifecycle string) {
	GinkgoHelper()
	header := fmt.Sprintf("schema_version: devex.template/v1\nid: %s\nname: Demo\nversion: 1.0.0\nlifecycle:\n", m.id)
	Expect(os.WriteFile(m.template, []byte(header+lifecycle), 0o600)).To(Succeed())
}

func (m *templateMachine) failOnly(calls ...string) {
	m.plugin.calls = nil
	m.plugin.fail = map[string]bool{}
	for _, call := range calls {
		m.plugin.fail[call] = true
	}
}

func (m *templateMachine) install() error {
	var err error
	m.stderr = captureStderr(func() {
		err = executeTemplateInstall(context.Background(), m.template, templateInstallOptions{NonInteractive: true, Answers: m.answers}, config.CrossPlatformSettings{}, nil)
	})
	return err
}

func (m *templateMachine) remove(opts templateLifecycleOptions) error {
	opts.NonInteractive, opts.Answers = true, m.answers
	var err error
	m.stderr = captureStderr(func() {
		err = executeTemplateLifecycle(context.Background(), m.template, templates.LifecycleRemove, opts, config.CrossPlatformSettings{}, nil)
	})
	return err
}

func (m *templateMachine) resume(runID string, settings config.CrossPlatformSettings) error {
	cmd := newRunsResumeCmd(mocks.NewMockRepository(), settings, func() *bootstrap.PluginBootstrap { return &bootstrap.PluginBootstrap{} })
	cmd.SilenceUsage, cmd.SilenceErrors = true, true
	cmd.SetOut(&bytes.Buffer{})
	cmd.SetErr(&bytes.Buffer{})
	cmd.SetArgs([]string{runID})
	return cmd.Execute()
}

func (m *templateMachine) inStore(fn func(state.StateStore)) {
	GinkgoHelper()
	store, err := openTemplateStateStore()
	Expect(err).NotTo(HaveOccurred())
	defer store.Close()
	fn(store)
}

// lastRun returns the newest run of action.
func (m *templateMachine) lastRun(action templates.LifecycleAction) state.TemplateRun {
	GinkgoHelper()
	var last state.TemplateRun
	m.inStore(func(store state.StateStore) {
		runs, err := store.ListRuns(context.Background(), state.RunFilter{TemplateID: m.id, Action: action})
		Expect(err).NotTo(HaveOccurred())
		Expect(runs).NotTo(BeEmpty())
		last = slices.MaxFunc(runs, func(a, b state.TemplateRun) int { return a.StartedAt.Compare(b.StartedAt) })
	})
	return last
}

// recorded returns the external IDs that any run of the template records as
// present, so a stale copy in an older run counts too.
func (m *templateMachine) recorded() []string {
	GinkgoHelper()
	present := map[string]bool{}
	m.inStore(func(store state.StateStore) {
		resources, err := store.ListResourcesByTemplate(context.Background(), m.id)
		Expect(err).NotTo(HaveOccurred())
		for _, resource := range resources {
			if resource.CurrentState != state.ResourceStateRemoved {
				present[resource.ExternalID] = true
			}
		}
	})
	return sortedKeys(present)
}

func (m *templateMachine) expectRecordMatches(machine ...string) {
	GinkgoHelper()
	Expect(sortedKeys(m.plugin.present)).To(Equal(append([]string{}, machine...)), "what the plugin left on the machine")
	Expect(m.recorded()).To(Equal(append([]string{}, machine...)), "what the state store records as present")
}

func sortedKeys(set map[string]bool) []string {
	keys := []string{}
	for key, ok := range set {
		if ok {
			keys = append(keys, key)
		}
	}
	slices.Sort(keys)
	return keys
}

var _ = Describe("Template state matches the machine (#1274, #1275, #1277)", func() {
	const (
		install = `  install:
    - id: db
      order: 10
      idempotent: true
      plugin: {name: tool-demo, command: provision, args: [db, db-data]}
      resources:
        - {type: container, name: db, external_id: db}
        - {type: volume, name: db-data, external_id: db-data}
    - id: cache
      order: 20
      on_error: %[1]s
      plugin: {name: tool-demo, command: provision, args: [cache]}
      resources: [{type: container, name: cache, external_id: cache}]
    - id: metrics
      order: 30
      on_error: %[1]s
      depends_on: [cache]
      plugin: {name: tool-demo, command: provision, args: [metrics]}
      resources: [{type: container, name: metrics, external_id: metrics}]
  remove:
`
		recordedOnly = `    - id: check
      plugin: {name: tool-demo, command: status, args: [demo]}
`
		literalSteps = `    - id: rm-db
      order: 10
      plugin: {name: tool-demo, command: uninstall, args: [db]}
    - id: rm-data
      order: 20
      depends_on: [rm-db]
      plugin: {name: tool-demo, command: uninstall, args: [db-data]}
    - id: rm-cache
      order: 30
      depends_on: [rm-data]
      plugin: {name: tool-demo, command: uninstall, args: [cache]}
    - id: rm-metrics
      order: 40
      depends_on: [rm-cache]
      plugin: {name: tool-demo, command: uninstall, args: [metrics]}
`
		placeholders = `    - id: rm-db
      order: 10
      plugin: {name: tool-demo, command: uninstall, args: ["{{ resource.db.external_id }}"]}
    - id: note-db
      order: 11
      if: has_resource("db")
      plugin: {name: tool-demo, command: status, args: [db]}
    - id: rm-cache
      order: 30
      plugin: {name: tool-demo, command: uninstall, args: ["{{ resource.cache.external_id }}"]}
`
	)

	DescribeTable("after an install, a partial failure, a retry and a removal",
		func(onError, removeSteps, installError, removeFailure string, leftByFailedRemoval []string) {
			m := newTemplateMachine("demo", fmt.Sprintf(install, onError)+removeSteps)

			By("installing, with one step failing")
			m.failOnly("provision cache")
			if installError == "" {
				Expect(m.install()).To(Succeed())
			} else {
				Expect(m.install()).To(MatchError(ContainSubstring(installError)))
			}
			m.expectRecordMatches("db", "db-data")

			By("retrying the install")
			m.failOnly()
			Expect(m.resume(m.lastRun(templates.LifecycleInstall).ID, config.CrossPlatformSettings{})).To(Succeed())
			Expect(m.plugin.calls).To(Equal([]string{"provision cache", "provision metrics"}))
			m.expectRecordMatches("cache", "db", "db-data", "metrics")

			By("removing, with one step failing")
			m.failOnly(removeFailure)
			Expect(m.remove(templateLifecycleOptions{})).To(MatchError(ContainSubstring("simulated failure: " + removeFailure)))
			m.expectRecordMatches(leftByFailedRemoval...)

			By("retrying the removal")
			m.failOnly()
			Expect(m.remove(templateLifecycleOptions{})).To(Succeed())
			m.expectRecordMatches()
		},
		Entry("optional install steps, removed from the record alone",
			"continue", recordedOnly, "", "uninstall db", []string{"db", "db-data", "metrics"}),
		Entry("required install steps, removed from the record alone",
			"stop", recordedOnly, "simulated failure: provision cache", "uninstall db-data", []string{"db-data", "metrics"}),
		Entry("optional install steps, removed by the template's own steps",
			"continue", literalSteps, "", "uninstall cache", []string{"cache", "metrics"}),
		Entry("required install steps, removed by steps that read the recorded resource",
			"stop", placeholders, "simulated failure: provision cache", "uninstall cache", []string{"cache", "db-data", "metrics"}),
	)

	It("reports a skipped optional step and keeps the run succeeded (#1274)", func() {
		m := newTemplateMachine("demo", fmt.Sprintf(install, "continue")+recordedOnly)
		m.failOnly("provision cache")
		Expect(m.install()).To(Succeed())
		Expect(m.stderr).To(ContainSubstring(`step "cache" failed`))
		Expect(m.stderr).To(ContainSubstring(`"metrics"`))
		Expect(m.stderr).To(ContainSubstring("dependency failed"))
		run := m.lastRun(templates.LifecycleInstall)
		Expect(run.Status).To(Equal(state.RunStatusSucceeded))
		Expect(run.Error).To(ContainSubstring("simulated failure"))
	})

	It("keeps the removal of an older run's copy of the same resource in step", func() {
		m := newTemplateMachine("demo", fmt.Sprintf(install, "stop")+recordedOnly)
		Expect(m.install()).To(Succeed())
		first := m.lastRun(templates.LifecycleInstall).ID
		Expect(m.install()).To(Succeed())
		Expect(m.remove(templateLifecycleOptions{})).To(Succeed())
		m.expectRecordMatches()
		Expect(m.remove(templateLifecycleOptions{Run: first})).To(MatchError(ContainSubstring("no recorded resources")))
	})

	It("removes each recorded resource with its own step when IDs would collide (#1275)", func() {
		// Without care, "db-2" and the second resource of "db" both become
		// remove-db-2, and the template already uses recorded-remove-db.
		m := newTemplateMachine("demo", `  install:
    - id: db
      order: 10
      plugin: {name: tool-demo, command: provision, args: [one, two]}
      resources:
        - {type: container, name: one, external_id: one}
        - {type: container, name: two, external_id: two}
    - id: db-2
      order: 20
      plugin: {name: tool-demo, command: provision, args: [three]}
      resources: [{type: container, name: three, external_id: three}]
    - id: remove-db
      order: 30
      plugin: {name: tool-demo, command: provision, args: [four]}
      resources: [{type: container, name: four, external_id: four}]
  remove:
    - id: recorded-remove-db
      plugin: {name: tool-demo, command: status, args: [demo]}
`)
		Expect(m.install()).To(Succeed())
		m.expectRecordMatches("four", "one", "three", "two")
		// The step that removes "four" fails; removing "one" must not count for it.
		m.failOnly("uninstall four")
		Expect(m.remove(templateLifecycleOptions{Force: true})).To(Succeed())
		m.expectRecordMatches("four")
	})

	It("removes every resource of a step whose resources share an external ID (#1435)", func() {
		m := newTemplateMachine("demo", `  install:
    - id: db
      plugin: {name: tool-demo, command: provision, args: [db, db-data]}
      resources:
        - type: container
          name: db
          external_id: devex-db
          metadata: {removal: {command: uninstall, args: [db]}}
        - type: volume
          name: db-data
          external_id: devex-db
          metadata: {removal: {command: uninstall, args: [db-data]}}
  remove:
`+recordedOnly)
		Expect(m.install()).To(Succeed())
		Expect(m.remove(templateLifecycleOptions{})).To(Succeed())
		m.expectRecordMatches()
	})

	It("matches a recorded removal to its own resource only, whatever its hint says", func() {
		m := newTemplateMachine("demo", `  install:
    - id: db
      order: 10
      plugin: {name: tool-demo, command: provision, args: [db, store]}
      resources:
        - type: container
          name: db
          external_id: db
          metadata: {removal: {command: teardown, args: [db]}}
        - type: volume
          name: store
          external_id: store
          metadata: {removal: {command: uninstall, args: [store, --container=db]}}
  remove:
`+recordedOnly)
		Expect(m.install()).To(Succeed())
		m.failOnly("uninstall store")
		Expect(m.remove(templateLifecycleOptions{})).To(HaveOccurred())
		m.expectRecordMatches("store")
		m.failOnly()
		Expect(m.remove(templateLifecycleOptions{})).To(Succeed())
		m.expectRecordMatches()
	})

	It("doesn't call a resource removed while another of its cleanup steps failed", func() {
		m := newTemplateMachine("demo", `  install:
    - id: db
      plugin: {name: tool-demo, command: provision, args: [db]}
      resources: [{type: container, name: db, external_id: db}]
  remove:
    - id: db
      order: 10
      plugin: {name: tool-demo, command: stop, args: [db]}
    - id: rm-db
      order: 20
      plugin: {name: tool-demo, command: uninstall, args: [db]}
`)
		Expect(m.install()).To(Succeed())
		m.failOnly("uninstall db")
		Expect(m.remove(templateLifecycleOptions{})).To(HaveOccurred())
		m.expectRecordMatches("db")
		m.failOnly()
		Expect(m.remove(templateLifecycleOptions{})).To(Succeed())
		m.expectRecordMatches()
	})

	Context("when a removal is retried", func() {
		const dbOnly = `  install:
    - id: db
      plugin: {name: tool-demo, command: provision, args: [db]}
      resources: [{type: container, name: db, external_id: db}]
  remove:
`
		const uninstallDB = `    - id: rm-db
      order: 10
      plugin: {name: tool-demo, command: uninstall, args: [db]}
`

		It("still runs a cleanup step that failed after the last resource was gone", func() {
			m := newTemplateMachine("demo", dbOnly+uninstallDB+`    - id: rm-config
      order: 20
      if: has_resource("db")
      plugin: {name: tool-demo, command: clean, args: [config]}
    - id: rm-logs
      order: 30
      plugin: {name: tool-demo, command: clean, args: [logs]}
`)
			Expect(m.install()).To(Succeed())
			for _, failure := range []string{"clean config", "clean logs"} {
				m.failOnly(failure)
				Expect(m.remove(templateLifecycleOptions{})).To(MatchError(ContainSubstring(failure)))
				m.expectRecordMatches()
			}
			// Each attempt starts where the last one stopped.
			Expect(m.plugin.calls).To(Equal([]string{"clean config", "clean logs"}))
			m.failOnly()
			Expect(m.remove(templateLifecycleOptions{})).To(Succeed())
			Expect(m.plugin.calls).To(Equal([]string{"clean logs"}))
			Expect(m.remove(templateLifecycleOptions{})).To(MatchError(ContainSubstring("no recorded resources")))
		})

		It("doesn't repeat a finished step of a resource that needs several", func() {
			m := newTemplateMachine("demo", dbOnly+uninstallDB+`    - id: rm-db-data
      order: 20
      plugin: {name: tool-demo, command: remove, args: [db]}
`)
			Expect(m.install()).To(Succeed())
			m.failOnly("remove db")
			Expect(m.remove(templateLifecycleOptions{})).To(HaveOccurred())
			Expect(m.recorded()).To(Equal([]string{"db"}))
			m.failOnly()
			Expect(m.remove(templateLifecycleOptions{})).To(Succeed())
			Expect(m.plugin.calls).To(Equal([]string{"remove db"}))
			m.expectRecordMatches()
		})

		It("runs a finished step again when the template changed it", func() {
			m := newTemplateMachine("demo", dbOnly+uninstallDB+`    - id: rm-config
      order: 5
      plugin: {name: tool-demo, command: clean, args: [config]}
`)
			Expect(m.install()).To(Succeed())
			m.failOnly("uninstall db")
			Expect(m.remove(templateLifecycleOptions{})).To(HaveOccurred())
			m.write(dbOnly + uninstallDB + `    - id: rm-config
      order: 5
      plugin: {name: tool-demo, command: clean, args: [config, cache]}
`)
			m.failOnly()
			Expect(m.remove(templateLifecycleOptions{})).To(Succeed())
			Expect(m.plugin.calls).To(Equal([]string{"clean config cache", "uninstall db"}))
		})

		It("runs a step that changed after its resource was gone", func() {
			m := newTemplateMachine("demo", dbOnly+uninstallDB+`    - id: rm-logs
      order: 20
      plugin: {name: tool-demo, command: clean, args: [logs]}
`)
			Expect(m.install()).To(Succeed())
			m.failOnly("clean logs")
			Expect(m.remove(templateLifecycleOptions{})).To(HaveOccurred())
			m.expectRecordMatches()
			m.plugin.present["db-new"] = true
			m.write(dbOnly + `    - id: rm-db
      order: 10
      plugin: {name: tool-demo, command: uninstall, args: [db-new]}
      resources: [{type: container, name: db, external_id: db}]
    - id: rm-logs
      order: 20
      plugin: {name: tool-demo, command: clean, args: [logs]}
`)
			m.failOnly()
			Expect(m.remove(templateLifecycleOptions{})).To(Succeed())
			Expect(m.plugin.calls).To(Equal([]string{"uninstall db-new", "clean logs"}))
			m.expectRecordMatches()
		})

		DescribeTable("when the commands on the host change in between", func(steps, failure string, before bool, refusal string, want ...string) {
			dir := GinkgoT().TempDir()
			GinkgoT().Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
			tool := filepath.Join(dir, "devex-spec-tool")
			if runtime.GOOS == "windows" {
				tool += ".exe"
			}
			have := func(present bool) {
				GinkgoHelper()
				if present {
					Expect(os.WriteFile(tool, nil, 0o700)).To(Succeed()) //nolint:gosec // it has to be executable to be found
					return
				}
				Expect(os.RemoveAll(tool)).To(Succeed())
			}
			m := newTemplateMachine("demo", dbOnly+uninstallDB+steps)
			Expect(m.install()).To(Succeed())
			have(before)
			m.failOnly(failure)
			Expect(m.remove(templateLifecycleOptions{})).To(MatchError(ContainSubstring(failure)))
			have(!before)
			m.failOnly()
			if refusal != "" {
				Expect(m.remove(templateLifecycleOptions{})).To(MatchError(ContainSubstring(refusal)))
				Expect(m.plugin.calls).To(BeEmpty())
				Expect(m.remove(templateLifecycleOptions{Force: true, DryRun: true})).To(Succeed())
				have(before)
			}
			Expect(m.remove(templateLifecycleOptions{})).To(Succeed())
			Expect(m.plugin.calls).To(Equal(want))
			m.expectRecordMatches()
		},
			Entry("refuses to leave out an unfinished step whose command is gone", `    - id: rm-config
      order: 20
      if: command_exists("devex-spec-tool")
      plugin: {name: tool-demo, command: clean, args: [config]}
`, "clean config", true, "step rm-config of an earlier removal hasn't finished, and the command devex-spec-tool", "clean config"),
			Entry("leaves out an unfinished step that is no longer needed", `    - id: get-tool
      order: 20
      if: '!command_exists("devex-spec-tool")'
      plugin: {name: tool-demo, command: clean, args: [get-tool]}
    - id: rm-logs
      order: 30
      depends_on: [get-tool]
      plugin: {name: tool-demo, command: clean, args: [logs]}
`, "clean get-tool", false, "", "clean logs"),
			Entry("adds a step that is needed now", `    - id: get-tool
      order: 20
      if: '!command_exists("devex-spec-tool")'
      plugin: {name: tool-demo, command: clean, args: [get-tool]}
    - id: rm-logs
      order: 30
      depends_on: [get-tool]
      plugin: {name: tool-demo, command: clean, args: [logs]}
`, "clean logs", true, "", "clean get-tool", "clean logs"),
		)

		It("keeps each step on the resource it first resolved to", func() {
			m := newTemplateMachine("demo", `  install:
    - id: db
      plugin: {name: tool-demo, command: provision, args: [db, store]}
      resources:
        - {type: container, name: db, external_id: db}
        - {type: volume, name: store, external_id: store, metadata: {removal: {command: teardown, args: [store]}}}
  remove:
    - id: rm-db
      plugin: {name: tool-demo, command: uninstall, args: ["{{ resource.db.external_id }}"]}
`)
			Expect(m.install()).To(Succeed())
			m.failOnly("teardown store")
			Expect(m.remove(templateLifecycleOptions{})).To(HaveOccurred())
			m.expectRecordMatches("store")
			m.failOnly()
			Expect(m.remove(templateLifecycleOptions{})).To(Succeed())
			Expect(m.plugin.calls).To(Equal([]string{"teardown store"}))
			m.expectRecordMatches()
		})

		It("doesn't reuse the steps of another install run's removal", func() {
			m := newTemplateMachine("demo", dbOnly+`    - id: rm-config
      order: 5
      plugin: {name: tool-demo, command: clean, args: [config]}
`+uninstallDB)
			Expect(m.install()).To(Succeed())
			first := m.lastRun(templates.LifecycleInstall).ID
			Expect(m.install()).To(Succeed())
			m.failOnly("uninstall db")
			Expect(m.remove(templateLifecycleOptions{Run: first})).To(HaveOccurred())
			m.failOnly()
			Expect(m.remove(templateLifecycleOptions{})).To(Succeed())
			Expect(m.plugin.calls).To(Equal([]string{"clean config", "uninstall db"}))
			m.expectRecordMatches()
		})
	})

	It("keeps a second record of the same resource whose own cleanup failed", func() {
		m := newTemplateMachine("demo", `  install:
    - id: db
      order: 10
      plugin: {name: tool-demo, command: provision, args: [db]}
      resources: [{type: container, name: db, external_id: db}]
    - id: db-extra
      order: 20
      plugin: {name: tool-demo, command: provision, args: [extra]}
      resources: [{type: container, name: db, external_id: db, metadata: {removal: {command: teardown, args: [extra]}}}]
  remove:
`+recordedOnly)
		Expect(m.install()).To(Succeed())
		m.failOnly("teardown extra")
		Expect(m.remove(templateLifecycleOptions{})).To(HaveOccurred())
		Expect(m.recorded()).To(Equal([]string{"db"}))
		m.failOnly()
		Expect(m.remove(templateLifecycleOptions{})).To(Succeed())
		m.expectRecordMatches()
	})

	DescribeTable("records work that finished just as the run was canceled", func(action templates.LifecycleAction, want ...string) {
		m := newTemplateMachine("demo", fmt.Sprintf(install, "stop")+literalSteps)
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		run := func() error {
			return executeTemplateInstall(ctx, m.template, templateInstallOptions{NonInteractive: true}, config.CrossPlatformSettings{}, nil)
		}
		on := "provision db db-data"
		if action == templates.LifecycleRemove {
			Expect(m.install()).To(Succeed())
			on = "uninstall db"
			run = func() error {
				return executeTemplateLifecycle(ctx, m.template, action, templateLifecycleOptions{NonInteractive: true}, config.CrossPlatformSettings{}, nil)
			}
		}
		interrupted := cancelingPlugin{machinePlugin: m.plugin, on: on, cancel: cancel, finish: true}
		templateInstallPluginExecutorResolver = func(pluginBootstrapProvider, bool) (templateexec.PluginExecutor, error) { return interrupted, nil }
		templatePluginExecutorResolver = func(pluginBootstrapProvider) (templateexec.PluginExecutor, error) { return interrupted, nil }
		Expect(run()).To(MatchError(context.Canceled))
		Expect(m.lastRun(action).Status).To(Equal(state.RunStatusCanceled))
		m.expectRecordMatches(want...)
	},
		Entry("install", templates.LifecycleInstall, "db", "db-data"),
		Entry("remove", templates.LifecycleRemove, "cache", "db-data", "metrics"),
	)

	It("records what a canceled removal had already removed", func() {
		m := newTemplateMachine("demo", fmt.Sprintf(install, "stop")+literalSteps)
		Expect(m.install()).To(Succeed())
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		interrupting := cancelingPlugin{machinePlugin: m.plugin, on: "uninstall db-data", cancel: cancel}
		templatePluginExecutorResolver = func(pluginBootstrapProvider) (templateexec.PluginExecutor, error) { return interrupting, nil }
		err := executeTemplateLifecycle(ctx, m.template, templates.LifecycleRemove, templateLifecycleOptions{NonInteractive: true}, config.CrossPlatformSettings{}, nil)
		Expect(errors.Is(err, context.Canceled)).To(BeTrue(), "%v", err)
		m.expectRecordMatches("cache", "db-data", "metrics")
	})

	Context("when a rollback puts a removed file back", func() {
		var m *templateMachine
		var file, gone string
		states := func() map[string]state.ResourceState {
			GinkgoHelper()
			result := map[string]state.ResourceState{}
			m.inStore(func(store state.StateStore) {
				resources, err := store.ListResourcesByRun(context.Background(), m.lastRunIn(store, templates.LifecycleInstall))
				Expect(err).NotTo(HaveOccurred())
				for _, resource := range resources {
					result[resource.StepID] = resource.CurrentState
				}
			})
			return result
		}
		setup := func(onError string) {
			GinkgoHelper()
			dir := GinkgoT().TempDir()
			file, gone = filepath.ToSlash(filepath.Join(dir, "file.txt")), filepath.ToSlash(filepath.Join(dir, "gone.txt"))
			m = newTemplateMachine("files", fmt.Sprintf(`  install:
    - id: file
      order: 10
      file: {operation: write, destination: %[1]q, content: x}
      resources: [{type: file, name: file, external_id: %[1]q}]
    - id: gone
      order: 20
      file: {operation: write, destination: %[2]q, content: x}
      resources: [{type: file, name: gone, external_id: %[2]q}]
    - id: tool
      order: 30
      plugin: {name: tool-demo, command: provision, args: [tool]}
      resources: [{type: tool, name: tool, external_id: tool}]
    - id: last
      order: 40
      plugin: {name: tool-demo, command: provision, args: [last]}
      resources: [{type: tool, name: last, external_id: last}]
  remove:
    - id: rm-file
      order: 10
      file: {operation: remove, destination: %[1]q}
    - id: rm-gone
      order: 20
      file: {operation: remove, destination: %[2]q}
    - id: rm-tool
      order: 30
      plugin: {name: tool-demo, command: uninstall, args: [tool]}
    - id: rm-last
      order: 40
      on_error: %[3]s
      plugin: {name: tool-demo, command: uninstall, args: [last]}
`, file, gone, onError))
			Expect(m.install()).To(Succeed())
			// The user already deleted this one, so rolling back restores nothing.
			Expect(os.Remove(gone)).To(Succeed())
		}

		It("leaves out the steps an automatic rollback undid (#1277)", func() {
			setup("rollback")
			m.failOnly("uninstall last")
			Expect(m.remove(templateLifecycleOptions{})).To(HaveOccurred())
			Expect(file).To(BeAnExistingFile())
			Expect(gone).NotTo(BeAnExistingFile())
			Expect(states()).To(Equal(map[string]state.ResourceState{
				"file": state.ResourceStatePresent, "gone": state.ResourceStateRemoved,
				"tool": state.ResourceStateRemoved, "last": state.ResourceStatePresent,
			}))
			m.failOnly()
			Expect(m.remove(templateLifecycleOptions{})).To(Succeed())
			Expect(file).NotTo(BeAnExistingFile())
			Expect(states()).To(HaveEach(state.ResourceStateRemoved))
		})

		It("keeps a file recorded as removed when the rollback couldn't restore it", func() {
			setup("rollback")
			backups := filepath.Join(filepath.Dir(viper.GetString(state.DBPathConfigKey)), "lifecycle-backups")
			templatePluginExecutorResolver = func(pluginBootstrapProvider) (templateexec.PluginExecutor, error) {
				return hookedPlugin{m.plugin, func() { Expect(os.RemoveAll(backups)).To(Succeed()) }}, nil
			}
			m.failOnly("uninstall last")
			Expect(m.remove(templateLifecycleOptions{})).To(HaveOccurred())
			Expect(file).NotTo(BeAnExistingFile())
			Expect(states()).To(HaveKeyWithValue("file", state.ResourceStateRemoved))
		})

		DescribeTable("records them as present again after devex rollback --run", func(failure string, want map[string]state.ResourceState) {
			setup("stop")
			m.failOnly(failure)
			err := m.remove(templateLifecycleOptions{})
			Expect(err != nil).To(Equal(failure != ""))
			Expect(file).NotTo(BeAnExistingFile())
			Expect(states()).To(HaveKeyWithValue("file", state.ResourceStateRemoved))

			rollback := func(removal string, dryRun bool) {
				GinkgoHelper()
				viper.Set("dry-run", dryRun)
				defer viper.Set("dry-run", false)
				cmd := NewRollbackCmd(mocks.NewMockRepository(), config.CrossPlatformSettings{})
				cmd.SetOut(&bytes.Buffer{})
				cmd.SetArgs([]string{"--run", removal})
				Expect(cmd.Execute()).To(Succeed())
			}
			removal := m.lastRun(templates.LifecycleRemove).ID
			rollback(removal, true)
			Expect(states()).To(HaveKeyWithValue("file", state.ResourceStateRemoved))
			rollback(removal, false)
			Expect(file).To(BeAnExistingFile())
			Expect(states()).To(Equal(want))

			// A second rollback of the same run restores nothing, so a later
			// removal stays recorded.
			m.failOnly()
			Expect(m.remove(templateLifecycleOptions{})).To(Succeed())
			rollback(removal, false)
			Expect(file).NotTo(BeAnExistingFile())
			Expect(states()).To(HaveEach(state.ResourceStateRemoved))
		},
			Entry("of a removal that failed", "uninstall last", map[string]state.ResourceState{
				"file": state.ResourceStatePresent, "gone": state.ResourceStateRemoved,
				"tool": state.ResourceStateRemoved, "last": state.ResourceStatePresent,
			}),
			Entry("of a removal that succeeded", "", map[string]state.ResourceState{
				"file": state.ResourceStatePresent, "gone": state.ResourceStateRemoved,
				"tool": state.ResourceStateRemoved, "last": state.ResourceStateRemoved,
			}),
		)
	})
})

// hookedPlugin runs before ahead of every call.
type hookedPlugin struct {
	*machinePlugin
	before func()
}

func (h hookedPlugin) RunPlugin(ctx context.Context, name string, req sdk.Request, opts templateexec.PluginExecOptions) (sdk.Response, error) {
	h.before()
	return h.machinePlugin.RunPlugin(ctx, name, req, opts)
}

// cancelingPlugin cancels the run at one call, as Ctrl+C does, and makes that
// call only when finish is set.
type cancelingPlugin struct {
	*machinePlugin
	on     string
	cancel context.CancelFunc
	finish bool
}

func (c cancelingPlugin) RunPlugin(ctx context.Context, name string, req sdk.Request, opts templateexec.PluginExecOptions) (sdk.Response, error) {
	names, err := itemNames(req)
	if err == nil && strings.Join(append([]string{req.Command}, names...), " ") == c.on {
		c.cancel()
		if !c.finish {
			return sdk.Response{}, ctx.Err()
		}
	}
	return c.machinePlugin.RunPlugin(ctx, name, req, opts)
}

func (m *templateMachine) lastRunIn(store state.StateStore, action templates.LifecycleAction) string {
	GinkgoHelper()
	runs, err := store.ListRuns(context.Background(), state.RunFilter{TemplateID: m.id, Action: action})
	Expect(err).NotTo(HaveOccurred())
	Expect(runs).NotTo(BeEmpty())
	return slices.MaxFunc(runs, func(a, b state.TemplateRun) int { return a.StartedAt.Compare(b.StartedAt) }).ID
}

var _ = Describe("Resuming after a required tool was removed (#1283)", func() {
	option := func(provider, name string) []types.InstallOption {
		return []types.InstallOption{{Provider: provider, Config: map[string]any{"packages": []string{name}}}}
	}
	settings := config.CrossPlatformSettings{ApplicationOverrides: []types.CrossPlatformApp{
		{Name: "devex-spec-tool", Install: []types.InstallOption{{
			Provider: "apt",
			Verify:   types.Verify{Binary: "devex-spec-alias"},
			Config:   map[string]any{"packages": []string{"devex-spec-tool"}},
		}}},
		{Name: "devex-spec-app", DependsOn: []string{"devex-spec-tool"}, Install: option("apt", "devex-spec-app")},
	}}
	const last = `    - id: last
      order: 90
      plugin: {name: tool-demo, command: provision, args: [last]}
`

	// interrupted runs a template whose last step fails, on a host with the
	// given commands, and returns the failed run's ID.
	interrupted := func(m *templateMachine, commands map[string]bool) string {
		GinkgoHelper()
		DeferCleanup(types.PinCatalogOSForTesting("linux"))
		m.lookPath = func(name string) (string, error) {
			if commands[name] {
				return "/usr/bin/" + name, nil
			}
			return "", exec.ErrNotFound
		}
		planner := newTemplatePlanner(templates.NewTemplateManager(GinkgoT().TempDir()), settings, nil, nil)
		planner.LookPath = m.lookPath
		plan, err := planner.Plan(context.Background(), m.template, templates.PlanOptions{Action: templates.LifecycleInstall, InputOptions: templates.InputResolverOptions{NonInteractive: true}})
		Expect(err).NotTo(HaveOccurred())
		m.failOnly("provision last")
		m.inStore(func(store state.StateStore) {
			_, err := templateexec.NewExecutionRuntime(store, m.plugin).Execute(context.Background(), *plan, templateexec.ExecuteOptions{Concurrency: 1, Source: m.template})
			Expect(err).To(MatchError(ContainSubstring("simulated failure")))
		})
		m.failOnly()
		return plan.ID
	}

	DescribeTable("checks the tools of the steps that will run again",
		func(steps string, before, after []string, refusal string) {
			m := newTemplateMachine("tools", "  install:\n"+steps+last)
			commands := map[string]bool{}
			for _, name := range before {
				commands[name] = true
			}
			run := interrupted(m, commands)
			clear(commands)
			for _, name := range after {
				commands[name] = true
			}
			err := m.resume(run, settings)
			if refusal == "" {
				Expect(err).NotTo(HaveOccurred())
				Expect(m.plugin.calls).To(ContainElement("provision last"))
				return
			}
			Expect(err).To(MatchError(And(ContainSubstring(refusal), ContainSubstring("start a new install instead of resuming"))))
			Expect(m.plugin.calls).To(BeEmpty())
		},
		Entry("refuses when a step needs a removed tool", `    - {id: app, order: 10, app: {ref: devex-spec-app}}
`, []string{"devex-spec-tool"}, nil, "step app would run again but needs step requires-devex-spec-tool"),
		Entry("resumes when the tool is still there", `    - {id: app, order: 10, app: {ref: devex-spec-app}}
`, []string{"devex-spec-tool"}, []string{"devex-spec-tool"}, ""),
		Entry("resumes when the tool is now there under its other command name", `    - {id: app, order: 10, app: {ref: devex-spec-app}}
`, []string{"devex-spec-tool"}, []string{"devex-spec-alias"}, ""),
		Entry("resumes when only a finished idempotent step needed it", `    - {id: app, order: 10, idempotent: true, app: {ref: devex-spec-app}}
`, []string{"devex-spec-tool"}, nil, ""),
		Entry("refuses when the step needs it through a finished step", `    - {id: app, order: 10, idempotent: true, app: {ref: devex-spec-app}}
    - {id: use, order: 20, depends_on: [app], plugin: {name: tool-demo, command: status, args: [x]}}
`, []string{"devex-spec-tool"}, nil, "step use would run again but needs step requires-devex-spec-tool"),
		Entry("refuses when the template's own step installs the tool", `    - {id: engine, order: 10, if: '!command_exists("engine")', plugin: {name: tool-demo, command: provision, args: [engine]}}
    - {id: use, order: 20, depends_on: [engine], plugin: {name: tool-demo, command: status, args: [x]}}
`, []string{"engine"}, nil, "step use would run again but needs step engine"),
		Entry("resumes when a command appeared, even if that adds a step", `    - {id: configure, order: 10, if: 'command_exists("engine")', plugin: {name: tool-demo, command: status, args: [engine]}}
    - {id: use, order: 20, depends_on: [configure], plugin: {name: tool-demo, command: status, args: [x]}}
`, nil, []string{"engine"}, ""),
	)
})

var _ = Describe("Resuming after a tool the run installed was removed (#1502)", func() {
	const last = `    - id: last
      order: 90
      plugin: {name: tool-demo, command: provision, args: [last]}
`
	app := func(name, binary string, dependsOn ...string) types.CrossPlatformApp {
		return types.CrossPlatformApp{Name: name, DependsOn: dependsOn, Install: []types.InstallOption{{
			Provider: "apt",
			Verify:   types.Verify{Binary: binary},
			Config:   map[string]any{"packages": []string{name}},
		}}}
	}
	settings := config.CrossPlatformSettings{ApplicationOverrides: []types.CrossPlatformApp{
		app("devex-spec-tool", "devex-spec-tool-cmd"),
		app("devex-spec-app", "", "devex-spec-tool"),
		app("devex-spec-library", ""),
		app("devex-spec-reader", "", "devex-spec-library"),
	}}

	DescribeTable("installs it again only when it is gone and still needed",
		func(steps string, commands []string, present map[string]bool, want ...string) {
			DeferCleanup(types.PinCatalogOSForTesting("linux"))
			m := newTemplateMachine("gone", "  install:\n"+steps+last)
			m.failOnly("provision last")
			err := executeTemplateInstall(context.Background(), m.template, templateInstallOptions{NonInteractive: true}, settings, nil)
			Expect(err).To(MatchError(ContainSubstring("simulated failure")))
			m.failOnly()

			m.lookPath = func(name string) (string, error) {
				if slices.Contains(commands, name) {
					return "/usr/bin/" + name, nil
				}
				return "", exec.ErrNotFound
			}
			// present is what the package manager answers; nil means it can't.
			DeferCleanup(installers.SetProviderRequestRunnerForTesting(func(_ context.Context, _ string, req sdk.Request) (sdk.Response, error) {
				if req.Command != sdk.CommandIsInstalled || present == nil {
					return sdk.Response{}, errors.New("can't tell")
				}
				var response sdk.Response
				for _, item := range must(itemNames(req)) {
					status := sdk.StatusNotInstalled
					if present[item] {
						status = sdk.StatusInstalled
					}
					response.Results = append(response.Results, sdk.Result{Item: item, Status: status})
				}
				return response, nil
			}))

			run := m.lastRun(templates.LifecycleInstall).ID
			Expect(m.resume(run, settings)).To(Succeed())
			Expect(m.plugin.calls).To(Equal(append(want, "provision last")))
		},
		Entry("a tool whose command is gone", `    - {id: app, order: 10, app: {ref: devex-spec-app}}
`, nil, nil, "install devex-spec-tool", "install devex-spec-app"),
		Entry("a tool the package manager no longer has", `    - {id: app, order: 10, app: {ref: devex-spec-reader}}
`, nil, map[string]bool{}, "install devex-spec-library", "install devex-spec-reader"),
		Entry("not a tool that is still there", `    - {id: app, order: 10, app: {ref: devex-spec-app}}
`, []string{"devex-spec-tool-cmd"}, nil, "install devex-spec-app"),
		Entry("not a library that has no command", `    - {id: app, order: 10, app: {ref: devex-spec-reader}}
`, nil, nil, "install devex-spec-reader"),
		Entry("not a library the package manager still has", `    - {id: app, order: 10, app: {ref: devex-spec-reader}}
`, nil, map[string]bool{"devex-spec-library": true}, "install devex-spec-reader"),
		Entry("not a tool that only a finished step needed", `    - {id: app, order: 10, idempotent: true, app: {ref: devex-spec-app}}
`, nil, nil),
		Entry("a tool needed through a finished step", `    - {id: app, order: 10, idempotent: true, app: {ref: devex-spec-app}}
    - {id: use, order: 20, depends_on: [app], plugin: {name: tool-demo, command: status, args: [x]}}
`, nil, map[string]bool{"devex-spec-app": true}, "install devex-spec-tool", "status x"),
		Entry("a tool the template installs by reference", `    - {id: tool, order: 10, idempotent: true, app: {ref: devex-spec-tool}}
    - {id: use, order: 20, depends_on: [tool], plugin: {name: tool-demo, command: status, args: [x]}}
`, nil, nil, "install devex-spec-tool", "status x"),
		Entry("a command the template installs with a condition", `    - {id: engine, order: 10, idempotent: true, if: '!command_exists("engine")', plugin: {name: tool-demo, command: provision, args: [engine]}}
    - {id: use, order: 20, depends_on: [engine], plugin: {name: tool-demo, command: status, args: [x]}}
`, nil, nil, "provision engine", "status x"),
		Entry("not a step whose condition names no command", `    - {id: engine, order: 10, idempotent: true, plugin: {name: tool-demo, command: provision, args: [engine]}}
    - {id: use, order: 20, depends_on: [engine], plugin: {name: tool-demo, command: status, args: [x]}}
`, nil, nil, "status x"),
	)
})

var _ = Describe("Template dependencies DevEx already tracks (#1284)", func() {
	const template = `  install:
    - {id: app, order: 10, app: {ref: devex-spec-app}}
    - id: last
      order: 90
      plugin: {name: tool-demo, command: provision, args: [last]}
`
	var (
		settings config.CrossPlatformSettings
		repo     types.Repository
		m        *templateMachine
		present  bool
	)

	BeforeEach(func() {
		DeferCleanup(types.PinCatalogOSForTesting("linux"))
		apt := func(name string, dependsOn ...string) types.CrossPlatformApp {
			return types.CrossPlatformApp{Name: name, DependsOn: dependsOn, Install: []types.InstallOption{{
				Provider: "apt", Config: map[string]any{"packages": []string{name}},
			}}}
		}
		settings = config.CrossPlatformSettings{ApplicationOverrides: []types.CrossPlatformApp{
			apt("devex-spec-library"), apt("devex-spec-app", "devex-spec-library"),
		}}
		repo = mocks.NewMockRepository()
		present = true
		DeferCleanup(installers.SetProviderRequestRunnerForTesting(func(_ context.Context, _ string, req sdk.Request) (sdk.Response, error) {
			Expect(req.Command).To(Equal(sdk.CommandIsInstalled))
			status := sdk.StatusNotInstalled
			if present {
				status = sdk.StatusInstalled
			}
			return sdk.Response{Results: []sdk.Result{{Item: "devex-spec-library", Status: status}}}, nil
		}))
		m = newTemplateMachine("tracked", template)
	})

	plan := func() *templates.ExecutionPlan {
		GinkgoHelper()
		planner := newTemplatePlanner(templates.NewTemplateManager(GinkgoT().TempDir()), settings, repo, nil)
		planner.LookPath = m.lookPath
		result, err := planner.Plan(context.Background(), m.template, templates.PlanOptions{Action: templates.LifecycleInstall})
		Expect(err).NotTo(HaveOccurred())
		return result
	}
	ids := func(result *templates.ExecutionPlan) []string {
		out := make([]string, 0, len(result.Steps))
		for _, step := range result.Steps {
			out = append(out, step.ID)
		}
		return out
	}
	// interrupt runs the template until its last step fails and returns the run.
	interrupt := func() string {
		GinkgoHelper()
		m.failOnly("provision last")
		err := executeTemplateInstall(context.Background(), m.template, templateInstallOptions{NonInteractive: true, Repo: repo}, settings, nil)
		Expect(err).To(MatchError(ContainSubstring("simulated failure")))
		m.failOnly()
		return m.lastRun(templates.LifecycleInstall).ID
	}
	resume := func(run string) error {
		cmd := newRunsResumeCmd(repo, settings, func() *bootstrap.PluginBootstrap { return &bootstrap.PluginBootstrap{} })
		cmd.SilenceUsage, cmd.SilenceErrors = true, true
		cmd.SetOut(&bytes.Buffer{})
		cmd.SetErr(&bytes.Buffer{})
		cmd.SetArgs([]string{run})
		return cmd.Execute()
	}

	It("leaves out a tracked dependency, but not one that is untracked, gone or half installed", func() {
		withLibrary := []string{"requires-devex-spec-library", "app", "last"}
		Expect(ids(plan())).To(Equal(withLibrary))

		Expect(repo.AddApp("devex-spec-library")).To(Succeed())
		tracked := plan()
		Expect(ids(tracked)).To(Equal([]string{"app", "last"}))
		Expect(tracked.SkippedSteps).To(ConsistOf(templates.SkippedStep{ID: "requires-devex-spec-library", Reason: "devex-spec-library is already installed"}))
		Expect(tracked.AppProbes).To(Equal(map[string]bool{"devex-spec-library": true}))

		present = false
		Expect(ids(plan())).To(Equal(withLibrary))

		present = true
		Expect(tui.RecordLifecycle(repo, "devex-spec-library", false)).To(Succeed())
		Expect(ids(plan())).To(Equal(withLibrary))
		// A command on PATH doesn't show that the install finished either.
		m.lookPath = func(name string) (string, error) { return "/usr/bin/" + name, nil }
		Expect(ids(plan())).To(Equal(withLibrary))
		Expect(tui.RecordLifecycle(repo, "devex-spec-library", true)).To(Succeed())
		Expect(ids(plan())).To(Equal([]string{"app", "last"}))
	})

	It("resumes with the recorded answer after the app was tracked during the run", func() {
		run := interrupt()
		Expect(m.lastRun(templates.LifecycleInstall).AppProbes).To(Equal(map[string]bool{"devex-spec-library": false}))
		Expect(repo.AddApp("devex-spec-library")).To(Succeed())
		Expect(resume(run)).To(Succeed())
		Expect(m.plugin.calls).To(ContainElement("provision last"))
		Expect(m.lastRun(templates.LifecycleInstall).AppProbes).To(Equal(map[string]bool{"devex-spec-library": false}))
	})

	It("refuses to resume when the tracked app is gone", func() {
		Expect(repo.AddApp("devex-spec-library")).To(Succeed())
		run := interrupt()
		Expect(m.lastRun(templates.LifecycleInstall).AppProbes).To(Equal(map[string]bool{"devex-spec-library": true}))
		present = false
		Expect(resume(run)).To(MatchError(ContainSubstring("step app would run again but needs step requires-devex-spec-library")))
		Expect(m.plugin.calls).To(BeEmpty())
		present = true
		Expect(resume(run)).To(Succeed())
	})
})
