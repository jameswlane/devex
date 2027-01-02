package dockerdesktop

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"testing"
	"time"

	"github.com/jameswlane/devex/apps/cli/internal/types"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"golang.org/x/text/encoding/unicode"
)

const exitCodeEnv = "DEVEX_DESKTOP_TEST_EXIT"

// TestMain lets the test binary stand in for a program that fails with a
// chosen exit code on every operating system.
func TestMain(m *testing.M) {
	if code, err := strconv.Atoi(os.Getenv(exitCodeEnv)); err == nil {
		fmt.Print("answer")
		fmt.Fprint(os.Stderr, "noise")
		os.Exit(code)
	}
	os.Exit(m.Run())
}

func exitError(code int) error {
	GinkgoHelper()
	self, err := os.Executable()
	Expect(err).NotTo(HaveOccurred())
	cmd := exec.CommandContext(context.Background(), self)
	cmd.Env = append(os.Environ(), exitCodeEnv+"="+strconv.Itoa(code))
	return cmd.Run()
}

func TestDesktop(t *testing.T) {
	RegisterFailHandler(Fail)
	RunSpecs(t, "Docker Desktop")
}

var _ = Describe("Desktop prerequisites", func() {
	const (
		windows    = "windows"
		darwin     = "darwin"
		recent     = "22631"
		wslVersion = "2.1.5.0"
	)
	var p probes
	var facts windowsFacts
	var wsl, backend string
	var wslErr error
	var cimErr error
	yes, no := true, false
	BeforeEach(func() {
		DeferCleanup(types.PinCatalogOSForTesting(windows))
		p = host()
		p.arch, p.desktop = "amd64", func() bool { return false }
		facts = windowsFacts{Build: recent, Product: 1, Hypervisor: &yes, Firmware: &no, Features: map[string]int{machinePlatform: 1, hyperVFeature: 2}, Restart: &no}
		wsl, wslErr, cimErr = wslVersion, nil, nil
		backend = types.BackendWSL2
		p.run = func(_ context.Context, name string, args ...string) ([]byte, error) {
			switch name {
			case "powershell.exe":
				if cimErr != nil {
					return nil, cimErr
				}
				return json.Marshal(facts)
			case "wsl.exe":
				Expect(args).To(Equal([]string{"--version"}))
				out, err := unicode.UTF16(unicode.LittleEndian, unicode.UseBOM).NewEncoder().String("Version de WSL : " + wsl + "\r\nNoyau : 6.1.0")
				Expect(err).NotTo(HaveOccurred())
				return []byte(out), wslErr
			default:
				Fail("unexpected probe " + name)
				return nil, nil
			}
		}
	})
	checkOne := func(name string) Check {
		GinkgoHelper()
		for _, result := range p.check(context.Background(), "winget", backend) {
			if result.Name == name {
				return result
			}
		}
		Fail("missing check " + name)
		return Check{}
	}
	It("passes with a hypervisor that masks the firmware flag", func() {
		results := p.check(context.Background(), "winget", backend)
		Expect(results).To(HaveLen(7))
		Expect(results[:6]).To(HaveEach(HaveField("Outcome", Passed)))
		Expect(results[6]).To(Equal(Check{"administrator", Warning, "Windows asks for administrator approval during the install."}))
	})
	DescribeTable("requires a supported client build", func(build string, product int, outcome Outcome) {
		facts.Build, facts.Product = build, product
		Expect(checkOne("Windows").Outcome).To(Equal(outcome))
	}, Entry("Windows 10 22H2", "19045", 1, Passed), Entry("old 10", "19044", 1, Failed), Entry("old 11", "22621", 1, Failed), Entry("11 23H2", recent, 1, Passed), Entry("Server", "26100", 3, Failed), Entry("missing build", "", 1, Warning))
	DescribeTable("reports WSL from the first localized version", func(version string, outcome Outcome) {
		wsl = version
		Expect(checkOne("WSL 2").Outcome).To(Equal(outcome))
	}, Entry("old", "2.1.4.9", Failed), Entry("minimum", wslVersion, Passed), Entry("new", "2.10.0", Passed), Entry("only a kernel version", "?", Warning))
	It("avoids cascading feature errors when WSL is missing", func() {
		wslErr = exec.ErrNotFound
		facts.Features[machinePlatform] = 2
		results := p.check(context.Background(), "winget", backend)
		Expect(results).To(ContainElement(Check{"WSL 2", Warning, installWSL}))
		Expect(results).NotTo(ContainElement(HaveField("Name", "Virtual Machine Platform")))
	})
	DescribeTable("reads the state of Virtual Machine Platform", func(state int, outcome Outcome) {
		facts.Features[machinePlatform] = state
		Expect(checkOne("Virtual Machine Platform").Outcome).To(Equal(outcome))
	}, Entry("not reported", 0, Warning), Entry("enabled", 1, Passed), Entry("disabled", 2, Failed), Entry("absent", 3, Failed), Entry("unknown", 4, Warning))
	DescribeTable("only warns when an installed WSL reports an error of its own", func(code int) {
		wsl, wslErr = "?\r\nWsl/Service/0x8007274c", exitError(code)
		Expect(checkOne("WSL 2")).To(Equal(unknown("WSL 2")))
	}, Entry("exit 1", 1), Entry("another exit code", 3))
	It("warns rather than blocking when queries fail", func() {
		wslErr, cimErr = context.DeadlineExceeded, context.DeadlineExceeded
		results := p.check(context.Background(), "winget", backend)
		Expect(results).NotTo(ContainElement(HaveField("Outcome", Failed)))
		Expect(results).To(ContainElements(HaveField("Name", "WSL 2"), HaveField("Name", "pending restart")))
		for _, r := range results {
			if r.Name != "architecture" {
				Expect(r.Outcome).To(Equal(Warning))
			}
		}
	})
	It("gives a separate remedy for each disabled feature", func() {
		facts.Hypervisor = &no
		facts.Features[machinePlatform] = 2
		wsl = "2.0.0"
		for name, fix := range map[string]string{"WSL 2": "wsl --update", "virtualization": "BIOS/UEFI", "Virtual Machine Platform": "Windows Features"} {
			result := checkOne(name)
			Expect(result.Outcome).To(Equal(Failed))
			Expect(result.Message).To(ContainSubstring(fix))
		}
		facts.Firmware = &yes
		Expect(checkOne("virtualization").Outcome).To(Equal(Passed))
	})
	It("warns about a pending restart without blocking the install", func() {
		facts.Restart = &yes
		result := checkOne("pending restart")
		Expect(result.Outcome).To(Equal(Warning))
		Expect(result.Message).To(ContainSubstring("restart pending"))
	})
	DescribeTable("tells a missing WSL, which the plan installs, from one too old to report its version", func(code int, outcome Outcome, fix string) {
		wslErr = exitError(code)
		Expect(checkOne("WSL 2")).To(Equal(Check{"WSL 2", outcome, fix}))
	}, Entry("missing", 1, Warning, installWSL), Entry("built into Windows", 3, Failed, updateWSL))
	DescribeTable("needs no WSL for the other backends", func(chosen string) {
		backend, wslErr = chosen, exec.ErrNotFound
		facts.Features[machinePlatform] = 2
		results := p.check(context.Background(), "vendor", backend)
		Expect(results).To(HaveEach(HaveField("Outcome", Passed)))
		Expect(results).To(ContainElement(HaveField("Name", "backend")))
	}, Entry(nil, types.BackendDockerVMM), Entry(nil, types.BackendHyperV))
	It("lets an installed Docker Desktop keep its backend", func() {
		backend = ""
		p.desktop = func() bool { return true }
		Expect(checkOne("backend").Outcome).To(Equal(Passed))
	})
	It("lists the choices when nobody chose a backend", func() {
		backend = ""
		result := checkOne("backend")
		Expect(result.Outcome).To(Equal(Failed))
		Expect(result.Message).To(And(ContainSubstring("docker-vmm: "), ContainSubstring("wsl-2: "), ContainSubstring("hyper-v: "),
			ContainSubstring("backends: {Docker: docker-vmm}"), ContainSubstring("devex install docker")))
	})
	DescribeTable("offers only backends that work here, the recommended one first", func(arch string, hyperV int, names ...string) {
		p.arch = arch
		if facts.Features[hyperVFeature] = hyperV; hyperV == 0 {
			delete(facts.Features, hyperVFeature)
		}
		options := p.backends(facts, "vendor")
		found := make([]string, 0, len(options))
		for _, option := range options {
			found = append(found, option.Name)
		}
		Expect(found).To(Equal(names))
		for _, name := range []string{types.BackendDockerVMM, types.BackendHyperV} {
			backend = name
			outcome := Failed
			if slices.Contains(names, name) {
				outcome = Passed
			}
			Expect(checkOne("backend").Outcome).To(Equal(outcome), name)
		}
	},
		Entry("Pro", "amd64", 2, types.BackendDockerVMM, types.BackendWSL2, types.BackendHyperV),
		Entry("Home, without Hyper-V", "amd64", 0, types.BackendDockerVMM, types.BackendWSL2),
		Entry("Pro, with the files of Hyper-V removed", "amd64", featureAbsent, types.BackendDockerVMM, types.BackendWSL2),
		Entry("Arm", "arm64", 2, types.BackendWSL2))
	It("leaves out WSL where an organization policy denies it", func() {
		facts.WSLDenied = true
		Expect(p.backends(facts, "vendor")).NotTo(ContainElement(HaveField("Name", types.BackendWSL2)))
		Expect(checkOne("Windows").Outcome).To(Equal(Passed))
		p.arch, backend = "arm64", ""
		Expect(checkOne("backend")).To(And(HaveField("Outcome", Failed), HaveField("Message", ContainSubstring("organization policy"))))
	})
	It("refuses a WSL that a policy denies, whatever the WSL there answers", func() {
		facts.WSLDenied = true
		backend = types.BackendWSL2
		Expect(checkOne("WSL 2")).To(And(HaveField("Outcome", Failed), HaveField("Message", ContainSubstring("organization policy"))))
	})
	DescribeTable("uses a WSL that is there only when it adds nothing", func(platform, hyperV int, denied, ready, allUsers bool) {
		facts.WSLDenied = denied
		facts.Features = map[string]int{machinePlatform: platform}
		if hyperV != 0 {
			facts.Features[hyperVFeature] = hyperV
		}
		gotReady, gotAllUsers := facts.wslReady()
		Expect([]bool{gotReady, gotAllUsers}).To(Equal([]bool{ready, allUsers}))
	},
		Entry("Hyper-V is off", 1, 2, false, true, false),
		Entry("Hyper-V is on", 1, 1, false, true, true),
		Entry("Windows Home", 1, 0, false, true, true),
		Entry("its platform is off", 2, 1, false, false, false),
		Entry("a policy denies it", 1, 1, true, false, false))
	It("offers nothing that can't work before the user changes the PC", func() {
		off := false
		facts.Hypervisor, facts.Firmware = &off, &off
		backends, reason := p.offered(context.Background(), "vendor")
		Expect(backends).To(BeEmpty())
		Expect(reason).To(ContainSubstring("BIOS"))
	})
	DescribeTable("doesn't offer a WSL that is there and can't be used", func(version string, platform int, why string) {
		wsl, facts.Features[machinePlatform] = version, platform
		backends, _ := p.offered(context.Background(), "vendor")
		Expect(backends).To(And(Not(BeEmpty()), Not(ContainElement(HaveField("Name", types.BackendWSL2)))))
		backend = ""
		Expect(checkOne("backend").Message).NotTo(ContainSubstring("wsl-2"))
		p.arch = "arm64"
		backends, reason := p.offered(context.Background(), "vendor")
		Expect(backends).To(BeEmpty())
		Expect(reason).To(ContainSubstring(why))
	},
		Entry("its platform is off", wslVersion, 2, "Virtual Machine Platform"),
		Entry("it is old", "2.0.9", 1, "wsl --update"))
	It("says what winget's install for all users adds", func() {
		for _, option := range p.backends(facts, "winget") {
			Expect(option.Effect).To(ContainSubstring("Hyper-V"))
		}
		Expect(p.backends(facts, "vendor")[0].Effect).NotTo(ContainSubstring("Hyper-V"))
	})
	It("reports the answer no and how to install Docker later", func() {
		backend = types.BackendNone
		Expect(p.check(context.Background(), "vendor", backend)).To(HaveExactElements(And(
			HaveField("Outcome", Failed), HaveField("Message", ContainSubstring("devex install docker")))))
	})
	DescribeTable("checks architecture", func(arch string, outcome Outcome) {
		p.arch = arch
		Expect(checkOne("architecture").Outcome).To(Equal(outcome))
	}, Entry("Intel", "amd64", Passed), Entry("Arm, in early access", "arm64", Warning), Entry("32 bit", "386", Failed), Entry("unknown", "", Warning))
	DescribeTable("checks macOS without Windows probes", func(version string, outcome Outcome) {
		p.os = darwin
		p.run = func(_ context.Context, name string, args ...string) ([]byte, error) {
			Expect(name).To(Equal("sw_vers"))
			Expect(args).To(Equal([]string{"-productVersion"}))
			return []byte(version), nil
		}
		Expect(checkOne("macOS").Outcome).To(Equal(outcome))
		Expect(checkOne("administrator").Message).To(ContainSubstring("administrator password"))
	}, Entry("old", "13.6", Failed), Entry("minimum", "14.0", Passed), Entry("unreadable", "", Warning))
	It("leaves administrator rights to the vendor plugin, which knows whether this account needs them", func() {
		Expect(p.check(context.Background(), "vendor", backend)).NotTo(ContainElement(HaveField("Name", "administrator")))
		p.os = darwin
		p.run = func(context.Context, string, ...string) ([]byte, error) { return []byte("15.1\n"), nil }
		Expect(p.check(context.Background(), "vendor", backend)).To(HaveExactElements(HaveField("Name", "macOS"), HaveField("Name", "architecture")))
	})
	It("runs no probes on Linux", func() {
		Expect((probes{os: "linux"}).check(context.Background(), "vendor", backend)).To(BeEmpty())
	})
})

