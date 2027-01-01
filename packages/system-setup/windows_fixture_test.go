package main

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"os"
	"os/user"
	"path/filepath"
	"strings"

	sdk "github.com/jameswlane/devex/packages/plugin-sdk"
	"github.com/jameswlane/devex/packages/plugin-sdk/sdktest"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

// windowsHost stands in for PowerShell. It applies the Windows rule that only an
// elevated terminal runs administrator operations, and passes the rest to answer.
type windowsHost struct {
	home     string
	elevated bool
	plans    []sdk.ExecutionPlan
	// answer gets the script without its common start and end, and its input. What it
	// returns is reported as the script's lines.
	answer func(script string, input []byte) ([]any, error)
	// cut stops the script before it reports its end.
	cut bool
}

func newWindowsHost() *windowsHost {
	host := &windowsHost{home: isolateHome()}
	GinkgoT().Setenv("DEVEX_DRY_RUN", "")
	oldAdapter, oldResolver := sdk.DefaultPrivilegeAdapter, sdk.NewPrivilegeResolver
	sdk.DefaultPrivilegeAdapter = host
	sdk.NewPrivilegeResolver = func() sdk.PrivilegeResolver {
		return sdk.PrivilegeResolver{
			Elevated: host.elevated,
			CurrentUser: func() (*user.User, error) {
				return &user.User{Username: "alice", Uid: "S-1-5-21", HomeDir: host.home}, nil
			},
			LookupUser: func(string) (*user.User, error) { return nil, errors.New("unexpected account lookup") },
			Getenv:     func(string) string { return "" },
		}
	}
	DeferCleanup(func() { sdk.DefaultPrivilegeAdapter, sdk.NewPrivilegeResolver = oldAdapter, oldResolver })
	return host
}

func (h *windowsHost) Run(_ context.Context, plan sdk.ExecutionPlan, streams sdk.OperationIO) error {
	if (plan.Privilege.Scope == sdk.ScopeSystem) != h.elevated {
		return sdk.NewAuthorizationRequiredError("wrong terminal for this scope", nil)
	}
	h.plans = append(h.plans, plan)
	Expect(plan.Name).To(HaveSuffix(`\System32\WindowsPowerShell\v1.0\powershell.exe`))
	Expect(plan.Args[:3]).To(Equal([]string{"-NoProfile", "-NonInteractive", "-Command"}))
	script := strings.TrimSuffix(strings.TrimPrefix(plan.Args[3], windowsScriptStart), windowsScriptEnd)
	Expect(plan.Env).To(HaveLen(1))
	lines, err := h.answer(script, []byte(strings.TrimPrefix(plan.Env[0], windowsInputVariable+"=")))
	if err == nil && !h.cut {
		lines = append(lines, map[string]any{"done": true})
	}
	for _, line := range lines {
		data, marshalErr := json.Marshal(line)
		Expect(marshalErr).NotTo(HaveOccurred())
		_, _ = io.WriteString(streams.Stdout, windowsLineMarker+base64.StdEncoding.EncodeToString(data)+"\r\n")
	}
	return err
}

func (h *windowsHost) writeConfig(content string) {
	path := userWindowsConfigPath(sdk.PathsForHome(h.home))
	Expect(os.MkdirAll(filepath.Dir(path), 0o750)).To(Succeed())
	Expect(os.WriteFile(path, []byte(content), 0o600)).To(Succeed())
}

func (h *windowsHost) records(command string) []string {
	matches, err := filepath.Glob(filepath.Join(sdk.PathsForHome(h.home).Backups(), "system", command+"-*.json"))
	Expect(err).NotTo(HaveOccurred())
	return matches
}

// run executes a command as Windows and returns its results and output.
func (h *windowsHost) run(command string, settings map[string]any) (sdk.Response, string, error) {
	plugin := NewSystemSetupPlugin()
	plugin.goos = "windows"
	return h.runPlugin(plugin, sdktest.NewRequest(command).Settings(settings).Build())
}

func (h *windowsHost) runPlugin(plugin *SystemSetupPlugin, request sdk.Request) (sdk.Response, string, error) {
	var response sdk.Response
	var err error
	output := sdktest.CaptureStdout(GinkgoT(), func() {
		response, err = sdktest.RunProvider(context.Background(), plugin, request)
	})
	return response, output, err
}

func statusOf(response sdk.Response, item string) sdk.ResultStatus {
	result, ok := response.ResultFor(item)
	Expect(ok).To(BeTrue(), "no result for %s in %v", item, response.Results)
	return result.Status
}
