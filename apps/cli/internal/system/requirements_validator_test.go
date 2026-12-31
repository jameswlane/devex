package system_test

import (
	"context"
	"io"
	"net"
	"runtime"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/jameswlane/devex/apps/cli/internal/system"
	"github.com/jameswlane/devex/apps/cli/internal/types"
	"github.com/jameswlane/devex/apps/cli/internal/utils"
)

var _ = Describe("RequirementsValidator", func() {
	var validator *system.RequirementsValidator

	BeforeEach(func() {
		validator = system.NewRequirementsValidatorWithProbes(utils.CommandExec.RunShellCommand, system.DiskSpaceInfo)
	})

	Describe("ValidateRequirements", func() {
		Context("when validating comprehensive system requirements", func() {
			It("should validate memory requirements", func() {
				requirements := types.SystemRequirements{
					MinMemoryMB: 2048,
				}

				results, err := validator.ValidateRequirementsContext(context.Background(), "TestApp", requirements)
				Expect(err).ToNot(HaveOccurred())
				Expect(results).ToNot(BeEmpty())

				// Find memory requirement result
				var memoryResult *system.ValidationResult
				for _, result := range results {
					if result.Requirement == "Memory >= 2048 MB" {
						memoryResult = &result
						break
					}
				}
				Expect(memoryResult).ToNot(BeNil())
				Expect(memoryResult.Status).To(BeElementOf([]system.ValidationStatus{
					system.ValidationPassed,
					system.ValidationFailed,
					system.ValidationWarning,
				}))
			})

			It("should validate disk space requirements", func() {
				requirements := types.SystemRequirements{
					MinDiskSpaceMB: 1024,
				}

				results, err := validator.ValidateRequirementsContext(context.Background(), "TestApp", requirements)
				Expect(err).ToNot(HaveOccurred())
				Expect(results).ToNot(BeEmpty())

				// Find disk space requirement result
				var diskResult *system.ValidationResult
				for _, result := range results {
					if result.Requirement == "Disk space >= 1024 MB" {
						diskResult = &result
						break
					}
				}
				Expect(diskResult).ToNot(BeNil())
				Expect(diskResult.Status).To(BeElementOf([]system.ValidationStatus{
					system.ValidationPassed,
					system.ValidationFailed,
					system.ValidationWarning,
				}))
			})

			It("should validate version requirements", func() {
				requirements := types.SystemRequirements{
					GitVersion:    "2.0+",
					DockerVersion: "20.10+",
				}

				results, err := validator.ValidateRequirementsContext(context.Background(), "TestApp", requirements)
				Expect(err).ToNot(HaveOccurred())
				Expect(results).ToNot(BeEmpty())

				// Check that version requirements are included
				gitFound := false
				dockerFound := false
				for _, result := range results {
					if result.Requirement == "Git 2.0+" {
						gitFound = true
					}
					if result.Requirement == "Docker 20.10+" {
						dockerFound = true
					}
				}
				Expect(gitFound).To(BeTrue())
				Expect(dockerFound).To(BeTrue())
			})

			It("should validate required commands", func() {
				requirements := types.SystemRequirements{
					RequiredCommands: []string{"curl", "wget", "unzip"},
				}

				results, err := validator.ValidateRequirementsContext(context.Background(), "TestApp", requirements)
				Expect(err).ToNot(HaveOccurred())
				Expect(results).To(HaveLen(3))

				for _, result := range results {
					Expect(result.Requirement).To(MatchRegexp("Command '.+' available"))
					Expect(result.Status).To(BeElementOf([]system.ValidationStatus{
						system.ValidationPassed,
						system.ValidationFailed,
					}))
				}
			})

			It("should validate required services", func() {
				requirements := types.SystemRequirements{
					RequiredServices: []string{"docker", "ssh"},
				}

				results, err := validator.ValidateRequirementsContext(context.Background(), "TestApp", requirements)
				Expect(err).ToNot(HaveOccurred())
				Expect(results).To(HaveLen(2))

				for _, result := range results {
					Expect(result.Requirement).To(MatchRegexp("Service '.+' running"))
					Expect(result.Status).To(BeElementOf([]system.ValidationStatus{
						system.ValidationPassed,
						system.ValidationFailed,
					}))
				}
			})

			It("should validate required ports", func() {
				requirements := types.SystemRequirements{
					RequiredPorts: []int{8080, 9000, 3000},
				}

				results, err := validator.ValidateRequirementsContext(context.Background(), "TestApp", requirements)
				Expect(err).ToNot(HaveOccurred())
				Expect(results).To(HaveLen(3))

				for _, result := range results {
					Expect(result.Requirement).To(MatchRegexp("Port \\d+ available"))
					Expect(result.Status).To(BeElementOf([]system.ValidationStatus{
						system.ValidationPassed,
						system.ValidationFailed,
					}))
				}
			})

			It("distinguishes a port in use from a free one", func() {
				listener, err := net.Listen("tcp", "127.0.0.1:0")
				Expect(err).ToNot(HaveOccurred())
				DeferCleanup(func() { _ = listener.Close() })
				address, ok := listener.Addr().(*net.TCPAddr)
				Expect(ok).To(BeTrue())
				requirements := types.SystemRequirements{RequiredPorts: []int{address.Port}}

				results, err := validator.ValidateRequirementsContext(context.Background(), "TestApp", requirements)
				Expect(err).ToNot(HaveOccurred())
				Expect(results).To(HaveLen(1))
				Expect(results[0].Status).To(Equal(system.ValidationFailed))

				Expect(listener.Close()).To(Succeed())
				results, err = validator.ValidateRequirementsContext(context.Background(), "TestApp", requirements)
				Expect(err).ToNot(HaveOccurred())
				Expect(results[0].Status).To(Equal(system.ValidationPassed), results[0].Message)
			})

			// macOS lets a listen on every interface succeed while one address is taken.
			DescribeTable("finds a port held on a single local address and frees it once the server closed",
				func(localHost func() string) {
					host := localHost()
					listener, err := net.Listen("tcp", net.JoinHostPort(host, "0"))
					if err != nil {
						Skip("cannot listen on " + host + ": " + err.Error())
					}
					DeferCleanup(func() { _ = listener.Close() })
					address, ok := listener.Addr().(*net.TCPAddr)
					Expect(ok).To(BeTrue())
					requirements := types.SystemRequirements{RequiredPorts: []int{address.Port}}

					results, err := validator.ValidateRequirementsContext(context.Background(), "TestApp", requirements)
					Expect(err).ToNot(HaveOccurred())
					Expect(results[0].Status).To(Equal(system.ValidationFailed), "%s holds the port", host)

					// The side that closes first keeps the address in TIME_WAIT.
					client, err := net.DialTimeout("tcp", listener.Addr().String(), 5*time.Second)
					Expect(err).ToNot(HaveOccurred())
					DeferCleanup(func() { _ = client.Close() })
					served, err := listener.Accept()
					Expect(err).ToNot(HaveOccurred())
					Expect(served.Close()).To(Succeed())
					_, err = client.Read(make([]byte, 1))
					Expect(err).To(MatchError(io.EOF))
					Expect(client.Close()).To(Succeed())
					Expect(listener.Close()).To(Succeed())

					results, err = validator.ValidateRequirementsContext(context.Background(), "TestApp", requirements)
					Expect(err).ToNot(HaveOccurred())
					Expect(results[0].Status).To(Equal(system.ValidationPassed), results[0].Message)
				},
				Entry("the network address", func() string {
					addresses, err := net.InterfaceAddrs()
					Expect(err).ToNot(HaveOccurred())
					for _, address := range addresses {
						if network, ok := address.(*net.IPNet); ok && network.IP.To4() != nil && network.IP.IsPrivate() {
							return network.IP.String()
						}
					}
					Skip("this machine has no private IPv4 address")
					return ""
				}),
				Entry("an IPv6 link-local address", func() string {
					if runtime.GOOS != "darwin" {
						Skip("only macOS gives its loopback interface a link-local address")
					}
					return "fe80::1%lo0"
				}),
			)

			It("should validate required environment variables", func() {
				requirements := types.SystemRequirements{
					RequiredEnvVars: []string{"HOME", "USER", "CUSTOM_VAR"},
				}

				results, err := validator.ValidateRequirementsContext(context.Background(), "TestApp", requirements)
				Expect(err).ToNot(HaveOccurred())
				Expect(results).To(HaveLen(3))

				for _, result := range results {
					Expect(result.Requirement).To(MatchRegexp("Environment variable '.+' set"))
					Expect(result.Status).To(BeElementOf([]system.ValidationStatus{
						system.ValidationPassed,
						system.ValidationFailed,
					}))
				}
			})

			It("should handle complex requirements with multiple validations", func() {
				requirements := types.SystemRequirements{
					MinMemoryMB:      2048,
					MinDiskSpaceMB:   1024,
					DockerVersion:    "20.10+",
					GitVersion:       "2.0+",
					GoVersion:        "1.19+",
					RequiredCommands: []string{"curl", "git"},
					RequiredServices: []string{"docker"},
					RequiredPorts:    []int{8080},
					RequiredEnvVars:  []string{"HOME"},
				}

				results, err := validator.ValidateRequirementsContext(context.Background(), "ComplexApp", requirements)
				Expect(err).ToNot(HaveOccurred())

				// Should have at least 9 validation results
				Expect(len(results)).To(BeNumerically(">=", 9))

				// Verify no unknown statuses
				for _, result := range results {
					Expect(result.Status).To(BeElementOf([]system.ValidationStatus{
						system.ValidationPassed,
						system.ValidationFailed,
						system.ValidationWarning,
						system.ValidationSkipped,
					}))
				}
			})

			It("should return empty results when no requirements are specified", func() {
				requirements := types.SystemRequirements{}

				results, err := validator.ValidateRequirementsContext(context.Background(), "EmptyApp", requirements)
				Expect(err).ToNot(HaveOccurred())
				Expect(results).To(BeEmpty())
			})
		})
	})

	Describe("ValidationStatus String method", func() {
		It("should return correct string representations", func() {
			Expect(system.ValidationPassed.String()).To(Equal("PASSED"))
			Expect(system.ValidationFailed.String()).To(Equal("FAILED"))
			Expect(system.ValidationWarning.String()).To(Equal("WARNING"))
			Expect(system.ValidationSkipped.String()).To(Equal("SKIPPED"))
		})

		It("should handle unknown status", func() {
			unknownStatus := system.ValidationStatus(999)
			Expect(unknownStatus.String()).To(Equal("UNKNOWN"))
		})
	})
})
