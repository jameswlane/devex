package main

import (
	"context"
	"os/exec"
	"strings"
	"testing"

	sdk "github.com/jameswlane/devex/packages/plugin-sdk"
	"github.com/jameswlane/devex/packages/plugin-sdk/sdktest"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

func TestMacPortsPlugin(t *testing.T) {
	RegisterFailHandler(Fail)
	RunSpecs(t, "MacPorts Plugin Suite")
}

// installedAnswers are the answers that are left for port installed.
var installedAnswers []string

// newRecorder fakes commands and hides a MacPorts or Homebrew of the host.
func newRecorder(commands ...string) *sdktest.Recorder {
	originalPort, originalBrew := portPaths, brewPaths
	DeferCleanup(func() { portPaths, brewPaths = originalPort, originalBrew })
	portPaths, brewPaths, installedAnswers = nil, nil, nil

	recorder := sdktest.NewRecorder(GinkgoT(), commands...)
	run := sdk.NewCommandContext
	sdk.NewCommandContext = func(ctx context.Context, name string, args ...string) *exec.Cmd {
		if len(installedAnswers) > 0 && len(args) > 1 && args[0] == "-q" && args[1] == "installed" {
			recorder.Script("port", args, sdktest.Response{Stdout: installedAnswers[0]})
			if len(installedAnswers) > 1 {
				installedAnswers = installedAnswers[1:]
			}
		}
		return run(ctx, name, args...)
	}
	return recorder
}

// scriptInstalled answers each port installed query with the next answer, and
// any later one with the last, as the ports change between two queries.
func scriptInstalled(answers ...string) { installedAnswers = answers }

// request builds a request with one item per entry. Spaces separate the
// packages of an item.
func request(command string, items ...string) *sdktest.RequestBuilder {
	builder := sdktest.NewRequest(command)
	for _, item := range items {
		builder.Item(sdk.PackagesItem{ID: item, Packages: strings.Fields(item)})
	}
	return builder
}

func run(req sdk.Request) (sdk.Response, error) {
	return sdktest.RunProvider(context.Background(), NewMacPortsPlugin(), req)
}

// query and change are the recorded calls of a read and of a change.
func query(args string) sdktest.Call { return sdktest.Call{Args: strings.Fields(args)} }

func change(args string) sdktest.Call {
	return sdktest.Call{Args: strings.Fields(args), ElevationRequested: true}
}

// statuses returns the status of each result under its item.
func statuses(response sdk.Response) map[string]sdk.ResultStatus {
	found := make(map[string]sdk.ResultStatus)
	for _, result := range response.Results {
		found[result.Item] = result.Status
	}
	return found
}
