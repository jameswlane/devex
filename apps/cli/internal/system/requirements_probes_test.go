package system_test

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"

	"github.com/jameswlane/devex/apps/cli/internal/system"
	"github.com/jameswlane/devex/apps/cli/internal/types"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

var _ = Describe("Requirement probes", func() {
	DescribeTable("classifies read-only probes", func(memory string, disk int, probeErr error, req types.SystemRequirements, status system.ValidationStatus) {
		validator := system.NewRequirementsValidatorWithProbes(func(command string) (string, error) {
			if strings.Contains(command, "MemTotal") {
				return memory, probeErr
			}
			if strings.Contains(command, "--version") {
				return "git version 2.45.0", probeErr
			}
			return "", probeErr
		}, func(string) (int, error) { return disk, nil })
		results, err := validator.ValidateRequirementsContext(context.Background(), "example", req)
		Expect(err).NotTo(HaveOccurred())
		Expect(results).NotTo(BeEmpty())
		for _, result := range results {
			Expect(result.Status).To(Equal(status))
		}
	},
		Entry("compatible memory and disk", "MemTotal: 4194304 kB", 8192, nil, types.SystemRequirements{MinMemoryMB: 2048, MinDiskSpaceMB: 1024}, system.ValidationPassed),
		Entry("insufficient resources", "MemTotal: 1024 kB", 1, nil, types.SystemRequirements{MinMemoryMB: 2048, MinDiskSpaceMB: 1024}, system.ValidationFailed),
		Entry("absent command", "", 0, errors.New("missing"), types.SystemRequirements{RequiredCommands: []string{"missing"}}, system.ValidationFailed),
		Entry("unsupported tools", "", 0, nil, types.SystemRequirements{RubyVersion: "3.0+", JavaVersion: "17+", KubectlVersion: "1.0+"}, system.ValidationSkipped),
		Entry("unavailable memory probe", "", 0, errors.New("unavailable"), types.SystemRequirements{MinMemoryMB: 1024}, system.ValidationWarning),
		Entry("supported version check", "", 0, nil, types.SystemRequirements{GitVersion: "2.0+"}, system.ValidationPassed),
		Entry("old supported version", "", 0, nil, types.SystemRequirements{GitVersion: "99.0+"}, system.ValidationFailed),
	)
	It("retains supported version checks using fake tool output", func() {
		outputs := map[string]string{
			"which docker": "/usr/bin/docker",
			"docker version --format '{{.Client.Version}}'": "26.0.0",
			"docker compose version --short":                "2.24.0",
			"go version":                                    "go version go1.22.0 linux/amd64",
			"node --version":                                "v20.0.0",
			"python3 --version":                             "Python 3.12.0",
			"git --version":                                 "git version 2.45.0",
		}
		validator := system.NewRequirementsValidatorWithProbes(func(command string) (string, error) {
			output, ok := outputs[command]
			Expect(ok).To(BeTrue(), command)
			return output, nil
		}, nil)
		results, err := validator.ValidateRequirementsContext(context.Background(), "example", types.SystemRequirements{DockerVersion: "20.0+", DockerComposeVersion: "2.0+", GoVersion: "1.20+", NodeVersion: "18.0+", PythonVersion: "3.10+", GitVersion: "2.30+"})
		Expect(err).NotTo(HaveOccurred())
		Expect(results).To(HaveLen(6))
		for _, result := range results {
			Expect(result.Status).To(Equal(system.ValidationPassed), result.Message)
		}
	})
	It("permits warning-only disk probes and provides a remedy", func() {
		validator := system.NewRequirementsValidatorWithProbes(func(string) (string, error) { return "", errors.New("unavailable") }, func(string) (int, error) { return 0, errors.New("unavailable") })
		results, err := validator.ValidateRequirementsContext(context.Background(), "example", types.SystemRequirements{MinDiskSpaceMB: 1024})
		Expect(err).NotTo(HaveOccurred())
		Expect(results).NotTo(ContainElement(HaveField("Status", system.ValidationFailed)))
		Expect(results).To(HaveLen(1))
		Expect(results[0].Status).To(Equal(system.ValidationWarning))
		Expect(results[0].Suggestion).NotTo(BeEmpty())
	})
	It("never sends service options to a probe", func() {
		validator := system.NewRequirementsValidatorWithProbes(func(string) (string, error) {
			Fail("invalid service must not run a command")
			return "", nil
		}, nil)
		results, err := validator.ValidateRequirementsContext(context.Background(), "example", types.SystemRequirements{RequiredServices: []string{"--full-restart"}})
		Expect(err).NotTo(HaveOccurred())
		Expect(results).To(ContainElement(HaveField("Status", system.ValidationFailed)))
	})
	It("quotes configured command and service names as literal shell arguments", func() {
		var commands []string
		validator := system.NewRequirementsValidatorWithProbes(func(command string) (string, error) {
			commands = append(commands, command)
			return "", nil
		}, nil)
		_, err := validator.ValidateRequirementsContext(context.Background(), "example", types.SystemRequirements{RequiredCommands: []string{"tool'; touch /tmp/unwanted"}, RequiredServices: []string{"db; reboot"}})
		Expect(err).NotTo(HaveOccurred())
		Expect(commands).To(Equal([]string{"command -v 'tool'\"'\"'; touch /tmp/unwanted'", "systemctl is-active -- 'db; reboot'"}))
	})
	It("reports skipped requirements and permits installation", func() {
		var messages []string
		err := system.CheckApplicationRequirements(context.Background(), "example", types.SystemRequirements{RubyVersion: "3.0+"}, func(message string) { messages = append(messages, message) })
		Expect(err).NotTo(HaveOccurred())
		Expect(messages).To(ContainElement(And(ContainSubstring("SKIPPED Ruby 3.0+"), ContainSubstring("Manually verify"))))
	})
	It("returns cancellation before probing", func() {
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		Expect(system.CheckApplicationRequirements(ctx, "example", types.SystemRequirements{}, nil)).To(MatchError(context.Canceled))
	})

	Describe("conflicting_packages requirement (#778)", func() {
		errWithCode := func(code int, msg string) error {
			return fakeExitCodeError{code: code, msg: msg}
		}

		DescribeTable("classifies dpkg-query package states",
			func(output string, probeErr error, expected system.ValidationStatus) {
				var seen []string
				validator := system.NewRequirementsValidatorWithProbes(func(command string) (string, error) {
					seen = append(seen, command)
					if command == "command -v dpkg-query" {
						return "/usr/bin/dpkg-query\n", nil
					}
					return output, probeErr
				}, nil)
				results, err := validator.ValidateRequirementsContext(context.Background(), "Docker", types.SystemRequirements{
					ConflictingPackages: []string{"containerd"},
				})
				Expect(err).NotTo(HaveOccurred())
				Expect(results).To(HaveLen(1))
				Expect(results[0].Status).To(Equal(expected))
				Expect(seen).To(ContainElement("dpkg-query -W -f='${db:Status-Status}\\n' 'containerd'"))
			},
			Entry("not-installed is absent", "not-installed\n", nil, system.ValidationPassed),
			Entry("config-files is absent", "config-files\n", nil, system.ValidationPassed),
			Entry("no such package (exit 1) is absent", "dpkg-query: no packages found matching containerd\n", errWithCode(1, "exit status 1"), system.ValidationPassed),
			Entry("installed conflicts", "installed\n", nil, system.ValidationFailed),
			Entry("half-installed conflicts", "half-installed\n", nil, system.ValidationFailed),
			Entry("unpacked conflicts", "unpacked\n", nil, system.ValidationFailed),
			Entry("half-configured conflicts", "half-configured\n", nil, system.ValidationFailed),
			Entry("triggers-awaited conflicts", "triggers-awaited\n", nil, system.ValidationFailed),
			Entry("triggers-pending conflicts", "triggers-pending\n", nil, system.ValidationFailed),
		)

		It("skips or warns without failing when dpkg-query is absent on the host", func() {
			validator := system.NewRequirementsValidatorWithProbes(func(command string) (string, error) {
				if command == "command -v dpkg-query" {
					return "", errors.New("not found")
				}
				Fail("dpkg-query must not be invoked when missing")
				return "", nil
			}, nil)
			results, err := validator.ValidateRequirementsContext(context.Background(), "Docker", types.SystemRequirements{
				ConflictingPackages: []string{"containerd", "runc"},
			})
			Expect(err).NotTo(HaveOccurred())
			Expect(results).NotTo(ContainElement(HaveField("Status", system.ValidationFailed)))
			Expect(results).To(HaveLen(1))
			Expect(results[0].Status).To(BeElementOf(system.ValidationSkipped, system.ValidationWarning))
		})

		It("fails with the reason when dpkg-query fails for another reason (exit 2)", func() {
			validator := system.NewRequirementsValidatorWithProbes(func(command string) (string, error) {
				if command == "command -v dpkg-query" {
					return "/usr/bin/dpkg-query\n", nil
				}
				return "dpkg-query: error: parsing file '/var/lib/dpkg/status' near line 1\n", errWithCode(2, "exit status 2")
			}, nil)
			results, err := validator.ValidateRequirementsContext(context.Background(), "Docker", types.SystemRequirements{
				ConflictingPackages: []string{"containerd"},
			})
			Expect(err).NotTo(HaveOccurred())
			Expect(results).To(ContainElement(HaveField("Status", system.ValidationFailed)))
			Expect(results).To(HaveLen(1))
			Expect(results[0].Status).To(Equal(system.ValidationFailed))
			Expect(results[0].Message).To(ContainSubstring("parsing file '/var/lib/dpkg/status'"))
		})

		It("rejects invalid conflicting package names before running any command", func() {
			validator := system.NewRequirementsValidatorWithProbes(func(string) (string, error) {
				Fail("invalid package name must not run a command")
				return "", nil
			}, nil)
			for _, bad := range []string{"", "--option", "pkg; rm -rf /", "pkg'$(id)'"} {
				_, err := validator.ValidateRequirementsContext(context.Background(), "Docker", types.SystemRequirements{
					ConflictingPackages: []string{bad},
				})
				Expect(err).To(HaveOccurred(), bad)
			}
		})

		It("emits one result naming all installed conflicts and formats the CheckApplicationRequirements error with the remove command", func() {
			if runtime.GOOS == "windows" {
				Skip("POSIX shell fake dpkg-query")
			}
			bin := GinkgoT().TempDir()
			script := "#!/bin/sh\n" +
				"pkg=\"$3\"\n" +
				"case \"$pkg\" in\n" +
				"  containerd|runc) echo installed; exit 0 ;;\n" +
				"  docker.io) echo config-files; exit 0 ;;\n" +
				"  *) echo \"dpkg-query: no packages found matching $pkg\" >&2; exit 1 ;;\n" +
				"esac\n"
			Expect(os.WriteFile(filepath.Join(bin, "dpkg-query"), []byte(script), 0o755)).To(Succeed())
			GinkgoT().Setenv("PATH", bin+":/usr/bin:/bin")

			var reported []string
			err := system.CheckApplicationRequirements(context.Background(), "Docker", types.SystemRequirements{
				ConflictingPackages: []string{"docker.io", "containerd", "runc", "podman-docker"},
			}, func(msg string) { reported = append(reported, msg) })

			Expect(err).To(MatchError("Docker system requirements failed: containerd, runc conflict with this install; nothing was changed. Remove them with `sudo apt-get remove containerd runc`, then run this again"))
			Expect(reported).To(HaveLen(1))
			Expect(reported[0]).To(ContainSubstring("containerd, runc"))
			Expect(reported[0]).To(ContainSubstring("sudo apt-get remove containerd runc"))
		})
	})
})

type fakeExitCodeError struct {
	code int
	msg  string
}

func (e fakeExitCodeError) Error() string { return e.msg }
func (e fakeExitCodeError) ExitCode() int { return e.code }
