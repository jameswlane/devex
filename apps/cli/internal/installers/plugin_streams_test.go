package installers

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/jameswlane/devex/apps/cli/internal/pluginschema"
	sdk "github.com/jameswlane/devex/packages/plugin-sdk"
)

type ioRecordingExecutor struct {
	runCalls       int
	runIOCalls     int
	installedCalls int
	lastIO         sdk.OperationIO
	resp           sdk.Response
	err            error
	onRun          func()

	store      *pluginschema.Store
	schemaJSON json.RawMessage
}

func newIORecordingExecutor(homeDir string, schemaJSON json.RawMessage) *ioRecordingExecutor {
	e := &ioRecordingExecutor{schemaJSON: schemaJSON}
	if homeDir != "" {
		e.store = pluginschema.NewStore(homeDir, e)
	}
	return e
}

func (e *ioRecordingExecutor) Schemas() *pluginschema.Store { return e.store }

func (e *ioRecordingExecutor) InstalledPlugins(_ context.Context) map[string]sdk.PluginMetadata {
	return map[string]sdk.PluginMetadata{
		"package-manager-apt": {
			PluginInfo: sdk.PluginInfo{
				Name:       "package-manager-apt",
				Version:    "0.2.0",
				APIVersion: sdk.APIVersion,
				Commands:   []sdk.PluginCommand{{Name: sdk.CommandIsInstalled}},
			},
			Path: "/fake/devex-plugin-package-manager-apt",
		},
	}
}

func (e *ioRecordingExecutor) RunPlugin(_ context.Context, _ string, _ sdk.Request) (sdk.Response, error) {
	e.runCalls++
	if e.onRun != nil {
		e.onRun()
	}
	return e.resp, e.err
}

func (e *ioRecordingExecutor) RunPluginWithIO(_ context.Context, _ string, _ sdk.Request, streams sdk.OperationIO) (sdk.Response, error) {
	e.runIOCalls++
	e.lastIO = streams
	if e.onRun != nil {
		e.onRun()
	}
	return e.resp, e.err
}

func (e *ioRecordingExecutor) RunInstalledPlugin(_ context.Context, _ string, req sdk.Request, opts sdk.PluginRunOptions) (sdk.Response, error) {
	if req.Command == sdk.CommandSchema {
		return sdk.Response{Results: []sdk.Result{{Item: "schema", Status: sdk.StatusInstalled, Data: e.schemaJSON}}}, nil
	}
	e.installedCalls++
	e.lastIO = opts.IO
	if e.onRun != nil {
		e.onRun()
	}
	return e.resp, e.err
}