var _ = Describe("Docker readiness", func() {
	var p probes
	var cli, installed bool
	var infoErr error
	var process, settings string
	BeforeEach(func() {
		cli, installed = true, true
		infoErr = errors.New("no engine")
		process, settings = "", ""
		p = probes{os: "windows", cli: func() bool { return cli }, desktop: func() bool { return installed },
			settings: func() ([]byte, error) { return []byte(settings), nil },
			run: func(_ context.Context, name string, args ...string) ([]byte, error) {
				switch name {
				case "docker":
					Expect(args).To(Equal([]string{"info"}))
					return nil, infoErr
				case "powershell.exe":
					return []byte(process), nil
				case "pgrep":
					return nil, nil
				default:
					Fail("unexpected command")
					return nil, nil
				}
			}}
	})
	state := func() Status { return p.state(context.Background()) }
	It("uses an answering engine even without Desktop", func() {
		installed = false
		Expect(state()).To(Equal(NoEngine))
		infoErr = nil
		Expect(state()).To(Equal(Ready))
		cli = false
		Expect(state()).To(Equal(NotInstalled))
	})
	It("distinguishes a terminal with stale PATH and a pending restart", func() {
		cli = false
		Expect(state()).To(Equal(NewTerminal))
		process = "restart"
		Expect(state()).To(Equal(NeedsRestart))
	})
	It("sees a Desktop that is already starting despite a pending restart", func() {
		var script string
		run := p.run
		p.run = func(ctx context.Context, name string, args ...string) ([]byte, error) {
			if name == "powershell.exe" {
				script = args[len(args)-1]
			}
			return run(ctx, name, args...)
		}
		state()
		Expect(script).To(MatchRegexp("Get-Process.+running.+elseif.+Test-Path.+restart"))
	})
	It("gives a slow PowerShell more time than docker", func() {
		Expect(probeLimit("powershell.exe")).To(BeNumerically(">=", 30*time.Second))
		Expect(probeLimit("docker")).To(Equal(10 * time.Second))
	})
	It("keeps stderr out of an answer and adds it to a failure", func() {
		self, err := os.Executable()
		Expect(err).NotTo(HaveOccurred())
		run := func() ([]byte, error) { return answer(&exec.Cmd{Path: self, Args: []string{self}}) }
		GinkgoT().Setenv(exitCodeEnv, "0")
		out, err := run()
		Expect(err).NotTo(HaveOccurred())
		Expect(string(out)).To(Equal("answer"))
		GinkgoT().Setenv(exitCodeEnv, "1")
		out, err = run()
		Expect(err).To(HaveOccurred())
		Expect(string(out)).To(Equal("answernoise"))
	})
	It("runs only the programs it needs, from PATH", func() {
		dir := GinkgoT().TempDir()
		root, err := os.OpenRoot(dir)
		Expect(err).NotTo(HaveOccurred())
		defer func() { _ = root.Close() }()
		GinkgoT().Setenv("PATH", dir)
		for _, name := range []string{"docker", "pgrep", "sw_vers", "powershell.exe", "wsl.exe"} {
			Expect(probeCommand(context.Background(), name).Err).To(MatchError(exec.ErrNotFound), name)
			file := name
			if runtime.GOOS == "windows" && filepath.Ext(name) == "" {
				file += ".exe"
			}
			Expect(root.WriteFile(file, nil, 0o700)).To(Succeed())
			cmd := probeCommand(context.Background(), name, "one", "two")
			Expect(cmd.Err).NotTo(HaveOccurred())
			Expect(cmd.Path).To(Equal(filepath.Join(dir, file)))
			Expect(cmd.Args[1:]).To(Equal([]string{"one", "two"}))
		}
		_, err = runProbe(context.Background(), "sh")
		Expect(err).To(MatchError(ContainSubstring("not a Docker Desktop check")))
	})
	It("finds the data that the Windows uninstaller deletes, also after it moved", func() {
		DeferCleanup(types.PinCatalogOSForTesting("windows"))
		local, roaming, moved := GinkgoT().TempDir(), GinkgoT().TempDir(), filepath.Join(GinkgoT().TempDir(), "docker")
		GinkgoT().Setenv("LOCALAPPDATA", local)
		GinkgoT().Setenv("APPDATA", roaming)
		GinkgoT().Setenv("ProgramData", GinkgoT().TempDir())
		Expect(Data()).To(BeEmpty())
		for _, variable := range []string{"LOCALAPPDATA", "APPDATA", "ProgramData"} {
			value := os.Getenv(variable)
			Expect(os.Setenv(variable, "")).To(Succeed())
			Expect(Data()).To(ContainSubstring(variable + " isn't set"))
			Expect(os.Setenv(variable, value)).To(Succeed())
		}
		store := filepath.Join(roaming, "Docker", "settings-store.json")
		Expect(os.MkdirAll(filepath.Dir(store), 0o700)).To(Succeed())
		settings, err := json.Marshal(map[string]any{"CustomWslDistroDir": moved})
		Expect(err).NotTo(HaveOccurred())
		Expect(os.WriteFile(store, settings, 0o600)).To(Succeed())
		Expect(Data()).To(BeEmpty(), "the folder isn't there")
		Expect(os.Mkdir(moved, 0o700)).To(Succeed())
		Expect(Data()).To(Equal(moved))

		By("reading the file that Docker Desktop before 4.35 has")
		older := filepath.Join(filepath.Dir(store), "settings.json")
		Expect(os.Rename(store, older)).To(Succeed())
		Expect(Data()).To(Equal(moved))
		Expect(os.Rename(older, store)).To(Succeed())

		By("not taking a place it can't read for an empty one")
		Expect(os.WriteFile(store, []byte("{"), 0o600)).To(Succeed())
		Expect(Data()).To(ContainSubstring("can't read Docker Desktop's settings"))
		if runtime.GOOS != "windows" {
			Expect(os.Remove(store)).To(Succeed())
			// A file in place of the folder is an error for root too.
			Expect(os.WriteFile(filepath.Join(local, "Docker"), nil, 0o600)).To(Succeed())
			Expect(Data()).To(ContainSubstring("vm-data"))
		}
	})
	It("returns the cancellation instead of a failed check", func() {
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		_, err := runProbe(ctx, "docker", "info")
		Expect(err).To(MatchError(context.Canceled))
	})
	It("does not treat permission errors as stopped", func() {
		infoErr = fs.ErrPermission
		Expect(state()).To(Equal(Denied))
	})
	It("detects an ongoing start on either platform", func() {
		process = "running"
		Expect(state()).To(Equal(Starting))
		p.os = "darwin"
		Expect(state()).To(Equal(Starting))
	})
	DescribeTable("treats license metadata only as a hint", func(data string, want Status) {
		settings = data
		Expect(state()).To(Equal(want))
	}, Entry("unreadable", "", FirstStart), Entry("missing", "{}", FirstStart), Entry("zero", `{"LicenseTermsVersion":0}`, FirstStart), Entry("accepted", `{"LicenseTermsVersion":2}`, NeedsStart), Entry("legacy", `{"licenseTermsVersion":1}`, NeedsStart))
	It("only waits while starting and stops at the first answer or cancellation", func() {
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		Expect(Wait(ctx, NeedsStart)).To(Equal(NeedsStart))
		infoErr = nil
		Expect(wait(ctx, Starting, p.state, time.Millisecond)).To(Equal(Ready))
		cancel()
		Expect(Wait(ctx, Starting)).To(Equal(Starting))
	})
})
