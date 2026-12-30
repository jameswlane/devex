package commands

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"github.com/spf13/viper"

	"github.com/jameswlane/devex/apps/cli/internal/config"
	"github.com/jameswlane/devex/apps/cli/internal/mocks"
	"github.com/jameswlane/devex/apps/cli/internal/pluginschema"
	"github.com/jameswlane/devex/apps/cli/internal/state"
	"github.com/jameswlane/devex/apps/cli/internal/templateexec"
	"github.com/jameswlane/devex/apps/cli/internal/templates"
	sdk "github.com/jameswlane/devex/packages/plugin-sdk"
)

var _ = Describe("A template's own remove step", func() {
	const failing = "clean last"
	// last fails in the first attempt, so that a retry has something to do.
	const last = `    - id: last
      order: 90
      plugin: {name: tool-demo, command: clean, args: [last]}
`

	DescribeTable("counts only for the resources it removes (#1513)", func(install, remove string, calls ...string) {
		m := newTemplateMachine("shared", "  install:\n"+install+"  remove:\n"+remove+last)
		Expect(m.install()).To(Succeed())

		m.failOnly(failing)
		Expect(m.remove(templateLifecycleOptions{})).To(MatchError(ContainSubstring(failing)))
		m.failOnly()
		Expect(m.remove(templateLifecycleOptions{})).To(Succeed())
		Expect(m.plugin.calls).To(Equal(append([]string{failing}, calls...)))
		Expect(m.plugin.present).To(BeEmpty(), "what the plugin left on the machine")
		Expect(m.recorded()).To(BeEmpty(), "what the state store records as present")
	},
		Entry("when it declares a resource of another type", `    - id: app
      order: 10
      plugin: {name: tool-demo, command: provision, args: [demo]}
      resources: [{type: app, name: demo, external_id: demo, metadata: {removal: {command: uninstall, args: [demo]}}}]
    - id: helper
      order: 20
      plugin: {name: tool-demo, command: provision, args: [demo-helper]}
      resources: [{type: helper, name: demo-helper, external_id: demo, metadata: {removal: {command: uninstall, args: [demo-helper]}}}]
`, `    - id: rm-app
      plugin: {name: tool-demo, command: uninstall, args: [demo]}
      resources: [{type: app, name: demo, external_id: demo}]
`, "uninstall demo-helper"),
		Entry("when only its argument names the shared external ID", `    - id: db
      plugin: {name: tool-demo, command: provision, args: [db, db-data]}
      resources:
        - {type: container, name: db, external_id: db, metadata: {removal: {command: uninstall, args: [db]}}}
        - {type: volume, name: db-data, external_id: db, metadata: {removal: {command: uninstall, args: [db-data, --container=db]}}}
`, `    - id: rm-db
      plugin: {name: tool-demo, command: uninstall, args: [db]}
`, "uninstall db-data"),
		Entry("when resources of one type share the external ID", `    - id: db
      plugin: {name: tool-demo, command: provision, args: [db, db-copy]}
      resources:
        - {type: container, name: db, external_id: db, metadata: {removal: {command: uninstall, args: [db]}}}
        - {type: container, name: db-copy, external_id: db, metadata: {removal: {command: uninstall, args: [db-copy]}}}
`, `    - id: rm-db
      plugin: {name: tool-demo, command: uninstall, args: [db]}
      resources: [{type: container, name: db, external_id: db}]
`, "uninstall db-copy"),
		Entry("when it has the install step's ID and declares one of its resources", `    - id: db
      plugin: {name: tool-demo, command: provision, args: [db, db-data]}
      resources:
        - {type: container, name: db, external_id: db}
        - {type: container, name: db-data, external_id: db-data}
`, `    - id: db
      plugin: {name: tool-demo, command: uninstall, args: [db]}
      resources: [{type: container, name: db, external_id: db}]
`, "uninstall db-data"),
	)

	It("removes a resource once when its removal cleans up all that share its external ID", func() {
		m := newTemplateMachine("shared", `  install:
    - id: db
      plugin: {name: tool-demo, command: provision, args: [db]}
      resources: [{type: container, name: db, external_id: db}, {type: service, name: db-service, external_id: db}]
  remove:
    - id: rm-db
      plugin: {name: tool-demo, command: uninstall, args: [db]}
`)
		Expect(m.install()).To(Succeed())
		m.failOnly()
		Expect(m.remove(templateLifecycleOptions{})).To(Succeed())
		Expect(m.plugin.calls).To(Equal([]string{"uninstall db"}))
		m.expectRecordMatches()
	})

	It("tells recorded removals apart that differ only in a flag", func() {
		m := newTemplateMachine("shared", `  install:
    - id: apps
      plugin: {name: tool-demo, command: provision, args: [demo]}
      resources:
        - {type: formula, name: demo, external_id: demo, metadata: {removal: {command: uninstall, args: [demo]}}}
        - {type: cask, name: demo, external_id: demo, metadata: {removal: {command: uninstall, args: [--cask, demo]}}}
  remove:
    - id: rm-demo
      plugin: {name: tool-demo, command: uninstall, args: [demo]}
`)
		Expect(m.install()).To(Succeed())
		m.failOnly()
		// The plugin sees only names, so one demo has to be there for each call.
		plugin := hookedPlugin{machinePlugin: m.plugin, before: func() { m.plugin.present["demo"] = true }}
		templatePluginExecutorResolver = func(pluginBootstrapProvider) (templateexec.PluginExecutor, error) { return plugin, nil }
		Expect(m.remove(templateLifecycleOptions{})).To(Succeed())
		Expect(m.plugin.calls).To(Equal([]string{"uninstall demo", "uninstall demo"}))
		Expect(m.recorded()).To(BeEmpty())
	})

	It("names the resource it can't tell apart instead of calling it removed", func() {
		m := newTemplateMachine("shared", `  install:
    - id: files
      group: {}
      resources: [{type: app, name: demo, external_id: demo}, {type: helper, name: demo-helper, external_id: demo}]
  remove:
    - id: rm-demo
      plugin: {name: tool-demo, command: uninstall, args: [demo]}
`)
		Expect(m.install()).To(Succeed())
		Expect(m.remove(templateLifecycleOptions{})).To(MatchError(ContainSubstring("does not include removal hints")))
	})

	It("fills in the recorded removal's arguments (#1514)", func() {
		m := newTemplateMachine("hint", `  install:
    - id: app
      plugin: {name: tool-demo, command: provision, args: [demo]}
      resources: [{type: app, name: app, external_id: "{{ inputs.app }}", metadata: {removal: {command: uninstall, args: ["{{ inputs.app }}"]}}}]
  remove:
    - {id: note, plugin: {name: tool-demo, command: status, args: [note]}}
inputs: {app: {type: text, prompt: app, required: true}}
`)
		m.answers = []string{"app=demo"}
		Expect(m.install()).To(Succeed())
		Expect(m.remove(templateLifecycleOptions{})).To(Succeed())
		m.expectRecordMatches()
	})
})

