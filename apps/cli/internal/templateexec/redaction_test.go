package templateexec_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/user"
	"path/filepath"
	goruntime "runtime"
	"strconv"
	"strings"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/jameswlane/devex/apps/cli/internal/pluginschema"
	"github.com/jameswlane/devex/apps/cli/internal/redact"
	"github.com/jameswlane/devex/apps/cli/internal/templateexec"
	"github.com/jameswlane/devex/apps/cli/internal/templates"
	"github.com/jameswlane/devex/apps/cli/internal/types"
	sdk "github.com/jameswlane/devex/packages/plugin-sdk"
)

type secretHookAdapter struct {
	output string
}

func (a secretHookAdapter) Run(_ context.Context, _ sdk.ExecutionPlan, streams sdk.OperationIO) error {
	if streams.Stdout != nil {
		_, _ = io.WriteString(streams.Stdout, a.output)
	}
	return nil
}

type secretUndoFake struct {
	secret string
	cancel context.CancelFunc
}

func (f *secretUndoFake) ExecuteStep(_ context.Context, s templates.PlannedStep) (map[string]any, error) {
	if s.ID == "boom" {
		if f.cancel != nil {
			f.cancel()
		}
		return nil, errors.New("step boom")
	}
	return nil, nil
}

func (f *secretUndoFake) PrepareCompensation(_ context.Context, s templates.PlannedStep) (templateexec.Compensation, error) {
	return templateexec.Compensation{Kind: "fake", Target: s.ID}, nil
}

func (f *secretUndoFake) Compensate(_ context.Context, c templateexec.Compensation) error {
	return fmt.Errorf("undo %s failed with %s", c.Target, f.secret)
}

// lateSchemaExecutor installs its plugin only when asked to prepare it, as on
// a machine that has never used the plugin.
type lateSchemaExecutor struct {
	schemaAdvertisingPluginExecutor
	prepared []string
	settings map[string]any
}

func (e *lateSchemaExecutor) PluginSettings(string) map[string]any { return e.settings }

func (e *lateSchemaExecutor) PreparePlugin(_ context.Context, name, _ string) error {
	e.prepared = append(e.prepared, name)
	e.installed[name] = sdk.PluginMetadata{PluginInfo: sdk.PluginInfo{Name: name, Version: "1.0.0"}}
	return nil
}

func captureStderr(fn func()) string {
	r, w, err := os.Pipe()
	Expect(err).NotTo(HaveOccurred())
	orig := os.Stderr
	os.Stderr = w
	defer func() {
		os.Stderr = orig
		_ = w.Close()
		_ = r.Close()
	}()

	done := make(chan string, 1)
	go func() {
		data, _ := io.ReadAll(r)
		done <- string(data)
	}()

	fn()
	Expect(w.Close()).To(Succeed())
	os.Stderr = orig
	return <-done
}

