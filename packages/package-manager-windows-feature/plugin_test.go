package main

import (
	"context"
	"encoding/json"
	"errors"
	"io/fs"
	"regexp"
	"strings"

	sdk "github.com/jameswlane/devex/packages/plugin-sdk"
	"github.com/jameswlane/devex/packages/plugin-sdk/sdktest"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

const (
	platform   = "VirtualMachinePlatform"
	hypervisor = "HypervisorPlatform"
	sourceGone = -2146498529 // 0x800F081F, as PowerShell reports an exit code
)

// fakePC stands in for Windows.
type fakePC struct {
	elevated bool
	features map[string]string
	// pending is the RebootPending registry key.
	pending   bool
	build     int
	forbidden bool
	wsl       bool

	declined bool
	// code is the exit code of the next change, which fails at the feature in
	// broken, or switches nothing when nothing is set.
	code    int
	broken  string
	nothing bool
	output  string
	// meanwhile runs while the prompt waits.
	meanwhile func()

	// prompts are the programs started through the Windows prompt for
	// administrator rights, and runs those that changed Windows without it.
	prompts, runs []string
	reads         int
}

var listed = regexp.MustCompile(`foreach \(\$name in ((?:'[^']*'(?:, )?)+)\)`)

// change is what a program does to Windows.
func (pc *fakePC) change(command string) int {
	if pc.meanwhile != nil {
		pc.meanwhile()
	}
	if pc.nothing {
		if strings.Contains(command, "-WindowsOptionalFeature") {
			return switchDone
		}
		return pc.code
	}
	state := "Enabled"
	switch {
	case strings.Contains(command, "wsl.exe --install"):
		if pc.code == 0 {
			pc.wsl = true
			if pc.features[platform] == "Disabled" {
				pc.features[platform], pc.pending = "Enabled", true
			}
		}
		return pc.code
	case strings.Contains(command, "Disable-WindowsOptionalFeature"):
		state = "Disabled"
	}
	code := switchDone
	if pc.code == exitRestartRequired {
		code |= 1
	}
	for n, name := range strings.Split(listed.FindStringSubmatch(command)[1], ", ") {
		name = strings.Trim(name, "'")
		if name == pc.broken {
			return pc.code
		}
		if pc.features[name] != state {
			code |= 2 << n
		}
		pc.features[name] = state
	}
	return code
}

func (pc *fakePC) run(_ context.Context, name string, args ...string) (string, int, error) {
	if name == wslProgram() && args[0] != "--install" {
		if pc.wsl {
			return "WSL-Version: 2.6.3.0\r\nKernelversion: 6.6.87.2-1", 0, nil
		}
		return "Das Windows-Subsystem für Linux ist nicht installiert.", 1, nil
	}
	command := name + " " + strings.Join(args, " ")
	pc.runs = append(pc.runs, command)
	return pc.output, pc.change(command), nil
}

func (pc *fakePC) script(_ context.Context, script string, input, output any) error {
	var request struct {
		Elevated        bool
		Features        []string
		Name, Arguments string
	}
	data, err := json.Marshal(input)
	if err == nil {
		err = json.Unmarshal(data, &request)
	}
	if err != nil {
		return err
	}
	var report any
	switch script {
	case stateScript:
		pc.reads++
		Expect(request.Elevated).To(Equal(pc.elevated))
		state := windowsState{Restart: pc.pending, Build: pc.build, Forbidden: pc.forbidden}
		for _, name := range request.Features {
			state.Features = append(state.Features, feature{Name: name, State: pc.features[name]})
		}
		report = state
	case elevatedScript:
		command := request.Name + " " + request.Arguments
		pc.prompts = append(pc.prompts, command)
		if report = map[string]any{"declined": true}; !pc.declined {
			report = map[string]any{"code": pc.change(command)}
		}
	default:
		return errors.New("unknown script")
	}
	if data, err = json.Marshal(report); err != nil {
		return err
	}
	return json.Unmarshal(data, output)
}

var _ = Describe("Windows features", func() {
	var (
		pc     *fakePC
		plugin *featurePlugin
		vmm    FeatureItem
		wsl    FeatureItem
	)

	BeforeEach(func() {
		sdktest.NewRecorder(GinkgoT())
		GinkgoT().Setenv("CI", "")
		GinkgoT().Setenv(sdk.UnattendedEnv, "")
		DeferCleanup(sdk.SetArtifactDirsForTesting(GinkgoT().TempDir(), GinkgoT().TempDir()))
		pc = &fakePC{build: 26100, features: map[string]string{platform: "Disabled", hypervisor: "Disabled", linuxSubsystem: "Disabled"}}
		resolver := sdk.NewPrivilegeResolver
		sdk.NewPrivilegeResolver = func() sdk.PrivilegeResolver {
			facts := resolver()
			facts.Elevated = pc.elevated
			return facts
		}
		plugin = newPlugin("windows", windowsOS{script: pc.script, run: pc.run})
		vmm = FeatureItem{ItemBase: sdk.ItemBase{ID: "docker-vmm"}, Features: []string{platform, hypervisor}}
		wsl = FeatureItem{ItemBase: sdk.ItemBase{ID: "wsl"}, WSL: true}
	})

	send := func(command string, item FeatureItem) (sdk.Result, error) {
		GinkgoHelper()
		resp, err := sdktest.RunProvider(context.Background(), plugin, sdktest.NewRequest(command).Item(item).Build())
		Expect(resp.Results).To(HaveLen(1))
		Expect(resp.Results[0].Item).To(Equal(item.ID))
		return resp.Results[0], err
	}
	offline := func(command string, item FeatureItem) sdk.Request {
		req := sdktest.NewRequest(command).Item(item).Build()
		req.Options.Offline = true
		return req
	}
	dryRun := func(command string, item FeatureItem) sdk.Result {
		GinkgoHelper()
		resp, err := sdktest.RunProvider(context.Background(), plugin, sdktest.NewRequest(command).Item(item).DryRun(true).Build())
		Expect(err).NotTo(HaveOccurred())
		return resp.Results[0]
	}
	describe := func(command string, item FeatureItem) (sdk.Description, error) {
		return sdktest.DescribeProvider(context.Background(), plugin, sdktest.NewRequest(command).Item(item).DryRun(true).Unattended(true).Build())
	}
	unchanged := func() {
		GinkgoHelper()
		Expect(pc.prompts).To(BeEmpty())
		Expect(pc.runs).To(BeEmpty())
	}
	names := func(changes []sdk.Change) []string {
		names := make([]string, 0, len(changes))
		for _, change := range changes {
			names = append(names, change.Name)
		}
		return names
	}
	const restartRequired = `{"restart_required":true}`

	DescribeTable("refuses an item it can't read", func(message string, item FeatureItem) {
		item.ID = "item"
		for _, command := range []string{sdk.CommandInstall, sdk.CommandUninstall, sdk.CommandIsInstalled} {
			_, err := send(command, item)
			Expect(err).To(MatchError(ContainSubstring(message)))
		}
		_, err := describe(sdk.CommandInstall, item)
		Expect(err).To(MatchError(ContainSubstring(message)))
		unchanged()
		Expect(pc.reads).To(BeZero())
	},
		Entry("nothing", "either features or wsl: true", FeatureItem{}),
		Entry("both", "either features or wsl: true", FeatureItem{Features: []string{platform}, WSL: true}),
		Entry("a wildcard", "wildcards are not supported", FeatureItem{Features: []string{"Virtual*"}}),
		Entry("a quotation mark", "not the name", FeatureItem{Features: []string{"a'; calc; '"}}),
		Entry("an empty name", "not the name", FeatureItem{Features: []string{""}}),
		Entry("the same name twice", "listed twice", FeatureItem{Features: []string{platform, "virtualmachineplatform"}}),
	)

	It("is for Windows only", func() {
		plugin.goos = "linux"
		_, err := send(sdk.CommandInstall, vmm)
		Expect(err).To(MatchError(ContainSubstring("only for Windows")))
		unchanged()
	})

	It("changes nothing when this edition of Windows doesn't have a feature", func() {
		delete(pc.features, hypervisor)
		_, err := send(sdk.CommandInstall, vmm)
		Expect(err).To(MatchError(ContainSubstring("no optional feature named HypervisorPlatform")))
		unchanged()
	})

	It("leaves a state it doesn't know alone", func() {
		pc.features[hypervisor] = "Unknown"
		_, err := send(sdk.CommandInstall, vmm)
		Expect(err).To(MatchError(ContainSubstring(`"Unknown" for HypervisorPlatform`)))
		unchanged()
	})

	Describe("install", func() {
		It("turns on everything in one prompt", func() {
			pc.code, pc.pending = exitRestartRequired, true
			result, err := send(sdk.CommandInstall, vmm)
			Expect(err).NotTo(HaveOccurred())
			Expect(result.Status).To(Equal(sdk.StatusInstalled))
			Expect(names(result.Changes)).To(Equal([]string{platform, hypervisor}))
			Expect(result.Data).To(MatchJSON(restartRequired))
			Expect(pc.runs).To(BeEmpty())
			Expect(pc.prompts).To(HaveLen(1))
			arguments, ok := strings.CutPrefix(pc.prompts[0], powershell()+" ")
			Expect(ok).To(BeTrue())
			Expect(arguments).To(MatchRegexp(`^-NoProfile -NonInteractive -Command "[^"]*"$`))
			Expect(arguments).To(ContainSubstring(`in 'VirtualMachinePlatform', 'HypervisorPlatform')`))
			Expect(arguments).To(ContainSubstring("Enable-WindowsOptionalFeature -Online -NoRestart "))
		})

		It("turns on only what is off", func() {
			pc.features[platform] = "Enabled"
			result, err := send(sdk.CommandInstall, vmm)
			Expect(err).NotTo(HaveOccurred())
			Expect(names(result.Changes)).To(Equal([]string{hypervisor}))
			Expect(result.Data).To(BeEmpty())
			Expect(pc.prompts).To(ConsistOf(And(ContainSubstring("in 'HypervisorPlatform')"), Not(ContainSubstring(platform)))))
		})

		It("runs nothing when everything is on", func() {
			pc.features[platform], pc.features[hypervisor] = "Enabled", "Enabled"
			result, err := send(sdk.CommandInstall, vmm)
			Expect(err).NotTo(HaveOccurred())
			Expect(result.Status).To(Equal(sdk.StatusAlreadyInstalled))
			Expect(result.Data).To(BeEmpty())
			unchanged()
		})

		It("needs no prompt in an administrator terminal", func() {
			pc.elevated = true
			_, err := send(sdk.CommandInstall, vmm)
			Expect(err).NotTo(HaveOccurred())
			Expect(pc.prompts).To(BeEmpty())
			Expect(pc.runs).To(HaveLen(1))
		})

		It("forgets features that somebody turned off, before it asks", func() {
			record(platform)
			pc.declined = true
			_, err := send(sdk.CommandInstall, vmm)
			Expect(err).To(HaveOccurred())
			ours, _, err := split([]string{platform})
			Expect(err).NotTo(HaveOccurred())
			Expect(ours).To(BeEmpty())
		})

		It("changes and records nothing when the prompt is declined", func() {
			pc.declined = true
			_, err := send(sdk.CommandInstall, vmm)
			Expect(err).To(MatchError(And(HavePrefix("docker-vmm: authorization-denied: "), ContainSubstring("nothing was changed"))))
			Expect(pc.features[platform]).To(Equal("Disabled"))
			_, others, err := split([]string{platform, hypervisor})
			Expect(err).NotTo(HaveOccurred())
			Expect(others).To(HaveLen(2))
		})

		It("stops before any change when nobody can answer the prompt", func() {
			GinkgoT().Setenv(sdk.UnattendedEnv, "1")
			for _, item := range []FeatureItem{vmm, wsl} {
				_, err := send(sdk.CommandInstall, item)
				Expect(err).To(MatchError(And(HavePrefix(item.ID+": authorization-required: "), ContainSubstring("Run as administrator"))))
			}
			unchanged()
		})

		It("only plans in a dry run", func() {
			result := dryRun(sdk.CommandInstall, vmm)
			Expect(result.Status).To(Equal(sdk.StatusPlanned))
			Expect(names(result.Changes)).To(Equal([]string{platform, hypervisor}))
			Expect(names(dryRun(sdk.CommandInstall, wsl).Changes)).To(Equal([]string{"WSL", platform}))
			unchanged()
		})

		It("reports what changed before a failure", func() {
			pc.broken, pc.code = hypervisor, sourceGone
			result, err := send(sdk.CommandInstall, vmm)
			Expect(err).To(MatchError(And(ContainSubstring("Windows error 0x800F081F"), ContainSubstring("now on: VirtualMachinePlatform"))))
			Expect(result.Status).To(Equal(sdk.StatusFailed))
			Expect(names(result.Changes)).To(Equal([]string{platform}))
			ours, _, err := split([]string{platform, hypervisor})
			Expect(err).NotTo(HaveOccurred())
			Expect(ours).To(BeEmpty(), "nobody knows who turned it on")
		})

		It("doesn't claim a feature that another program turned on during the prompt", func() {
			pc.meanwhile = func() { pc.features[platform] = "Enabled" }
			_, err := send(sdk.CommandInstall, vmm)
			Expect(err).NotTo(HaveOccurred())
			ours, others, err := split([]string{platform, hypervisor})
			Expect(err).NotTo(HaveOccurred())
			Expect(ours).To(Equal([]string{hypervisor}))
			Expect(others).To(Equal([]string{platform}))
		})

		It("lets Windows use only its own files offline", func() {
			_, err := sdktest.RunProvider(context.Background(), plugin, offline(sdk.CommandInstall, vmm))
			Expect(err).NotTo(HaveOccurred())
			Expect(pc.prompts).To(ConsistOf(ContainSubstring("Enable-WindowsOptionalFeature -Online -NoRestart -LimitAccess ")))
		})

		It("does not believe a success that changed nothing", func() {
			pc.nothing = true
			_, err := send(sdk.CommandInstall, vmm)
			Expect(err).To(MatchError(ContainSubstring("the state is still the same")))
		})

		It("says nothing about a switched feature when DevEx is stopped", func() {
			ctx, cancel := context.WithCancel(context.Background())
			plugin.windows.script = func(ctx context.Context, script string, input, output any) error {
				if script == elevatedScript {
					cancel()
					return ctx.Err()
				}
				return pc.script(ctx, script, input, output)
			}
			_, err := sdktest.RunProvider(ctx, plugin, sdktest.NewRequest(sdk.CommandInstall).Item(vmm).Build())
			Expect(err).To(MatchError(ContainSubstring("it can still go on; DevEx won't undo it")))
		})

		It("still waits for a restart that another feature of the item needs", func() {
			pc.elevated = true
			pc.features[platform] = "EnablePending"
			result, err := send(sdk.CommandInstall, vmm)
			Expect(err).NotTo(HaveOccurred())
			Expect(names(result.Changes)).To(Equal([]string{hypervisor}))
			Expect(result.Data).To(MatchJSON(restartRequired))
		})

		It("is stopped after the switch, and still knows what it turned on", func() {
			ctx, cancel := context.WithCancel(context.Background())
			pc.meanwhile = cancel
			_, err := sdktest.RunProvider(ctx, plugin, sdktest.NewRequest(sdk.CommandInstall).Item(vmm).Build())
			Expect(err).To(MatchError(ContainSubstring("stopped after Windows could turn on")))
			ours, _, err := split([]string{platform, hypervisor})
			Expect(err).NotTo(HaveOccurred())
			Expect(ours).To(Equal([]string{platform, hypervisor}))
		})
	})

	Describe("is-installed", func() {
		It("leaves a feature alone that goes away after a restart, and says so again", func() {
			pc.elevated = true
			pc.features[platform], pc.features[hypervisor] = "DisablePending", "Disabled"
			result, err := send(sdk.CommandUninstall, vmm)
			Expect(err).NotTo(HaveOccurred())
			Expect(result.Status).To(Equal(sdk.StatusNotInstalled))
			Expect(result.Data).To(MatchJSON(restartRequired))
			unchanged()
		})

		DescribeTable("without administrator rights", func(one, two string, pending bool, status sdk.ResultStatus, data string) {
			pc.features[platform], pc.features[hypervisor], pc.pending = one, two, pending
			result, err := send(sdk.CommandIsInstalled, vmm)
			Expect(err).NotTo(HaveOccurred())
			Expect(result.Status).To(Equal(status))
			Expect(string(result.Data)).To(Equal(data))
			unchanged()
		},
			Entry("all on", "Enabled", "Enabled", false, sdk.StatusInstalled, ""),
			Entry("all on, and Windows waits for a restart", "Enabled", "Enabled", true, sdk.StatusInstalled, restartRequired),
			Entry("one off", "Enabled", "Disabled", true, sdk.StatusNotInstalled, ""),
			Entry("one without its files", "DisabledWithPayloadRemoved", "Enabled", false, sdk.StatusNotInstalled, ""),
		)

		DescribeTable("with administrator rights", func(state string, status sdk.ResultStatus, data string) {
			pc.elevated = true
			pc.features[platform], pc.features[hypervisor], pc.pending = "Enabled", state, true
			result, err := send(sdk.CommandIsInstalled, vmm)
			Expect(err).NotTo(HaveOccurred())
			Expect(result.Status).To(Equal(status))
			Expect(string(result.Data)).To(Equal(data))
		},
			Entry("ready, while something else waits for a restart", "Enabled", sdk.StatusInstalled, ""),
			Entry("on after a restart", "EnablePending", sdk.StatusInstalled, restartRequired),
			Entry("off after a restart", "DisablePending", sdk.StatusNotInstalled, ""),
		)
	})

	Describe("uninstall", func() {
		It("turns off only what DevEx turned on", func() {
			pc.features[platform] = "Enabled"
			_, err := send(sdk.CommandInstall, vmm)
			Expect(err).NotTo(HaveOccurred())
			pc.prompts, pc.code = nil, exitRestartRequired

			plan, err := describe(sdk.CommandUninstall, vmm)
			Expect(err).NotTo(HaveOccurred())
			Expect(plan.Actions).To(HaveLen(1))
			Expect(plan.Actions[0].Target).To(Equal(hypervisor))
			Expect(plan.Notes).To(ContainElement("DevEx has no record that it turned on VirtualMachinePlatform, so uninstall leaves it on."))

			result, err := send(sdk.CommandUninstall, vmm)
			Expect(err).NotTo(HaveOccurred())
			Expect(result.Status).To(Equal(sdk.StatusRemoved))
			Expect(result.Data).To(MatchJSON(restartRequired))
			Expect(names(result.Changes)).To(Equal([]string{hypervisor}))
			Expect(pc.prompts).To(ConsistOf(And(ContainSubstring("in 'HypervisorPlatform')"), ContainSubstring("Disable-WindowsOptionalFeature -Online -NoRestart "))))
			Expect(pc.features[platform]).To(Equal("Enabled"))

			By("not turning it off again after the user turned it on")
			pc.prompts, pc.features[hypervisor] = nil, "Enabled"
			result, err = send(sdk.CommandUninstall, vmm)
			Expect(err).NotTo(HaveOccurred())
			Expect(result.Status).To(Equal(sdk.StatusSkipped))
			Expect(result.Error).To(ContainSubstring("leaves it on"))
			unchanged()
			plan, err = describe(sdk.CommandUninstall, vmm)
			Expect(err).NotTo(HaveOccurred())
			Expect(plan.AlreadySatisfied).To(BeTrue())
		})

		It("runs nothing when everything is off, and forgets what it turned on", func() {
			record(platform)
			Expect(dryRun(sdk.CommandUninstall, vmm).Status).To(Equal(sdk.StatusNotInstalled))
			ours, _, err := split([]string{platform})
			Expect(err).NotTo(HaveOccurred())
			Expect(ours).To(HaveLen(1), "a dry run keeps the record")
			result, err := send(sdk.CommandUninstall, vmm)
			Expect(err).NotTo(HaveOccurred())
			Expect(result.Status).To(Equal(sdk.StatusNotInstalled))
			ours, _, err = split([]string{platform})
			Expect(err).NotTo(HaveOccurred())
			Expect(ours).To(BeEmpty())
			unchanged()
		})

		It("keeps the record when the prompt is declined", func() {
			_, err := send(sdk.CommandInstall, vmm)
			Expect(err).NotTo(HaveOccurred())
			pc.declined = true
			_, err = send(sdk.CommandUninstall, vmm)
			Expect(err).To(MatchError(ContainSubstring("declined")))
			ours, _, err := split(vmm.Features)
			Expect(err).NotTo(HaveOccurred())
			Expect(ours).To(Equal(vmm.Features))
		})
	})

	Describe("WSL", func() {
		It("is installed without a distribution, in one prompt", func() {
			result, err := send(sdk.CommandInstall, wsl)
			Expect(err).NotTo(HaveOccurred())
			Expect(result.Status).To(Equal(sdk.StatusInstalled))
			Expect(result.Version).To(Equal("2.6.3.0"))
			Expect(names(result.Changes)).To(Equal([]string{"WSL", platform}))
			Expect(result.Data).To(MatchJSON(restartRequired))
			Expect(pc.prompts).To(Equal([]string{wslProgram() + " --install --no-distribution"}))
			Expect(pc.runs).To(BeEmpty())
		})

		It("is left alone when it is there", func() {
			pc.wsl, pc.features[platform] = true, "Enabled"
			result, err := send(sdk.CommandInstall, wsl)
			Expect(err).NotTo(HaveOccurred())
			Expect(result.Status).To(Equal(sdk.StatusAlreadyInstalled))
			Expect(result.Version).To(Equal("2.6.3.0"))
			unchanged()
		})

		DescribeTable("is told apart from the program that offers it", func(output string, code int, runErr error, subsystem string, installed bool, version string) {
			pc.features[linuxSubsystem] = subsystem
			plugin.windows.run = func(context.Context, string, ...string) (string, int, error) { return output, code, runErr }
			result, err := send(sdk.CommandIsInstalled, wsl)
			Expect(err).NotTo(HaveOccurred())
			Expect(result.Status == sdk.StatusInstalled).To(Equal(installed))
			Expect(result.Version).To(Equal(version))
		},
			Entry("installed", "WSL version: 2.6.3.0\r\nKernel version: 6.6.87.2-1", 0, nil, "Disabled", true, "2.6.3.0"),
			Entry("not installed", "", 1, nil, "Enabled", false, ""),
			Entry("no wsl.exe", "", 0, fs.ErrNotExist, "Disabled", false, ""),
			Entry("built into an older Windows", "Invalid command line option: --version", 4294967295, nil, "Enabled", true, ""),
			Entry("built into an older Windows, and turned off", "Invalid command line option: --version", 4294967295, nil, "Disabled", false, ""),
			Entry("broken", "Error code: Wsl/Service/0x8007274c", 1, nil, "Disabled", true, ""),
		)

		It("waits for a restart as its own result", func() {
			pc.wsl, pc.pending, pc.features[platform] = true, true, "Enabled"
			result, err := send(sdk.CommandIsInstalled, wsl)
			Expect(err).NotTo(HaveOccurred())
			Expect(result.Status).To(Equal(sdk.StatusInstalled))
			Expect(result.Data).To(MatchJSON(restartRequired))
		})

		It("respects a policy that turned it off", func() {
			pc.forbidden = true
			_, err := send(sdk.CommandInstall, wsl)
			Expect(err).To(MatchError(ContainSubstring("organization policy")))
			_, err = describe(sdk.CommandInstall, wsl)
			Expect(err).To(MatchError(ContainSubstring("organization policy")))
			unchanged()
		})

		It("passes on what wsl.exe says, or how to see it", func() {
			pc.code, pc.output = 4294967295, "WSL is disabled by your\r\nadministrator."
			_, err := send(sdk.CommandInstall, wsl)
			Expect(err).To(MatchError(ContainSubstring("run 'wsl --install --no-distribution' in a terminal opened with Run as administrator")))
			pc.elevated = true
			_, err = send(sdk.CommandInstall, wsl)
			Expect(err).To(MatchError(ContainSubstring("WSL is disabled by your administrator.")))
		})

		It("does not believe a success that left nothing", func() {
			pc.nothing = true
			_, err := send(sdk.CommandInstall, wsl)
			Expect(err).To(MatchError(ContainSubstring("WSL is not there")))
		})

		It("is not removed, also when DevEx installed it", func() {
			_, err := send(sdk.CommandInstall, wsl)
			Expect(err).NotTo(HaveOccurred())
			pc.prompts = nil
			plan, err := describe(sdk.CommandUninstall, wsl)
			Expect(err).NotTo(HaveOccurred())
			Expect(plan.AlreadySatisfied).To(BeTrue())
			Expect(plan.Notes).To(ConsistOf(wslStays))
			result, err := send(sdk.CommandUninstall, wsl)
			Expect(err).NotTo(HaveOccurred())
			Expect(result.Status).To(Equal(sdk.StatusSkipped))
			Expect(result.Error).To(ContainSubstring("run: wsl --uninstall"))
			unchanged()

			pc.wsl = false
			result, err = send(sdk.CommandUninstall, wsl)
			Expect(err).NotTo(HaveOccurred())
			Expect(result.Status).To(Equal(sdk.StatusNotInstalled))
		})

		It("does not take another program's restart for an installed WSL", func() {
			pc.nothing, pc.pending = true, true
			_, err := send(sdk.CommandInstall, wsl)
			Expect(err).To(MatchError(ContainSubstring("WSL is not there")))
		})

		It("is not downloaded offline", func() {
			_, err := sdktest.RunProvider(context.Background(), plugin, offline(sdk.CommandInstall, wsl))
			Expect(err).To(MatchError(ContainSubstring("without --offline")))
			unchanged()
		})
	})

	Describe("describe", func() {
		It("lists each feature, who must agree and the restart", func() {
			plan, err := describe(sdk.CommandInstall, vmm)
			Expect(err).NotTo(HaveOccurred())
			Expect(plan.Actions).To(HaveLen(2))
			for n, name := range vmm.Features {
				Expect(plan.Actions[n].Target).To(Equal(name))
				Expect(plan.Actions[n].Scope).To(Equal(sdk.ScopeSystem))
			}
			Expect(plan.Notes).To(ConsistOf(ContainSubstring("administrator rights, because"), ContainSubstring("need a restart")))
			unchanged()
		})

		DescribeTable("lists the features that WSL turns on", func(build int, targets ...string) {
			pc.build = build
			plan, err := describe(sdk.CommandInstall, wsl)
			Expect(err).NotTo(HaveOccurred())
			got := make([]string, 0, len(plan.Actions))
			for _, action := range plan.Actions {
				got = append(got, action.Target)
			}
			Expect(got).To(Equal(targets))
			Expect(plan.Actions[0].Detail).To(ContainSubstring("without a Linux distribution"))
			unchanged()
		},
			Entry("Windows 11", 26100, "Windows Subsystem for Linux", platform),
			Entry("Windows 10", 19045, "Windows Subsystem for Linux", platform, linuxSubsystem),
		)

		It("has nothing to do when everything is there", func() {
			pc.wsl, pc.features[platform], pc.features[hypervisor] = true, "Enabled", "Enabled"
			for _, item := range []FeatureItem{vmm, wsl} {
				pc.pending = false
				plan, err := describe(sdk.CommandInstall, item)
				Expect(err).NotTo(HaveOccurred())
				Expect(plan.AlreadySatisfied).To(BeTrue())
				Expect(plan.Notes).To(BeEmpty())
				pc.pending = true
				plan, err = describe(sdk.CommandInstall, item)
				Expect(err).NotTo(HaveOccurred())
				Expect(plan.AlreadySatisfied).To(BeTrue())
				Expect(plan.Notes).To(ConsistOf(restartNote))
			}
			unchanged()
		})
	})

	It("reads the UTF-16 that wsl.exe writes", func() {
		Expect(decode([]byte{0xFF, 0xFE, 'W', 0, 0xFC, 0, '\n', 0})).To(Equal("Wü\n"))
		Expect(decode([]byte("Wü\n"))).To(Equal("Wü\n"))
	})
})