var _ = Describe("Plugin stream overrides (#770)", func() {
	DescribeTable("returns the removal result to the caller", func(method, command string) {
		executor := newIORecordingExecutor("", nil)
		executor.resp = sdk.Response{Results: []sdk.Result{{Item: "docker", Status: sdk.StatusNotInstalled}}}
		installer := &PluginBasedInstaller{method: method, pluginBootstrap: executor}
		resp, err := installer.UninstallCommand(command)
		Expect(err).NotTo(HaveOccurred())
		Expect(resp).To(Equal(executor.resp))
	}, Entry("plugin step", "plugin", "package-manager-docker remove-engine"), Entry("legacy packages", "apt", "docker"))

	oldAptItemSchema := json.RawMessage(`{
		"$schema": "https://json-schema.org/draft/2020-12/schema",
		"type": "object",
		"additionalProperties": false,
		"properties": {
			"item": {
				"type": "object",
				"additionalProperties": false,
				"properties": {
					"id": {"type": "string"},
					"packages": {"type": "array", "items": {"type": "string"}},
					"options": {"type": "object"}
				}
			}
		}
	}`)

	type entryCase struct {
		invoke               func(ctx context.Context, exec *ioRecordingExecutor) error
		defaultUsesIO        bool
		defaultUsesInstalled bool
		defaultIO            func() sdk.OperationIO
		makeResp             func() sdk.Response
		newExec              func() *ioRecordingExecutor
	}

	buildMixedReq := func(command string) sdk.Request {
		validItem, err := BuildProviderItem("jq", map[string]any{"packages": []string{"jq"}})
		Expect(err).NotTo(HaveOccurred())
		badItem, err := BuildProviderItem("bad", map[string]any{"packages": []string{"bad"}, "unknown_field": true})
		Expect(err).NotTo(HaveOccurred())
		req := sdk.NewRequest(command)
		req.Items = []json.RawMessage{validItem, badItem}
		return req
	}

	DescribeTable("routes plugin execution through WithPluginStreams and preserves defaults without it",
		func(tc entryCase) {
			for _, failCall := range []bool{false, true} {
				var stdout, stderr bytes.Buffer
				openCount := 0
				finishCount := 0
				finishDuringRun := -1

				exec := tc.newExec()
				if tc.makeResp != nil {
					exec.resp = tc.makeResp()
				}
				if failCall {
					exec.err = errors.New("plugin failed")
				}
				exec.onRun = func() {
					finishDuringRun = finishCount
				}

				ctx := WithPluginStreams(context.Background(), func() (sdk.OperationIO, func()) {
					openCount++
					return sdk.OperationIO{Stdin: nil, Stdout: &stdout, Stderr: &stderr}, func() {
						finishCount++
					}
				})

				err := tc.invoke(ctx, exec)
				if failCall {
					Expect(err).To(HaveOccurred())
				} else {
					Expect(err).NotTo(HaveOccurred())
				}

				Expect(openCount).To(Equal(1))
				Expect(finishDuringRun).To(Equal(0), "finish must run after the plugin call returns")
				Expect(finishCount).To(Equal(1))
				if tc.defaultUsesInstalled {
					Expect(exec.installedCalls).To(Equal(1))
				} else {
					Expect(exec.runIOCalls).To(Equal(1))
					Expect(exec.runCalls).To(Equal(0))
				}
				Expect(exec.lastIO.Stdin).To(BeNil())
				Expect(exec.lastIO.Stdout).To(Equal(&stdout))
				Expect(exec.lastIO.Stderr).To(Equal(&stderr))
			}

			// Without WithPluginStreams, the legacy call choice and streams are preserved.
			exec := tc.newExec()
			if tc.makeResp != nil {
				exec.resp = tc.makeResp()
			}
			Expect(tc.invoke(context.Background(), exec)).To(Succeed())
			switch {
			case tc.defaultUsesInstalled:
				Expect(exec.installedCalls).To(Equal(1))
				Expect(exec.lastIO).To(Equal(tc.defaultIO()))
			case tc.defaultUsesIO:
				Expect(exec.runIOCalls).To(Equal(1))
				Expect(exec.runCalls).To(Equal(0))
				Expect(exec.lastIO).To(Equal(tc.defaultIO()))
			default:
				Expect(exec.runCalls).To(Equal(1))
				Expect(exec.runIOCalls).To(Equal(0))
			}
		},
		Entry("structured request (non-quiet install)", entryCase{
			newExec: func() *ioRecordingExecutor {
				return newIORecordingExecutor(GinkgoT().TempDir(), oldAptItemSchema)
			},
			makeResp: func() sdk.Response {
				return sdk.Response{Results: []sdk.Result{{Item: "git", Status: sdk.StatusInstalled}}}
			},
			invoke: func(ctx context.Context, exec *ioRecordingExecutor) error {
				item, err := BuildProviderItem("git", map[string]any{"packages": []string{"git"}})
				Expect(err).NotTo(HaveOccurred())
				req := sdk.NewRequest(sdk.CommandInstall)
				req.Items = []json.RawMessage{item}
				_, err = dispatchValidatedProviderRequest(ctx, exec, "package-manager-apt", req, false)
				return err
			},
		}),
		Entry("structured request (quiet is-installed)", entryCase{
			newExec: func() *ioRecordingExecutor {
				return newIORecordingExecutor(GinkgoT().TempDir(), oldAptItemSchema)
			},
			defaultUsesIO: true,
			defaultIO:     func() sdk.OperationIO { return sdk.OperationIO{Stdout: os.Stderr, Stderr: os.Stderr} },
			makeResp: func() sdk.Response {
				return sdk.Response{Results: []sdk.Result{{Item: "git", Status: sdk.StatusInstalled}}}
			},
			invoke: func(ctx context.Context, exec *ioRecordingExecutor) error {
				item, err := BuildProviderItem("git", map[string]any{"packages": []string{"git"}})
				Expect(err).NotTo(HaveOccurred())
				req := sdk.NewRequest(sdk.CommandIsInstalled)
				req.Items = []json.RawMessage{item}
				_, err = dispatchValidatedProviderRequest(ctx, exec, "package-manager-apt", req, true)
				return err
			},
		}),
		Entry("structured request with mixed schema failure (non-quiet)", entryCase{
			newExec: func() *ioRecordingExecutor {
				return newIORecordingExecutor(GinkgoT().TempDir(), oldAptItemSchema)
			},
			makeResp: func() sdk.Response {
				return sdk.Response{Results: []sdk.Result{{Item: "jq", Status: sdk.StatusInstalled}}}
			},
			invoke: func(ctx context.Context, exec *ioRecordingExecutor) error {
				resp, err := dispatchValidatedProviderRequest(ctx, exec, "package-manager-apt", buildMixedReq(sdk.CommandInstall), false)
				if exec.err != nil {
					return err
				}
				// The invalid item fails schema validation even when the valid item succeeds.
				Expect(err).To(HaveOccurred())
				Expect(resp.Results).To(HaveLen(2))
				return nil
			},
		}),
		Entry("structured request with mixed schema failure (quiet)", entryCase{
			newExec: func() *ioRecordingExecutor {
				return newIORecordingExecutor(GinkgoT().TempDir(), oldAptItemSchema)
			},
			defaultUsesIO: true,
			defaultIO:     func() sdk.OperationIO { return sdk.OperationIO{Stdout: os.Stderr, Stderr: os.Stderr} },
			makeResp: func() sdk.Response {
				return sdk.Response{Results: []sdk.Result{{Item: "jq", Status: sdk.StatusInstalled}}}
			},
			invoke: func(ctx context.Context, exec *ioRecordingExecutor) error {
				resp, err := dispatchValidatedProviderRequest(ctx, exec, "package-manager-apt", buildMixedReq(sdk.CommandIsInstalled), true)
				if exec.err != nil {
					return err
				}
				Expect(err).To(HaveOccurred())
				Expect(resp.Results).To(HaveLen(2))
				return nil
			},
		}),
		Entry("InstallPackages", entryCase{
			newExec: func() *ioRecordingExecutor { return newIORecordingExecutor("", nil) },
			invoke: func(ctx context.Context, exec *ioRecordingExecutor) error {
				installer := &PluginBasedInstaller{method: "apt", pluginBootstrap: exec, ctx: ctx}
				return installer.InstallPackages(ctx, "", []string{"git"}, nil)
			},
		}),
		Entry("Install (script-download provider)", entryCase{
			newExec: func() *ioRecordingExecutor { return newIORecordingExecutor("", nil) },
			invoke: func(ctx context.Context, exec *ioRecordingExecutor) error {
				installer := &PluginBasedInstaller{method: "curlpipe", pluginBootstrap: exec, ctx: ctx}
				return installer.Install("https://example.test/install.sh", nil)
			},
		}),
		Entry("Uninstall", entryCase{
			newExec: func() *ioRecordingExecutor { return newIORecordingExecutor("", nil) },
			invoke: func(ctx context.Context, exec *ioRecordingExecutor) error {
				installer := &PluginBasedInstaller{method: "apt", pluginBootstrap: exec, ctx: ctx}
				return installer.Uninstall("git", nil)
			},
		}),
		Entry("plugin command (runPluginCommand)", entryCase{
			newExec:       func() *ioRecordingExecutor { return newIORecordingExecutor("", nil) },
			defaultUsesIO: true,
			defaultIO:     func() sdk.OperationIO { return sdk.OperationIO{Stdin: os.Stdin, Stdout: os.Stderr, Stderr: os.Stderr} },
			invoke: func(ctx context.Context, exec *ioRecordingExecutor) error {
				_, err := runPluginCommand(ctx, exec, "package-manager-mise ensure-installed")
				return err
			},
		}),
		Entry("installed check (IsInstalled / executeQuietly)", entryCase{
			newExec:       func() *ioRecordingExecutor { return newIORecordingExecutor("", nil) },
			defaultUsesIO: true,
			defaultIO:     func() sdk.OperationIO { return sdk.OperationIO{Stdout: os.Stderr, Stderr: os.Stderr} },
			makeResp: func() sdk.Response {
				return sdk.Response{Results: []sdk.Result{{Item: "git", Status: sdk.StatusInstalled}}}
			},
			invoke: func(ctx context.Context, exec *ioRecordingExecutor) error {
				installer := &PluginBasedInstaller{method: "apt", pluginBootstrap: exec, ctx: ctx}
				_, err := installer.IsInstalled("git")
				return err
			},
		}),
		Entry("installed-only plugin query (runInstalledPlugin)", entryCase{
			newExec:              func() *ioRecordingExecutor { return newIORecordingExecutor("", nil) },
			defaultUsesInstalled: true,
			defaultIO:            func() sdk.OperationIO { return sdk.OperationIO{Stdout: os.Stderr, Stderr: os.Stderr} },
			makeResp: func() sdk.Response {
				return sdk.Response{Results: []sdk.Result{{Item: "git", Status: sdk.StatusInstalled}}}
			},
			invoke: func(ctx context.Context, exec *ioRecordingExecutor) error {
				req := sdk.NewRequest(sdk.CommandIsInstalled)
				_, err := runInstalledPlugin(ctx, exec, "package-manager-apt", req, quietPluginIO())
				return err
			},
		}),
	)
})