var _ = Describe("Template execution sensitive output and error redaction", func() {
	It("redacts path-cleaned sensitive answers in file step errors, saved run, and operation (#1285)", func() {
		store := newMemoryStateStore()
		rt := templateexec.NewExecutionRuntime(store, nil)

		dir := GinkgoT().TempDir()
		rawAnswer := "se//cret"
		cleanedAnswer := filepath.Clean(rawAnswer)
		// A directory where the file should go fails on every platform.
		Expect(os.MkdirAll(filepath.Join(dir, cleanedAnswer, "f"), 0o700)).To(Succeed())
		dest := dir + "/" + rawAnswer + "/f"

		plan := templates.ExecutionPlan{
			ID:              "run-clean-path",
			TemplateID:      "clean-path",
			Action:          templates.LifecycleInstall,
			SensitiveValues: []string{rawAnswer},
			Steps: []templates.PlannedStep{{
				ID:   "w",
				Type: templates.StepTypeFile,
				Request: templates.ExecutionRequest{
					Command: "write",
					Metadata: map[string]any{
						"destination": dest,
						"content":     "x",
					},
				},
			}},
		}

		_, err := rt.Execute(context.Background(), plan, templateexec.ExecuteOptions{})
		Expect(err).To(HaveOccurred())
		Expect(err.Error()).NotTo(ContainSubstring(rawAnswer))
		Expect(err.Error()).NotTo(ContainSubstring(cleanedAnswer))
		Expect(err.Error()).To(ContainSubstring("[REDACTED]"))

		run, getErr := store.GetRun(context.Background(), plan.ID)
		Expect(getErr).NotTo(HaveOccurred())
		Expect(run.Error).NotTo(ContainSubstring(rawAnswer))
		Expect(run.Error).NotTo(ContainSubstring(cleanedAnswer))
		Expect(run.Error).To(ContainSubstring("[REDACTED]"))

		ops, listErr := store.ListOperationsByRun(context.Background(), plan.ID)
		Expect(listErr).NotTo(HaveOccurred())
		Expect(ops).To(HaveLen(1))
		Expect(ops[0].Error).NotTo(ContainSubstring(rawAnswer))
		Expect(ops[0].Error).NotTo(ContainSubstring(cleanedAnswer))
		Expect(ops[0].Error).To(ContainSubstring("[REDACTED]"))
	})

	It("keeps values a plugin's schema marks secret out of the saved run and errors (#889)", func() {
		const setting, item, configured = "Marked-Setting-1", "Marked-Item-2", "Marked-Config-3"
		executor := &lateSchemaExecutor{schemaAdvertisingPluginExecutor: schemaAdvertisingPluginExecutor{
			installed: map[string]sdk.PluginMetadata{},
			schemaJSON: json.RawMessage(`{"properties":{
				"settings":{"type":"object","properties":{"license":{"type":"string","x-devex-secret":true},"tap":{"type":"string"}}},
				"item":{"type":"object","properties":{"id":{"type":"string","x-devex-secret":true}}}}}`),
		}}
		executor.store = pluginschema.NewStore(GinkgoT().TempDir(), executor)
		executor.settings = map[string]any{"license": configured}
		executor.resp = sdk.Response{Results: []sdk.Result{
			{Item: item, Status: sdk.StatusNotInstalled},
			{Item: configured, Status: sdk.StatusNotInstalled},
		}}
		store := newMemoryStateStore()
		plan := templates.ExecutionPlan{
			ID:         "run-marked",
			TemplateID: "marked",
			Action:     templates.LifecycleInstall,
			Steps: []templates.PlannedStep{
				{ID: "set", Type: templates.StepTypePlugin, Request: templates.ExecutionRequest{
					Plugin: "tool-settings", Command: "config", Args: []string{"--license=" + setting, "--tap=public/tap"},
				}},
				{ID: "check", Type: templates.StepTypePlugin, Request: templates.ExecutionRequest{
					Plugin: "tool-items", Command: sdk.CommandIsInstalled, Args: []string{item},
				}},
			},
		}

		_, err := templateexec.NewExecutionRuntime(store, executor).Execute(context.Background(), plan, templateexec.ExecuteOptions{})
		Expect(err).To(MatchError(ContainSubstring("is-installed: not installed: [REDACTED], [REDACTED]")))
		Expect(executor.prepared).To(Equal([]string{"tool-settings", "tool-items"}))
		Expect(string(executor.calls[0].req.Settings)).To(ContainSubstring(setting), "the plugin still gets the real value")

		run, err := store.GetRun(context.Background(), plan.ID)
		Expect(err).NotTo(HaveOccurred())
		ops, err := store.ListOperationsByRun(context.Background(), plan.ID)
		Expect(err).NotTo(HaveOccurred())
		saved, err := json.Marshal([]any{run, ops})
		Expect(err).NotTo(HaveOccurred())
		Expect(string(saved)).NotTo(Or(ContainSubstring(setting), ContainSubstring(item), ContainSubstring(configured)))
		Expect(string(saved)).To(ContainSubstring("--tap=public/tap"))
	})

	It("redacts quoted sensitive answers in plugin errors and passes sensitive values on ctx (#1356)", func() {
		store := newMemoryStateStore()
		rawAnswer := `S3c"r3t\Tok`
		quotedInner := strings.Trim(strconv.Quote(rawAnswer), `"`)
		pluginExec := &recordingPluginExecutor{
			errs: map[string]error{
				"package-manager-deb": fmt.Errorf("decode settings for package-manager-deb install: unsupported flag --%s", quotedInner),
			},
		}
		rt := templateexec.NewExecutionRuntime(store, pluginExec)

		plan := templates.ExecutionPlan{
			ID:              "run-quoted-plugin",
			TemplateID:      "quoted-plugin",
			Action:          templates.LifecycleInstall,
			SensitiveValues: []string{rawAnswer},
			Steps: []templates.PlannedStep{{
				ID:   "a",
				Type: templates.StepTypePlugin,
				Request: templates.ExecutionRequest{
					Plugin:  "package-manager-deb",
					Command: "install",
					Args:    []string{"--" + rawAnswer, "x"},
				},
			}},
		}

		_, err := rt.Execute(context.Background(), plan, templateexec.ExecuteOptions{})
		Expect(err).To(HaveOccurred())
		Expect(err.Error()).NotTo(ContainSubstring(rawAnswer))
		Expect(err.Error()).NotTo(ContainSubstring(quotedInner))
		Expect(err.Error()).To(ContainSubstring("[REDACTED]"))

		Expect(pluginExec.calls).To(HaveLen(1))
		Expect(redact.ValuesFrom(pluginExec.calls[0].ctx)).To(ContainElement(rawAnswer))

		run, getErr := store.GetRun(context.Background(), plan.ID)
		Expect(getErr).NotTo(HaveOccurred())
		Expect(run.Error).NotTo(ContainSubstring(quotedInner))
		Expect(run.Error).To(ContainSubstring("[REDACTED]"))

		ops, listErr := store.ListOperationsByRun(context.Background(), plan.ID)
		Expect(listErr).NotTo(HaveOccurred())
		Expect(ops).To(HaveLen(1))
		Expect(ops[0].Error).NotTo(ContainSubstring(quotedInner))
		Expect(ops[0].Error).To(ContainSubstring("[REDACTED]"))
	})

	It("redacts live shell step output and handles background processes holding output", func() {
		if goruntime.GOOS == "windows" {
			Skip("POSIX printf/sh fixtures")
		}
		store := newMemoryStateStore()
		rt := templateexec.NewExecutionRuntime(store, nil)
		secret := "LiveShellToken9876"

		plan := templates.ExecutionPlan{
			ID:              "run-shell-live",
			TemplateID:      "shell-live",
			Action:          templates.LifecycleInstall,
			SensitiveValues: []string{secret},
			Steps: []templates.PlannedStep{{
				ID:   "live",
				Type: templates.StepTypeShell,
				Request: templates.ExecutionRequest{
					Command: "printf",
					Args:    []string{"live %s", secret},
				},
			}},
		}

		var execErr error
		output := captureStderr(func() {
			_, execErr = rt.Execute(context.Background(), plan, templateexec.ExecuteOptions{})
		})
		Expect(execErr).NotTo(HaveOccurred())
		Expect(output).To(Equal("live [REDACTED]"))

		// A shell step leaving a background process holding stdout/stderr must
		// still succeed via WaitDelay instead of hanging or failing.
		bgPlan := templates.ExecutionPlan{
			ID:              "run-shell-bg",
			TemplateID:      "shell-bg",
			Action:          templates.LifecycleInstall,
			SensitiveValues: []string{secret},
			Steps: []templates.PlannedStep{{
				ID:   "bg",
				Type: templates.StepTypeShell,
				Request: templates.ExecutionRequest{
					Command: "sh",
					Args:    []string{"-c", fmt.Sprintf("sleep 5 & printf 'bg %%s' %q", secret)},
				},
			}},
		}
		bgOutput := captureStderr(func() {
			_, execErr = rt.Execute(context.Background(), bgPlan, templateexec.ExecuteOptions{})
		})
		Expect(execErr).NotTo(HaveOccurred())
		Expect(bgOutput).To(Equal("bg [REDACTED]"))
	})

	It("redacts app hook OnShellOutput using ctx values", func() {
		DeferCleanup(types.PinCatalogOSForTesting("linux"))
		resolver, adapter := sdk.NewPrivilegeResolver, sdk.DefaultPrivilegeAdapter
		DeferCleanup(func() { sdk.NewPrivilegeResolver, sdk.DefaultPrivilegeAdapter = resolver, adapter })
		sdk.NewPrivilegeResolver = func() sdk.PrivilegeResolver {
			return sdk.PrivilegeResolver{
				CurrentUser: func() (*user.User, error) {
					return &user.User{Username: "alice", Uid: "1000", Gid: "1000", HomeDir: "/home/alice"}, nil
				},
				LookupUser: func(string) (*user.User, error) {
					return &user.User{Username: "alice", Uid: "1000", Gid: "1000", HomeDir: "/home/alice"}, nil
				},
				Getenv: func(string) string { return "" },
			}
		}
		secret := "HookSecret554433"
		sdk.DefaultPrivilegeAdapter = secretHookAdapter{output: "hook printed " + secret + "\n"}

		pluginExec := &recordingPluginExecutor{}
		step := templates.PlannedStep{
			ID:      "app-hook",
			Type:    templates.StepTypeApp,
			Request: templates.ExecutionRequest{Plugin: "package-manager-apt", Command: "install", Args: []string{"curl"}},
			App: &types.AppConfig{
				BaseConfig: types.BaseConfig{Name: "Curl"},
				PreInstall: []types.InstallCommand{{Scope: "user", Shell: "echo ok"}},
			},
		}
		ctx := redact.WithValues(context.Background(), []string{secret})
		var execErr error
		output := captureStderr(func() {
			_, execErr = (templateexec.PluginStepExecutor{PluginExecutor: pluginExec}).ExecuteStep(ctx, step)
		})
		Expect(execErr).NotTo(HaveOccurred())
		Expect(output).To(Equal("hook printed [REDACTED]\n"))
	})

	It("redacts rollback errors in outcome.Detail, saved rollback operation, and returned error even after cancellation", func() {
		store := newMemoryStateStore()
		rt := templateexec.NewExecutionRuntime(store, nil)
		secret := "RollbackSecret776655"
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()

		rt.Executors[templates.StepTypeShell] = &secretUndoFake{secret: secret, cancel: cancel}
		plan := templates.ExecutionPlan{
			ID:              "run-rollback-redact",
			TemplateID:      "rollback-redact",
			Action:          templates.LifecycleInstall,
			SensitiveValues: []string{secret},
			Steps: []templates.PlannedStep{
				{ID: "first", Type: templates.StepTypeShell, OnError: templates.ErrorPolicyRollback},
				{ID: "boom", Type: templates.StepTypeShell, OnError: templates.ErrorPolicyRollback},
			},
		}

		res, err := rt.Execute(ctx, plan, templateexec.ExecuteOptions{})
		Expect(err).To(HaveOccurred())
		Expect(err.Error()).NotTo(ContainSubstring(secret))
		Expect(err.Error()).To(ContainSubstring("[REDACTED]"))

		Expect(res.Rollback).NotTo(BeEmpty())
		for _, outcome := range res.Rollback {
			Expect(outcome.Detail).NotTo(ContainSubstring(secret))
			Expect(outcome.Detail).To(ContainSubstring("[REDACTED]"))
		}

		ops, listErr := store.ListOperationsByRun(context.Background(), plan.ID)
		Expect(listErr).NotTo(HaveOccurred())
		foundRollback := false
		for _, op := range ops {
			if strings.HasSuffix(op.ID, "-rollback") {
				foundRollback = true
				Expect(op.Error).NotTo(ContainSubstring(secret))
				Expect(op.Error).To(ContainSubstring("[REDACTED]"))
			}
		}
		Expect(foundRollback).To(BeTrue())
	})
})