var _ = Describe("Removing a template with sensitive answers (#1512)", func() {
	const inputs = "inputs: {one: {type: text, prompt: one, sensitive: true, required: true}, two: {type: text, prompt: two, sensitive: true, required: true}}\n"
	const apps = `  install:
    - id: apps
      plugin: {name: tool-demo, command: provision, args: [demo, helper]}
      resources: [{type: app, name: demo, external_id: demo}, {type: app, name: helper, external_id: helper}]
`
	machine := func(lifecycle string) *templateMachine {
		GinkgoHelper()
		m := newTemplateMachine("private", lifecycle+inputs)
		m.answers = []string{"one=S3cretOne", "two=S3cretTwo"}
		return m
	}
	expectNoAnswer := func() {
		GinkgoHelper()
		path := viper.GetString(state.DBPathConfigKey)
		data, err := fs.ReadFile(os.DirFS(filepath.Dir(path)), filepath.Base(path))
		Expect(err).NotTo(HaveOccurred())
		Expect(bytes.Contains(data, []byte("S3cret"))).To(BeFalse(), "the database contains a sensitive answer")
	}

	DescribeTable("records and retries each step whose ID contains an answer", func(failure string, left []string, retried ...string) {
		m := machine(apps + `  remove:
    - id: rm-S3cretOne
      order: 10
      plugin: {name: tool-demo, command: uninstall, args: [demo]}
    - id: rm-S3cretTwo
      order: 20
      on_error: continue
      plugin: {name: tool-demo, command: uninstall, args: [helper]}
    - id: last
      order: 30
      depends_on: [rm-S3cretOne]
      plugin: {name: tool-demo, command: clean, args: [last]}
`)
		Expect(m.install()).To(Succeed())
		m.failOnly(failure)
		_ = m.remove(templateLifecycleOptions{})
		m.expectRecordMatches(left...)
		expectNoAnswer()

		m.failOnly()
		Expect(m.remove(templateLifecycleOptions{})).To(Succeed())
		Expect(m.plugin.calls).To(Equal(retried))
		m.expectRecordMatches()
		expectNoAnswer()
	},
		Entry("the first fails", "uninstall demo", []string{"demo", "helper"}, "uninstall demo", "uninstall helper", "clean last"),
		Entry("the second fails", "uninstall helper", []string{"helper"}, "uninstall helper"),
		Entry("a later step fails", "clean last", nil, "clean last"),
	)

	It("removes resources whose external IDs are answers, and only those", func() {
		m := machine(`  install:
    - id: apps
      plugin: {name: tool-demo, command: provision, args: ["{{ inputs.one }}", "{{ inputs.two }}"]}
      resources: [{type: app, name: app, external_id: "{{ inputs.one }}"}, {type: app, name: app, external_id: "{{ inputs.two }}"}]
  remove:
    - id: rm-one
      order: 10
      plugin: {name: tool-demo, command: uninstall, args: ["{{ inputs.one }}"]}
    - id: rm-two
      order: 20
      plugin: {name: tool-demo, command: uninstall, args: ["{{ inputs.two }}"]}
`)
		Expect(m.install()).To(Succeed())
		m.failOnly("uninstall S3cretTwo")
		Expect(m.remove(templateLifecycleOptions{})).To(HaveOccurred())
		Expect(m.recorded()).To(Equal([]string{"[REDACTED]"}))
		m.failOnly()
		Expect(m.remove(templateLifecycleOptions{})).To(Succeed())
		Expect(m.plugin.calls).To(Equal([]string{"uninstall S3cretTwo"}))
		m.expectRecordMatches()
		expectNoAnswer()
	})

	It("also marks the record an older version saved without a fingerprint", func() {
		m := machine(`  install:
    - id: app
      plugin: {name: tool-demo, command: provision, args: ["{{ inputs.one }}"]}
      resources: [{type: app, name: app, external_id: "{{ inputs.one }}"}]
  remove:
    - id: rm-app
      plugin: {name: tool-demo, command: uninstall, args: ["{{ inputs.one }}"]}
`)
		Expect(m.install()).To(Succeed())
		store, err := openTemplateStateStore()
		Expect(err).NotTo(HaveOccurred())
		resources, err := store.ListResourcesByTemplate(context.Background(), "private")
		Expect(err).NotTo(HaveOccurred())
		older := resources[0]
		older.ID, older.RunID, older.Metadata = "older-run-001-app-resource-001", "older-run", nil
		Expect(store.UpsertResource(context.Background(), older)).To(Succeed())
		Expect(store.Close()).To(Succeed())

		Expect(m.remove(templateLifecycleOptions{})).To(Succeed())
		Expect(m.recorded()).To(BeEmpty())
	})

	It("records only the files a later rollback put back as present", func() {
		dir := filepath.ToSlash(GinkgoT().TempDir())
		file := func(name, operation string) string {
			return fmt.Sprintf("file: {operation: %s, destination: %q, content: x}", operation, dir+"/"+name)
		}
		m := machine(fmt.Sprintf(`  install:
    - {id: a, order: 10, %s, resources: [{type: file, name: a, external_id: %q}]}
    - {id: b, order: 20, plugin: {name: tool-demo, command: provision, args: [b]}, resources: [{type: tool, name: b, external_id: b}]}
  remove:
    - {id: rm-S3cretOne, order: 10, plugin: {name: tool-demo, command: uninstall, args: [b]}}
    - {id: rm-S3cretTwo, order: 20, %s}
`, file("a", "write"), dir+"/a", file("a", "remove")))
		Expect(m.install()).To(Succeed())
		Expect(m.remove(templateLifecycleOptions{})).To(Succeed())
		Expect(m.recorded()).To(BeEmpty())

		cmd := NewRollbackCmd(mocks.NewMockRepository(), config.CrossPlatformSettings{})
		cmd.SetOut(&bytes.Buffer{})
		cmd.SetArgs([]string{"--run", m.lastRun(templates.LifecycleRemove).ID})
		Expect(cmd.Execute()).To(Succeed())
		Expect(filepath.Join(dir, "a")).To(BeAnExistingFile())
		Expect(m.recorded()).To(Equal([]string{dir + "/a"}))
	})

	It("doesn't repeat a finished step whose argument a plugin's schema marks secret", func() {
		m := newTemplateMachine("license", `  install:
    - id: app
      plugin: {name: tool-demo, command: provision, args: [app]}
      resources: [{type: app, name: app, external_id: app}]
  remove:
    - id: rm-Marked
      order: 10
      plugin: {name: tool-demo, command: uninstall, args: [app, --license=Marked]}
    - id: last
      order: 20
      plugin: {name: tool-demo, command: clean, args: [last]}
`)
		plugin := &schemaPlugin{machinePlugin: m.plugin}
		plugin.store = pluginschema.NewStore(GinkgoT().TempDir(), plugin)
		templatePluginExecutorResolver = func(pluginBootstrapProvider) (templateexec.PluginExecutor, error) { return plugin, nil }
		Expect(m.install()).To(Succeed())
		m.failOnly("clean last")
		Expect(m.remove(templateLifecycleOptions{})).To(HaveOccurred())
		saved, err := json.Marshal(m.lastRun(templates.LifecycleRemove))
		Expect(err).NotTo(HaveOccurred())
		Expect(string(saved)).To(ContainSubstring("--license=[REDACTED]"))
		Expect(string(saved)).NotTo(ContainSubstring("Marked"))
		m.failOnly()
		Expect(m.remove(templateLifecycleOptions{})).To(Succeed())
		Expect(m.plugin.calls).To(Equal([]string{"clean last"}))
	})
})

// schemaPlugin is a machinePlugin whose schema marks the license setting secret.
type schemaPlugin struct {
	*machinePlugin
	store *pluginschema.Store
}

func (p *schemaPlugin) Schemas() *pluginschema.Store { return p.store }

func (p *schemaPlugin) InstalledPlugins(context.Context) map[string]sdk.PluginMetadata {
	return map[string]sdk.PluginMetadata{"tool-demo": {PluginInfo: sdk.PluginInfo{Name: "tool-demo", Version: "1.0.0"}}}
}

func (p *schemaPlugin) RunInstalledPlugin(context.Context, string, sdk.Request, sdk.PluginRunOptions) (sdk.Response, error) {
	schema := json.RawMessage(`{"properties":{"settings":{"type":"object","properties":{"license":{"type":"string","x-devex-secret":true}}}}}`)
	return sdk.Response{Results: []sdk.Result{{Item: "schema", Status: sdk.StatusInstalled, Data: schema}}}, nil
}
