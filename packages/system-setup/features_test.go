package main

import (
	"encoding/json"
	"errors"
	"maps"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"

	sdk "github.com/jameswlane/devex/packages/plugin-sdk"
	"github.com/jameswlane/devex/packages/plugin-sdk/sdktest"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

const (
	sshServer    = "OpenSSH.Server~~~~0.0.1.0"
	sshAndShell  = "features:\n  capabilities:\n    OpenSSH.Server: true\n  services:\n    - sshd\n"
	telnetOn     = "features:\n  optional:\n    TelnetClient: true\n"
	restartFlag  = `{"restart_required":true}`
	featuresPath = "features"
)

// fakeFeatures answers the two features scripts from a model of Windows.
type fakeFeatures struct {
	*windowsHost
	states   map[string]string // features and capabilities by kind/name
	services map[string]featureNow
	restart  bool              // Windows waits for a restart
	pending  map[string]bool   // items that need a restart
	refuse   map[string]string // items Windows refuses, with its message
	along    map[string]string // features and capabilities that switch along with another one, by kind/name
	rule     bool              // the firewall rule of OpenSSH Server exists
	applied  []featureItem
}

func newFakeFeatures() *fakeFeatures {
	w := &fakeFeatures{
		windowsHost: newWindowsHost(),
		states: map[string]string{
			"feature/TelnetClient": "Disabled", "feature/VirtualMachinePlatform": "Disabled", "feature/SMB1Protocol": "Enabled",
			"capability/" + sshServer:                 "NotPresent",
			"capability/Language.OCR~~~en-US~0.0.1.0": "Installed", "capability/Language.OCR~~~nl-NL~0.0.1.0": "NotPresent",
		},
		services: map[string]featureNow{},
		pending:  map[string]bool{}, refuse: map[string]string{}, along: map[string]string{},
	}
	w.answer = func(script string, input []byte) ([]any, error) {
		if script == featuresInspectScript {
			return w.inspect(input), nil
		}
		Expect(script).To(Equal(featuresApplyScript))
		Expect(w.elevated).To(BeTrue(), "only an administrator can change features")
		return w.apply(input), nil
	}
	return w
}

func (w *fakeFeatures) inspect(input []byte) []any {
	var request struct {
		Elevated, Features, Capabilities bool
		Services, Rules                  []string
	}
	Expect(json.Unmarshal(input, &request)).To(Succeed())
	Expect(request.Elevated).To(Equal(w.elevated))
	lines := []any{map[string]any{"kind": "windows", "restart": w.restart}}
	for key, state := range w.states {
		kind, name, _ := strings.Cut(key, "/")
		if kind == kindFeature && !w.elevated {
			state = strings.TrimSuffix(strings.Replace(state, "EnablePending", "Enabled", 1), "Pending")
		}
		if kind == kindFeature && request.Features || kind == kindCapability && request.Capabilities && w.elevated {
			lines = append(lines, map[string]any{"kind": kind, "name": name, "state": state})
		}
	}
	for name, service := range w.services {
		for _, wanted := range request.Services {
			if strings.EqualFold(name, wanted) {
				lines = append(lines, map[string]any{"kind": kindService, "name": name, "start": service.Start, "running": service.Running})
			}
		}
	}
	for _, rule := range request.Rules {
		lines = append(lines, map[string]any{"kind": kindFirewall, "name": rule, "state": w.ruleState()})
	}
	return lines
}

func (w *fakeFeatures) ruleState() string {
	if w.rule {
		return "Present"
	}
	return "Absent"
}

// snapshot returns the state of everything as the apply script reports it.
func (w *fakeFeatures) snapshot() map[string]any {
	all := map[string]any{"firewall/" + sshFirewallRule: map[string]any{"state": w.ruleState()}}
	for key, state := range w.states {
		all[key] = map[string]any{"state": state}
	}
	for name, service := range w.services {
		all["service/"+name] = map[string]any{"start": service.Start, "running": service.Running}
	}
	return all
}

func (w *fakeFeatures) apply(input []byte) []any {
	var request struct {
		Items []featureItem
		Rules []string
	}
	Expect(json.Unmarshal(input, &request)).To(Succeed())
	before := w.snapshot()
	problems := map[string]string{}
	for range 2 { // the second round finds what the first one made possible
		for _, item := range request.Items {
			w.change(item, problems)
		}
	}
	after := w.snapshot()
	if len(request.Rules) == 0 { // the script only reads the rules that it gets
		delete(before, "firewall/"+sshFirewallRule)
		delete(after, "firewall/"+sshFirewallRule)
	}
	lines := make([]any, 0, len(request.Items))
	named := map[string]bool{}
	for _, item := range request.Items {
		key := item.Kind + "/" + item.Name
		named[key] = true
		lines = append(lines, map[string]any{
			"kind": item.Kind, "name": item.Name, "error": problems[key], "before": before[key], "after": after[key],
			"missing": after[key] == nil, "restart": w.pending[item.Name],
		})
	}
	leaves := w.pending[sshServer] && slices.ContainsFunc(request.Items, func(item featureItem) bool { return item.isSSH() && item.State == stateOff })
	for _, key := range slices.Sorted(maps.Keys(before)) {
		kind, name, _ := strings.Cut(key, "/")
		if key == "service/sshd" && leaves {
			lines = append(lines, map[string]any{"kind": kind, "name": name, "side": true, "leaves": true, "before": before[key], "after": after[key]})
			continue
		}
		if !named[key] && (kind == kindFirewall || !reflect.DeepEqual(before[key], after[key])) {
			lines = append(lines, map[string]any{"kind": kind, "name": name, "side": true, "before": before[key], "after": after[key], "missing": after[key] == nil})
		}
	}
	return lines
}

func (w *fakeFeatures) change(item featureItem, problems map[string]string) {
	key := item.Kind + "/" + item.Name
	if problem, ok := w.refuse[item.Name]; ok {
		problems[key] = problem
		return
	}
	now := featureNow{Kind: item.Kind, Name: item.Name, State: w.states[key]}
	switch item.Kind {
	case kindService:
		service, ok := w.services[item.Name]
		if !ok {
			return
		}
		now.Start, now.Running = service.Start, service.Running
	case kindFirewall:
		now.State = w.ruleState()
	}
	if state, _, _ := now.item(); state == item {
		return
	}
	w.applied = append(w.applied, item)
	switch item.Kind {
	case kindService:
		w.services[item.Name] = featureNow{Start: item.Start, Running: item.Running}
		return
	case kindFirewall:
		w.rule = false
		return
	}
	w.states[key] = w.newState(item)
	if other, ok := w.along[item.Name]; ok {
		kind, _, _ := strings.Cut(other, "/")
		w.states[other] = w.newState(featureItem{Kind: kind, State: item.State})
	}
	if item.Name == sshServer && !w.pending[item.Name] {
		delete(w.services, "sshd")
		if item.State == stateOn {
			w.services["sshd"], w.rule = featureNow{Start: "Manual"}, true
		}
	}
}

func (w *fakeFeatures) newState(item featureItem) string {
	state := map[string]string{"feature/on": "Enabled", "feature/off": "Disabled", "capability/on": "Installed", "capability/off": "NotPresent"}[item.Kind+"/"+item.State]
	if w.pending[item.Name] {
		w.restart = true
		state = map[string]string{"feature/on": "EnablePending", "feature/off": "DisablePending", "capability/on": "InstallPending", "capability/off": "UninstallPending"}[item.Kind+"/"+item.State]
	}
	return state
}

func (w *fakeFeatures) record() featuresRecord {
	files := w.records(featuresPath)
	Expect(files).To(HaveLen(1))
	data, err := os.ReadFile(files[0])
	Expect(err).NotTo(HaveOccurred())
	var record featuresRecord
	Expect(json.Unmarshal(data, &record)).To(Succeed())
	return record
}

var _ = Describe("Windows optional features", func() {
	var windows *fakeFeatures

	BeforeEach(func() { windows = newFakeFeatures() })

	apply := func() (sdk.Response, string, error) {
		return windows.run(featuresPath, map[string]any{"apply": true})
	}

	DescribeTable("does nothing without items to manage", func(config string) {
		if config != "" {
			windows.writeConfig(config)
		}
		response, _, err := apply()
		Expect(err).NotTo(HaveOccurred())
		Expect(response.Results).To(HaveLen(1))
		Expect(statusOf(response, featuresPath)).To(Equal(sdk.StatusSkipped))
		Expect(windows.plans).To(BeEmpty())
		Expect(windows.records(featuresPath)).To(BeEmpty())
	},
		Entry("no file", ""),
		Entry("the shipped null section", "themes: null\nfeatures: null\n"),
		Entry("an empty section", "features: {}\n"),
	)

	It("is refused outside Windows and with arguments", func() {
		plugin := NewSystemSetupPlugin()
		plugin.goos = "linux"
		_, _, err := windows.runPlugin(plugin, sdktest.NewRequest(featuresPath).Build())
		Expect(err).To(MatchError(ContainSubstring("only available on Windows")))
		plugin.goos = "windows"
		_, _, err = windows.runPlugin(plugin, sdktest.NewRequest(featuresPath).Item(SystemItem{ID: "TelnetClient"}).Build())
		Expect(err).To(MatchError(ContainSubstring("no positional arguments")))
	})

	DescribeTable("refuses an unsafe or unclear configuration before it reads Windows", func(section, problem string) {
		windows.writeConfig("features:\n" + section)
		_, _, err := apply()
		Expect(err).To(MatchError(ContainSubstring(problem)))
		Expect(windows.plans).To(BeEmpty())
	},
		Entry("an unknown key", "  optionals:\n    TelnetClient: true\n", `unknown key "optionals"`),
		Entry("no value", "  optional:\n    TelnetClient:\n", "TelnetClient needs true or false"),
		Entry("a value that is not on or off", "  optional:\n    TelnetClient: maybe\n", "parse features section"),
		Entry("a wildcard", "  capabilities:\n    OpenSSH*: true\n", "wildcards are not supported"),
		Entry("an item listed twice", "  optional:\n    TelnetClient: true\n    telnetclient: false\n", "listed twice"),
		Entry("a service listed twice", "  services: [sshd, SSHD]\n", "listed twice"),
		Entry("a service without a name", "  services:\n    -\n    - sshd\n", "a services entry is empty"),
	)

	It("shows the exact plan in an administrator terminal and changes nothing", func() {
		windows.elevated = true
		windows.writeConfig(sshAndShell + "  optional:\n    TelnetClient: true\n    SMB1Protocol: true\n")
		response, output, err := windows.run(featuresPath, nil)
		Expect(err).NotTo(HaveOccurred())
		Expect(output).To(SatisfyAll(
			ContainSubstring("• TelnetClient: off → on"),
			ContainSubstring("✓ SMB1Protocol: on"),
			ContainSubstring("• "+sshServer+": off → on"),
			ContainSubstring("• sshd: not there yet → running, starts with Windows"),
			ContainSubstring("TCP port 22"),
			ContainSubstring("Windows Update"),
			ContainSubstring("Run as administrator and run: devex plugin run system-setup features --apply"),
		))
		Expect(statusOf(response, "TelnetClient")).To(Equal(sdk.StatusPlanned))
		Expect(statusOf(response, "SMB1Protocol")).To(Equal(sdk.StatusAlreadyInstalled))
		Expect(windows.plans).To(HaveLen(1))
		Expect(windows.applied).To(BeEmpty())
		Expect(windows.records(featuresPath)).To(BeEmpty())
	})

	It("says what a normal terminal can't see instead of guessing", func() {
		windows.writeConfig(sshAndShell)
		response, output, err := windows.run(featuresPath, nil)
		Expect(err).NotTo(HaveOccurred())
		Expect(output).To(ContainSubstring("OpenSSH.Server: → on, unless it already is (only an administrator terminal shows the current state)"))
		Expect(statusOf(response, "OpenSSH.Server")).To(Equal(sdk.StatusPlanned))
	})

	DescribeTable("lets a dry run win over --apply", func(build func(*sdktest.RequestBuilder) *sdktest.RequestBuilder) {
		windows.elevated = true
		windows.writeConfig(telnetOn)
		plugin := NewSystemSetupPlugin()
		plugin.goos = "windows"
		_, output, err := windows.runPlugin(plugin, build(sdktest.NewRequest(featuresPath)).Build())
		Expect(err).NotTo(HaveOccurred())
		Expect(output).To(ContainSubstring("Dry run: nothing was changed"))
		Expect(windows.applied).To(BeEmpty())
		Expect(windows.records(featuresPath)).To(BeEmpty())
	},
		Entry("as a flag", func(b *sdktest.RequestBuilder) *sdktest.RequestBuilder {
			return b.Settings(map[string]any{"apply": true, "dry_run": true})
		}),
		Entry("from the global option", func(b *sdktest.RequestBuilder) *sdktest.RequestBuilder {
			return b.Settings(map[string]any{"apply": true}).DryRun(true)
		}),
	)

	It("turns on OpenSSH Server with its service, records it, and restores it", func() {
		windows.elevated = true
		windows.writeConfig(sshAndShell + "  optional:\n    SMB1Protocol: true\n")
		response, output, err := apply()
		Expect(err).NotTo(HaveOccurred())
		Expect(windows.applied).To(Equal([]featureItem{
			{Kind: kindCapability, Name: sshServer, State: stateOn},
			{Kind: kindService, Name: "sshd", Start: serviceAuto, Running: true},
		}), "only what differs, and the service after the capability it comes with")
		Expect(statusOf(response, sshServer)).To(Equal(sdk.StatusInstalled))
		Expect(statusOf(response, "sshd")).To(Equal(sdk.StatusInstalled))
		Expect(output).To(ContainSubstring("✓ sshd: not there yet → running, starts with Windows"))
		Expect(statusOf(response, "SMB1Protocol")).To(Equal(sdk.StatusAlreadyInstalled))
		_, restart := response.ResultFor("restart")
		Expect(restart).To(BeFalse())
		Expect(statusOf(response, sshFirewallRule)).To(Equal(sdk.StatusInstalled))
		Expect(windows.record().Items).To(Equal([]featureItem{
			{Kind: kindCapability, Name: sshServer, State: stateOff},
			{Kind: kindFirewall, Name: sshFirewallRule, State: stateOff},
		}), "the service was not there before")
		file := windows.records(featuresPath)[0]
		Expect(output).To(ContainSubstring("--restore=" + powershellQuote(file)))

		By("changing nothing the second time")
		windows.applied = nil
		response, _, err = apply()
		Expect(err).NotTo(HaveOccurred())
		Expect(statusOf(response, sshServer)).To(Equal(sdk.StatusAlreadyInstalled))
		Expect(windows.applied).To(BeEmpty())
		Expect(windows.records(featuresPath)).To(HaveLen(1))

		By("previewing the restore")
		_, output, err = windows.run(featuresPath, map[string]any{"restore": file, "dry_run": true})
		Expect(err).NotTo(HaveOccurred())
		Expect(output).To(ContainSubstring(sshServer + ": on → off"))
		Expect(windows.applied).To(BeEmpty())

		By("undoing it in reverse order")
		response, _, err = windows.run(featuresPath, map[string]any{"restore": file})
		Expect(err).NotTo(HaveOccurred())
		Expect(windows.applied).To(Equal([]featureItem{
			{Kind: kindFirewall, Name: sshFirewallRule, State: stateOff},
			{Kind: kindCapability, Name: sshServer, State: stateOff},
		}))
		for _, item := range []string{sshServer, sshFirewallRule, "sshd"} {
			Expect(statusOf(response, item)).To(Equal(sdk.StatusRemoved), item)
		}
		Expect(windows.states).To(HaveKeyWithValue("capability/"+sshServer, "NotPresent"))
		Expect(windows.rule).To(BeFalse())

		By("finding nothing left to undo")
		windows.applied = nil
		response, _, err = windows.run(featuresPath, map[string]any{"restore": file})
		Expect(err).NotTo(HaveOccurred())
		Expect(statusOf(response, sshFirewallRule)).To(Equal(sdk.StatusAlreadyInstalled))
		Expect(windows.applied).To(BeEmpty())
	})

	It("records the service that goes away with OpenSSH Server, and restores both", func() {
		windows.elevated = true
		windows.states["capability/"+sshServer] = "Installed"
		windows.services["sshd"], windows.rule = featureNow{Start: serviceAuto, Running: true}, true
		windows.writeConfig("features:\n  capabilities:\n    OpenSSH.Server: false\n")
		response, output, err := apply()
		Expect(err).NotTo(HaveOccurred())
		Expect(output).To(SatisfyAll(
			ContainSubstring("Turning an item off also removes its services"),
			ContainSubstring("sshd: running, starts with Windows → removed (switched by Windows along with a listed item)"),
		))
		Expect(statusOf(response, "sshd")).To(Equal(sdk.StatusRemoved))
		Expect(windows.services).To(BeEmpty())

		restore := map[string]any{"restore": windows.records(featuresPath)[0]}
		response, _, err = windows.run(featuresPath, restore)
		Expect(err).NotTo(HaveOccurred())
		Expect(statusOf(response, sshServer)).To(Equal(sdk.StatusInstalled))
		Expect(windows.services).To(HaveKeyWithValue("sshd", featureNow{Start: serviceAuto, Running: true}))

		Expect(windows.rule).To(BeTrue(), "the rule was there before")

		By("skipping a service that is gone when nothing brings it back")
		windows.services = map[string]featureNow{}
		response, _, err = windows.run(featuresPath, restore)
		Expect(err).NotTo(HaveOccurred())
		Expect(statusOf(response, "sshd")).To(Equal(sdk.StatusSkipped))
	})

	It("records sshd when Windows removes it at the next restart", func() {
		windows.elevated = true
		windows.states["capability/"+sshServer] = "Installed"
		windows.services["sshd"], windows.rule = featureNow{Start: serviceAuto, Running: true}, true
		windows.pending[sshServer] = true
		windows.writeConfig("features:\n  capabilities:\n    OpenSSH.Server: false\n")
		response, output, err := apply()
		Expect(err).NotTo(HaveOccurred())
		Expect(output).To(ContainSubstring("⚠ sshd: running, starts with Windows → removed after a restart (restart needed)"))
		Expect(statusOf(response, "sshd")).To(Equal(sdk.StatusPlanned))
		Expect(statusOf(response, "restart")).To(Equal(sdk.StatusPlanned))
		Expect(windows.record().Items).To(ContainElement(featureItem{Kind: kindService, Name: "sshd", Start: serviceAuto, Running: true}))

		By("restoring it after the restart")
		windows.pending, windows.restart = map[string]bool{}, false
		windows.states["capability/"+sshServer], windows.services = "NotPresent", map[string]featureNow{}
		_, _, err = windows.run(featuresPath, map[string]any{"restore": windows.records(featuresPath)[0]})
		Expect(err).NotTo(HaveOccurred())
		Expect(windows.services).To(HaveKeyWithValue("sshd", featureNow{Start: serviceAuto, Running: true}))
	})

	It("does not open the firewall when it restores OpenSSH Server without its rule", func() {
		windows.elevated = true
		windows.states["capability/"+sshServer] = "Installed"
		windows.services["sshd"] = featureNow{Start: serviceAuto, Running: true}
		windows.writeConfig("features:\n  capabilities:\n    OpenSSH.Server: false\n")
		response, _, err := apply()
		Expect(err).NotTo(HaveOccurred())
		_, reported := response.ResultFor(sshFirewallRule)
		Expect(reported).To(BeFalse(), "the rule did not change")
		Expect(windows.record().Items).To(ContainElement(featureItem{Kind: kindFirewall, Name: sshFirewallRule, State: stateOff}))
		_, _, err = windows.run(featuresPath, map[string]any{"restore": windows.records(featuresPath)[0]})
		Expect(err).NotTo(HaveOccurred())
		Expect(windows.states).To(HaveKeyWithValue("capability/"+sshServer, "Installed"))
		Expect(windows.rule).To(BeFalse())
	})

	It("does not wait for a restart that can't bring the service", func() {
		windows.elevated = true
		windows.pending["SMB1Protocol"] = true
		windows.states["feature/VirtualMachinePlatform"] = "Disabled"
		windows.writeConfig("features:\n  optional:\n    SMB1Protocol: false\n    VirtualMachinePlatform: true\n  services: [sshd_typo]\n")
		response, _, err := apply()
		Expect(err).To(HaveOccurred())
		result, _ := response.ResultFor("sshd_typo")
		Expect(result.Status).To(Equal(sdk.StatusFailed))
		Expect(result.Error).To(Equal(noService))
	})

	It("reports a service that Windows started for a listed one, without recording it", func() {
		windows.elevated = true
		windows.writeConfig(telnetOn)
		answer := windows.answer
		windows.answer = func(script string, input []byte) ([]any, error) {
			lines, err := answer(script, input)
			if script == featuresApplyScript {
				lines = append(lines, map[string]any{"kind": kindService, "name": "RpcThing", "side": true,
					"before": map[string]any{"start": "Manual"}, "after": map[string]any{"start": "Manual", "running": true}})
			}
			return lines, err
		}
		response, _, err := apply()
		Expect(err).NotTo(HaveOccurred())
		Expect(statusOf(response, "RpcThing")).To(Equal(sdk.StatusInstalled))
		Expect(windows.record().Items).To(HaveLen(1))
	})

	It("reports a needed restart as its own result until Windows restarted", func() {
		windows.elevated = true
		windows.pending[sshServer], windows.pending["TelnetClient"] = true, true
		windows.writeConfig(sshAndShell + "  optional:\n    TelnetClient: true\n")
		expectRestart := func(response sdk.Response, output string, items ...string) {
			GinkgoHelper()
			for _, item := range append(items, "restart") {
				result, ok := response.ResultFor(item)
				Expect(ok).To(BeTrue(), item)
				Expect(result.Status).To(Equal(sdk.StatusPlanned), item)
				Expect(result.Data).To(MatchJSON(restartFlag), item)
			}
			Expect(output).To(ContainSubstring("DevEx never restarts Windows"))
		}
		response, output, err := apply()
		Expect(err).NotTo(HaveOccurred())
		expectRestart(response, output, "TelnetClient", sshServer, "sshd")
		Expect(output).NotTo(ContainSubstring("✓"))
		Expect(windows.record().Items).To(HaveLen(3), "the feature, the capability and the firewall rule that comes with it")

		By("repeating the command before the restart")
		windows.applied = nil
		response, output, err = apply()
		Expect(err).NotTo(HaveOccurred())
		expectRestart(response, output, "TelnetClient", sshServer, "sshd")
		Expect(windows.applied).To(BeEmpty())
		Expect(windows.records(featuresPath)).To(HaveLen(1))

		By("previewing it in a normal terminal, where the state only says on")
		windows.elevated = false
		windows.writeConfig(telnetOn)
		response, output, err = windows.run(featuresPath, nil)
		Expect(err).NotTo(HaveOccurred())
		expectRestart(response, output, "TelnetClient")
	})

	DescribeTable("names and records what Windows switches along", func(config, item, other string) {
		windows.elevated = true
		windows.states["capability/Language.Speech"], windows.states["capability/Language.Basic"] = "NotPresent", "NotPresent"
		windows.along[item] = other
		windows.writeConfig(config)
		response, output, err := apply()
		Expect(err).NotTo(HaveOccurred())
		kind, name, _ := strings.Cut(other, "/")
		Expect(statusOf(response, name)).To(Equal(sdk.StatusInstalled))
		Expect(output).To(ContainSubstring(name + ": off → on (switched by Windows along with a listed item)"))
		Expect(windows.record().Items).To(Equal([]featureItem{
			{Kind: kind, Name: item, State: stateOff}, {Kind: kind, Name: name, State: stateOff},
		}))
	},
		Entry("a feature", telnetOn, "TelnetClient", "feature/VirtualMachinePlatform"),
		Entry("a capability", "features:\n  capabilities:\n    Language.Speech: true\n", "Language.Speech", "capability/Language.Basic"),
	)

	It("records both when a configured feature goes off with the one it belongs to", func() {
		windows.elevated = true
		windows.states["feature/VirtualMachinePlatform"] = "Enabled"
		windows.along["SMB1Protocol"] = "feature/VirtualMachinePlatform"
		windows.writeConfig("features:\n  optional:\n    SMB1Protocol: false\n    VirtualMachinePlatform: false\n")
		response, _, err := apply()
		Expect(err).NotTo(HaveOccurred())
		Expect(statusOf(response, "VirtualMachinePlatform")).To(Equal(sdk.StatusRemoved))
		Expect(windows.record().Items).To(ConsistOf(
			featureItem{Kind: kindFeature, Name: "SMB1Protocol", State: stateOn},
			featureItem{Kind: kindFeature, Name: "VirtualMachinePlatform", State: stateOn},
		))
	})

	It("changes and writes nothing without administrator rights and says what to do", func() {
		windows.writeConfig(telnetOn)
		_, _, err := apply()
		Expect(err).To(MatchError(SatisfyAll(ContainSubstring("nothing was changed"), ContainSubstring("Run as administrator"), ContainSubstring("features --apply"))))
		Expect(windows.applied).To(BeEmpty())
		Expect(sdk.PathsForHome(windows.home).Backups()).NotTo(BeADirectory())
	})

	It("removes the record when Windows refuses to start the change", func() {
		windows.elevated = true
		windows.writeConfig(telnetOn)
		answer := windows.answer
		windows.answer = func(script string, input []byte) ([]any, error) {
			if script == featuresApplyScript {
				return nil, sdk.NewAuthorizationRequiredError("refused", nil)
			}
			return answer(script, input)
		}
		_, _, err := apply()
		Expect(err).To(MatchError(ContainSubstring("nothing was changed")))
		Expect(windows.records(featuresPath)).To(BeEmpty())
	})

	reportOnce := func(report map[string]any) {
		windows.elevated = true
		windows.writeConfig(telnetOn)
		answer := windows.answer
		windows.answer = func(script string, input []byte) ([]any, error) {
			if script == featuresInspectScript {
				return answer(script, input)
			}
			return []any{report}, nil
		}
	}
	disabled := map[string]any{"state": "Disabled"}

	It("keeps the record when the state after the change can't be read", func() {
		reportOnce(map[string]any{"kind": kindFeature, "name": "TelnetClient", "before": disabled, "after": nil, "unread": "The RPC server is unavailable."})
		response, _, err := apply()
		Expect(err).To(HaveOccurred())
		result, _ := response.ResultFor("TelnetClient")
		Expect(result.Status).To(Equal(sdk.StatusFailed))
		Expect(result.Error).To(ContainSubstring("could not be read: The RPC server is unavailable."))
		Expect(windows.record().Items).To(Equal([]featureItem{{Kind: kindFeature, Name: "TelnetClient", State: stateOff}}))
	})

	It("reports a restart that Windows asks for while the state still looks the same", func() {
		reportOnce(map[string]any{"kind": kindFeature, "name": "TelnetClient", "before": disabled, "after": disabled, "restart": true})
		response, output, err := apply()
		Expect(err).NotTo(HaveOccurred())
		Expect(statusOf(response, "TelnetClient")).To(Equal(sdk.StatusPlanned))
		Expect(statusOf(response, "restart")).To(Equal(sdk.StatusPlanned))
		Expect(output).To(ContainSubstring("TelnetClient: on after a restart"))
		Expect(windows.record().Items).To(Equal([]featureItem{{Kind: kindFeature, Name: "TelnetClient", State: stateOff}}), "the change takes effect later")
	})

	It("reports what Windows refuses and still applies the rest", func() {
		windows.elevated = true
		windows.refuse["TelnetClient"] = "Access is denied."
		windows.writeConfig("features:\n  optional:\n    TelnetClient: true\n    VirtualMachinePlatform: true\n")
		response, _, err := apply()
		Expect(err).To(HaveOccurred(), "a failed item fails the command")
		result, _ := response.ResultFor("TelnetClient")
		Expect(result.Status).To(Equal(sdk.StatusFailed))
		Expect(result.Error).To(Equal("Access is denied."))
		Expect(statusOf(response, "VirtualMachinePlatform")).To(Equal(sdk.StatusInstalled))
		Expect(windows.record().Items).To(Equal([]featureItem{{Kind: kindFeature, Name: "VirtualMachinePlatform", State: stateOff}}))
	})

	DescribeTable("fails for a name that Windows doesn't have or a state it can't judge", func(section, item, problem string) {
		windows.elevated = true
		windows.states["feature/Half"] = "PartiallyInstalled"
		windows.writeConfig("features:\n" + section)
		response, _, err := apply()
		Expect(err).To(HaveOccurred())
		result, ok := response.ResultFor(item)
		Expect(ok).To(BeTrue())
		Expect(result.Status).To(Equal(sdk.StatusFailed))
		Expect(result.Error).To(ContainSubstring(problem))
		Expect(windows.applied).To(BeEmpty())
	},
		Entry("a feature", "  optional:\n    TelnetKlient: true\n", "TelnetKlient", "no optional feature with this name"),
		Entry("a capability", "  capabilities:\n    OpenSSH.Serve: true\n", "OpenSSH.Serve", "no capability with this name"),
		Entry("a service", "  services: [sshd]\n", "sshd", "no service with this name"),
		Entry("a name with several capabilities", "  capabilities:\n    Language.OCR: true\n", "Language.OCR", "Language.OCR~~~en-US~0.0.1.0, Language.OCR~~~nl-NL~0.0.1.0"),
		Entry("a half installed feature", "  optional:\n    Half: true\n", "Half", "PartiallyInstalled"),
	)

	It("refuses two names for one capability", func() {
		windows.elevated = true
		windows.writeConfig("features:\n  capabilities:\n    OpenSSH.Server: true\n    " + sshServer + ": false\n")
		_, _, err := apply()
		Expect(err).To(MatchError(ContainSubstring("are the same item")))
		Expect(windows.applied).To(BeEmpty())
	})

	It("does not call a change done when the state stayed the same", func() {
		reportOnce(map[string]any{"kind": kindFeature, "name": "TelnetClient", "before": disabled, "after": disabled})
		response, _, err := apply()
		Expect(err).To(HaveOccurred())
		Expect(statusOf(response, "TelnetClient")).To(Equal(sdk.StatusFailed))
		Expect(windows.records(featuresPath)).To(BeEmpty())
	})

	It("keeps what belongs to OpenSSH Server in the record when the script is stopped", func() {
		windows.elevated = true
		answer := windows.answer
		windows.answer = func(script string, input []byte) ([]any, error) {
			lines, err := answer(script, input)
			if script == featuresApplyScript {
				windows.cut, lines = true, nil
			}
			return lines, err
		}
		windows.writeConfig(sshAndShell)
		_, _, err := apply()
		Expect(err).To(HaveOccurred())
		Expect(windows.rule).To(BeTrue())
		Expect(windows.record().Items).To(Equal([]featureItem{
			{Kind: kindCapability, Name: sshServer, State: stateOff},
			{Kind: kindFirewall, Name: sshFirewallRule, State: stateOff},
		}))

		By("recording how sshd was set when OpenSSH Server is turned off")
		first := windows.records(featuresPath)[0]
		Expect(os.Remove(first)).To(Succeed())
		windows.cut = false
		windows.services["sshd"] = featureNow{Start: serviceAuto, Running: true}
		windows.writeConfig("features:\n  capabilities:\n    OpenSSH.Server: false\n")
		_, _, err = apply()
		Expect(err).To(HaveOccurred())
		Expect(windows.record().Items).To(Equal([]featureItem{
			{Kind: kindCapability, Name: sshServer, State: stateOn},
			{Kind: kindService, Name: "sshd", Start: serviceAuto, Running: true},
		}))
	})

	It("removes the firewall rule of a record on its own", func() {
		windows.elevated, windows.rule = true, true
		path := filepath.Join(GinkgoT().TempDir(), "record.json")
		Expect(os.WriteFile(path, []byte(`{"version":1,"command":"features","items":[{"kind":"firewall","name":"OpenSSH-Server-In-TCP","state":"off"}]}`), 0o600)).To(Succeed())
		response, _, err := windows.run(featuresPath, map[string]any{"restore": path})
		Expect(err).NotTo(HaveOccurred())
		Expect(statusOf(response, sshFirewallRule)).To(Equal(sdk.StatusRemoved))
		Expect(windows.rule).To(BeFalse())
	})

	It("keeps a record of every planned change when the script is stopped", func() {
		windows.elevated = true
		windows.writeConfig("features:\n  optional:\n    TelnetClient: true\n    VirtualMachinePlatform: true\n")
		answer := windows.answer
		windows.answer = func(script string, input []byte) ([]any, error) {
			lines, err := answer(script, input)
			if script == featuresApplyScript {
				windows.cut = true
				return lines[:1], nil
			}
			return lines, err
		}
		response, _, err := apply()
		Expect(err).To(MatchError(ContainSubstring("PowerShell stopped before the end")))
		Expect(statusOf(response, "TelnetClient")).To(Equal(sdk.StatusInstalled))
		Expect(statusOf(response, "VirtualMachinePlatform")).To(Equal(sdk.StatusFailed))
		Expect(windows.record().Items).To(ConsistOf(
			featureItem{Kind: kindFeature, Name: "TelnetClient", State: stateOff},
			featureItem{Kind: kindFeature, Name: "VirtualMachinePlatform", State: stateOff},
		))
	})

	It("leaves a service alone on restore when its startup type was changed since", func() {
		windows.elevated = true
		windows.services["sshd"] = featureNow{Start: "Manual"}
		windows.writeConfig("features:\n  services: [sshd]\n")
		_, _, err := apply()
		Expect(err).NotTo(HaveOccurred())
		windows.services["sshd"] = featureNow{Start: "Disabled"}
		response, _, err := windows.run(featuresPath, map[string]any{"restore": windows.records(featuresPath)[0]})
		Expect(err).NotTo(HaveOccurred())
		Expect(statusOf(response, "sshd")).To(Equal(sdk.StatusSkipped))
		Expect(windows.services["sshd"].Start).To(Equal("Disabled"))
	})

	DescribeTable("refuses a file that is not a features record", func(content string) {
		windows.elevated = true
		path := filepath.Join(GinkgoT().TempDir(), "record.json")
		Expect(os.WriteFile(path, []byte(content), 0o600)).To(Succeed())
		_, _, err := windows.run(featuresPath, map[string]any{"restore": path})
		Expect(err).To(MatchError(ContainSubstring("is not a DevEx features record")))
		Expect(windows.plans).To(BeEmpty())
	},
		Entry("other JSON", `{"items":[]}`),
		Entry("another command's record", `{"version":1,"command":"other","items":[]}`),
		Entry("an unknown key", `{"version":1,"command":"features","more":1}`),
		Entry("a wildcard", `{"version":1,"command":"features","items":[{"kind":"feature","name":"*","state":"off"}]}`),
		Entry("an unknown kind", `{"version":1,"command":"features","items":[{"kind":"package","name":"a","state":"off"}]}`),
		Entry("another firewall rule", `{"version":1,"command":"features","items":[{"kind":"firewall","name":"RemoteDesktop","state":"off"}]}`),
		Entry("a firewall rule to add", `{"version":1,"command":"features","items":[{"kind":"firewall","name":"OpenSSH-Server-In-TCP","state":"on"}]}`),
		Entry("a service without a startup type", `{"version":1,"command":"features","items":[{"kind":"service","name":"sshd"}]}`),
	)

	It("describes the same plan", func() {
		windows.elevated = true
		windows.writeConfig(sshAndShell)
		plugin := NewSystemSetupPlugin()
		plugin.goos = "windows"
		describe := func() (sdk.Description, error) {
			return sdktest.DescribeProvider(GinkgoT().Context(), plugin, sdktest.NewRequest("describe").TargetCommand(featuresPath).Build())
		}
		description, err := describe()
		Expect(err).NotTo(HaveOccurred())
		Expect(description.Actions).To(Equal([]sdk.PlannedAction{
			{Kind: sdk.ActionShell, Target: sshServer, Scope: sdk.ScopeSystem, Detail: "off → on"},
			{Kind: sdk.ActionService, Target: "sshd", Scope: sdk.ScopeSystem, Detail: "not there yet → running, starts with Windows"},
		}))
		_, _, err = apply()
		Expect(err).NotTo(HaveOccurred())
		description, err = describe()
		Expect(err).NotTo(HaveOccurred())
		Expect(description.AlreadySatisfied).To(BeTrue())
		windows.writeConfig("features:\n  optional:\n    Nope: true\n")
		_, err = describe()
		Expect(err).To(MatchError(ContainSubstring("no optional feature with this name")))
	})

	It("passes on why PowerShell failed", func() {
		windows.writeConfig(telnetOn)
		windows.answer = func(string, []byte) ([]any, error) {
			return []any{map[string]any{"failed": "The RPC server is unavailable."}}, errors.New("exit status 1")
		}
		_, _, err := windows.run(featuresPath, nil)
		Expect(err).To(MatchError(ContainSubstring("The RPC server is unavailable.")))
	})
})
