package main_test

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
	"strings"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	main "github.com/jameswlane/devex/packages/package-manager-rpm"
	sdk "github.com/jameswlane/devex/packages/plugin-sdk"
	"github.com/jameswlane/devex/packages/plugin-sdk/sdktest"
	"github.com/jameswlane/devex/packages/plugin-sdk/sdktest/rpmtest"
)

func executableFor(contract operationContract) string {
	_ = contract
	return "rpm"
}

func elevatedResolver(home string) func() sdk.PrivilegeResolver {
	return func() sdk.PrivilegeResolver {
		return sdk.PrivilegeResolver{
			Elevated: true,
			CurrentUser: func() (*user.User, error) {
				return &user.User{Username: "root", Uid: "0", Gid: "0", HomeDir: "/root"}, nil
			},
			LookupUser: func(name string) (*user.User, error) {
				if name != "builder" {
					return nil, fmt.Errorf("unknown account %q", name)
				}
				return &user.User{Username: "builder", Uid: "1001", Gid: "1001", HomeDir: home}, nil
			},
			Getenv: os.Getenv,
		}
	}
}

var _ = Describe("RPM execution boundary", func() {
	var (
		checkedPath func() string
		plugin      *main.RpmPlugin
		recorder    *sdktest.Recorder
	)

	expectAuthorization := func(err error, kind sdk.AuthorizationKind) {
		GinkgoHelper()
		var auth *sdk.AuthorizationError
		Expect(errors.As(err, &auth)).To(BeTrue(), "expected an authorization error, got %v", err)
		Expect(auth.Kind).To(Equal(kind))
	}

	It("returns an actionable error instead of exiting when the native tool is missing", func() {
		recorder = sdktest.NewRecorder(GinkgoT())
		plugin = main.NewRpmPlugin()
		for _, contract := range contracts {
			_, err := sdktest.RunProvider(context.Background(), plugin, rpmReq(contract.command, contract.args...))
			Expect(err).To(MatchError(ContainSubstring("rpm is not available on this system; this plugin requires an RPM-based distribution")), contract.command)
		}
		Expect(recorder.Calls("sudo")).To(BeEmpty())
	})

	It("still explains unsupported operations when the native tool is missing", func() {
		recorder = sdktest.NewRecorder(GinkgoT())
		plugin = main.NewRpmPlugin()
		for command, guidance := range unsupported {
			_, err := sdktest.RunProvider(context.Background(), plugin, sdktest.NewRequest(command).Build())
			Expect(err).To(MatchError(ContainSubstring(guidance)), command)
		}
		Expect(recorder.Calls("sudo")).To(BeEmpty())
	})

	Context("with the default sudo adapter", func() {
		BeforeEach(func() {
			recorder = rpmRecorder()
			checkedPath = rpmtest.TrackCheckedPath()
			plugin = main.NewRpmPlugin()
		})

		for _, contract := range contracts {
			contract := contract
			if !contract.elevated {
				continue
			}
			executable := executableFor(contract)

			It(fmt.Sprintf("reports a sudo denial for %s as an authorization error without running %s", contract.command, executable), func() {
				original := sdk.NewCommandContext
				sdk.NewCommandContext = func(ctx context.Context, name string, args ...string) *exec.Cmd {
					if strings.TrimSuffix(filepath.Base(name), ".exe") == "sudo" {
						recorder.Script("sudo", args, sdktest.Response{ExitCode: 1, Stderr: "sudo: a password is required\n"})
					}
					return original(ctx, name, args...)
				}
				DeferCleanup(func() { sdk.NewCommandContext = original })
				_, err := plugin.ExecuteRequest(context.Background(), rpmReq(contract.command, contract.args...), nil)
				expectAuthorization(err, sdk.AuthorizationDenied)
				Expect(sdk.ExitStatus(err)).To(Equal(1))
				Expect(recorder.Calls(executable)).To(BeEmpty())
			})

			It(fmt.Sprintf("keeps a native exit 42 from %s distinct from authorization", contract.command), func() {
				recorder.Fallback(executable, sdktest.Response{ExitCode: 42, Stderr: "native failure\n"})
				var stdout, stderr bytes.Buffer
				_, exitCode, err := sdktest.RunProviderWithIO(context.Background(), plugin, rpmReq(contract.command, contract.args...), &stdout, &stderr)
				Expect(err).NotTo(HaveOccurred())
				Expect(exitCode).To(Equal(42))
				Expect(stderr.String()).NotTo(ContainSubstring("DEVEX_AUTHORIZATION_ERROR="))
				Expect(recorder.Calls(executable)).To(Equal([]sdktest.Call{{Args: contract.expected(checkedPath), ElevationRequested: true}}))
			})

			It(fmt.Sprintf("requires authorization for %s when sudo is unavailable", contract.command), func() {
				sdk.DefaultPrivilegeAdapter = sdk.UnixSudoAdapter{LookPath: func(string) (string, error) { return "", exec.ErrNotFound }}
				_, err := plugin.ExecuteRequest(context.Background(), rpmReq(contract.command, contract.args...), nil)
				expectAuthorization(err, sdk.AuthorizationRequired)
				Expect(recorder.Calls(executable)).To(BeEmpty())
				Expect(recorder.Calls("sudo")).To(BeEmpty())
			})
		}
	})

	Context("when DevEx already runs elevated from sudo", func() {
		var home string

		BeforeEach(func() {
			recorder = rpmRecorder()
			checkedPath = rpmtest.TrackCheckedPath()
			plugin = main.NewRpmPlugin()
			home = GinkgoT().TempDir()
			GinkgoT().Setenv("SUDO_USER", "builder")
			sdk.NewPrivilegeResolver = elevatedResolver(home)
		})

		It("reads the private verified copy as its owner before querying the installed package as the user", func() {
			query := []string{"--query", "--package", "--nomanifest", "--noglob", "--queryformat", "%{NAME}"}
			recorder.Fallback("rpm", sdktest.Response{Stdout: "git"})
			installed := []string{"-n", "-H", "-u", "builder", "--", "env", "HOME=" + home, "USER=builder", "LOGNAME=builder", "LC_ALL=C", "rpm", "--query", "git"}
			recorder.Script("sudo", installed, sdktest.Response{})
			resp, err := sdktest.RunProvider(context.Background(), plugin, rpmReq(sdk.CommandEnsureInstalled, "testdata/git.rpm"))
			Expect(err).NotTo(HaveOccurred())
			Expect(resp.Results[0].Status).To(Equal(sdk.StatusAlreadyInstalled))
			Expect(recorder.Calls("rpm")).To(HaveExactElements(sdktest.Call{Args: append(query, checkedPath())}))
			Expect(recorder.Calls("sudo")).To(HaveExactElements(sdktest.Call{Args: installed}))
		})

		for _, contract := range contracts {
			contract := contract
			executable := executableFor(contract)
			if contract.elevated {
				It(fmt.Sprintf("runs %s directly without requesting another elevation", contract.command), func() {
					_, err := sdktest.RunProvider(context.Background(), plugin, rpmReq(contract.command, contract.args...))
					Expect(err).NotTo(HaveOccurred())
					Expect(recorder.Calls(executable)).To(Equal([]sdktest.Call{{Args: contract.expected(checkedPath)}}))
					Expect(recorder.Calls("sudo")).To(BeEmpty())
				})
				continue
			}

			It(fmt.Sprintf("runs %s as the invoking user instead of root", contract.command), func() {
				switchArgv := append([]string{"-n", "-H", "-u", "builder", "--", "env", "HOME=" + home, "USER=builder", "LOGNAME=builder"}, contract.env...)
				switchArgv = append(append(switchArgv, executable), contract.nativeArgv...)
				recorder.Script("sudo", switchArgv, sdktest.Response{})
				_, err := sdktest.RunProvider(context.Background(), plugin, rpmReq(contract.command, contract.args...))
				Expect(err).NotTo(HaveOccurred())
				Expect(recorder.Calls("sudo")).To(Equal([]sdktest.Call{{Args: switchArgv}}))
				Expect(recorder.Calls(executable)).To(BeEmpty())
			})

			It(fmt.Sprintf("rejects %s as root without an invoking user before native execution", contract.command), func() {
				GinkgoT().Setenv("SUDO_USER", "")
				_, err := plugin.ExecuteRequest(context.Background(), rpmReq(contract.command, contract.args...), nil)
				expectAuthorization(err, sdk.AuthorizationRequired)
				Expect(err.Error()).To(ContainSubstring("user-scope operations cannot run as root"))
				Expect(recorder.Calls(executable)).To(BeEmpty())
				Expect(recorder.Calls("sudo")).To(BeEmpty())
			})
		}
	})
})
