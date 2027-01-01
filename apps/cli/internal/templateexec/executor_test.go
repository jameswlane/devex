package templateexec_test

import (
	"bytes"
	"context"
	"fmt"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"time"

	"github.com/jameswlane/devex/packages/plugin-sdk/sdktest"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"github.com/spf13/viper"

	"github.com/jameswlane/devex/apps/cli/internal/state"
	"github.com/jameswlane/devex/apps/cli/internal/templateexec"
	"github.com/jameswlane/devex/apps/cli/internal/templates"
	"github.com/jameswlane/devex/apps/cli/internal/types"
	sdk "github.com/jameswlane/devex/packages/plugin-sdk"
	"github.com/jameswlane/devex/packages/plugin-sdk/sdktest/testhost"
)

type pluginCall struct {
	ctx  context.Context
	name string
	req  sdk.Request
	opts templateexec.PluginExecOptions
}

var _ = Describe("Windows template hooks (#1563)", func() {
	It("checks the package scope before the template plugin starts", func() {
		if runtime.GOOS != "windows" {
			Skip("Windows terminal policy")
		}
		sdktest.NewRecorder(GinkgoT(), "bash")
		sdk.DefaultPrivilegeAdapter = sdk.NewWindowsPrivilegeAdapter(func() (bool, error) { return false, nil })
		plugin := &recordingPluginExecutor{}
		executor := templateexec.PluginStepExecutor{PluginExecutor: plugin}
		app := types.AppConfig{InstallMethod: "winget", InstallScope: "system", PostInstall: []types.InstallCommand{{Shell: "echo done"}}}
		app.Name = "Tool"
		_, err := executor.ExecuteStep(context.Background(), templates.PlannedStep{Request: templates.ExecutionRequest{Command: sdk.CommandInstall, Plugin: "package-manager-winget", Args: []string{"Example.Tool"}}, App: &app})
		Expect(plugin.calls).To(BeEmpty())
		Expect(err).To(MatchError(ContainSubstring("different Windows terminals")))
	})
	It("refuses an unavailable post-install shell before calling the package plugin", func() {
		if runtime.GOOS != "windows" {
			Skip("Windows terminal policy")
		}
		GinkgoT().Setenv("PATH", GinkgoT().TempDir())
		plugin := &recordingPluginExecutor{}
		executor := templateexec.PluginStepExecutor{PluginExecutor: plugin}
		step := templates.PlannedStep{
			Request: templates.ExecutionRequest{Command: sdk.CommandInstall, Plugin: "package-manager-winget", Args: []string{"Example.Tool"}},
			App:     &types.AppConfig{InstallMethod: "winget", PostInstall: []types.InstallCommand{{Shell: "echo done"}}},
		}
		step.App.Name = "Tool"
		_, err := executor.ExecuteStep(context.Background(), step)
		Expect(plugin.calls).To(BeEmpty())
		Expect(err).To(MatchError(ContainSubstring("bash")))
	})
})

type testCtxKey struct{}

type recordingPluginExecutor struct {
	calls []pluginCall
	errs  map[string]error
	delay time.Duration
	resp  sdk.Response
}

func (e *recordingPluginExecutor) RunPlugin(ctx context.Context, pluginName string, req sdk.Request, opts templateexec.PluginExecOptions) (sdk.Response, error) {
	e.calls = append(e.calls, pluginCall{
		ctx:  ctx,
		name: pluginName,
		req:  req,
		opts: templateexec.PluginExecOptions{
			Env:        maps.Clone(opts.Env),
			WorkingDir: opts.WorkingDir,
			MinVersion: opts.MinVersion,
		},
	})
	if e.delay > 0 {
		timer := time.NewTimer(e.delay)
		defer timer.Stop()
		select {
		case <-ctx.Done():
			return sdk.Response{}, ctx.Err()
		case <-timer.C:
		}
	}
	if e.errs != nil {
		return sdk.Response{}, e.errs[pluginName]
	}
	return e.resp, nil
}

type memoryStateStore struct {
	runs       map[string]state.TemplateRun
	operations map[string]state.OperationRecord
	resources  map[string]state.ManagedResource
	locks      map[string]state.LifecycleLock
	updates    int
}

func newMemoryStateStore() *memoryStateStore {
	return &memoryStateStore{
		runs:       make(map[string]state.TemplateRun),
		operations: make(map[string]state.OperationRecord),
		resources:  make(map[string]state.ManagedResource),
		locks:      make(map[string]state.LifecycleLock),
	}
}

func (s *memoryStateStore) AcquireLifecycleLock(_ context.Context, lock state.LifecycleLock, _ state.LockOptions) error {
	if _, exists := s.locks[lock.TemplateID]; exists {
		return state.ErrLifecycleLockActive
	}
	s.locks[lock.TemplateID] = lock
	return nil
}

func (s *memoryStateStore) ReleaseLifecycleLock(_ context.Context, templateID string, runID string) error {
	lock, exists := s.locks[templateID]
	if !exists {
		return nil
	}
	if runID != "" && lock.RunID != runID {
		return nil
	}
	delete(s.locks, templateID)
	return nil
}

func (s *memoryStateStore) UpdateLifecycleLock(_ context.Context, templateID string, runID string) error {
	lock, exists := s.locks[templateID]
	if !exists {
		return fmt.Errorf("lock not found: %s", templateID)
	}
	if lock.RunID != runID {
		return state.ErrLifecycleLockActive
	}
	s.updates++
	lock.UpdatedAt = time.Unix(int64(200+s.updates), 0)
	s.locks[templateID] = lock
	return nil
}

func (s *memoryStateStore) CreateRun(_ context.Context, run state.TemplateRun) error {
	s.runs[run.ID] = run
	return nil
}

func (s *memoryStateStore) CompleteRun(_ context.Context, runID string, status state.RunStatus, errMsg string) error {
	run, ok := s.runs[runID]
	if !ok {
		return fmt.Errorf("run not found: %s", runID)
	}
	now := time.Unix(200, 0)
	run.Status = status
	run.Error = errMsg
	run.CompletedAt = &now
	s.runs[runID] = run
	return nil
}

func (s *memoryStateStore) RecordOperation(_ context.Context, op state.OperationRecord) error {
	s.operations[op.ID] = op
	return nil
}

func (s *memoryStateStore) CompleteOperation(_ context.Context, operationID string, status state.OperationStatus, outputs map[string]any, errMsg string) error {
	op, ok := s.operations[operationID]
	if !ok {
		return fmt.Errorf("operation not found: %s", operationID)
	}
	now := time.Unix(200, 0)
	op.Status = status
	op.Outputs = outputs
	op.Error = errMsg
	op.CompletedAt = &now
	s.operations[operationID] = op
	return nil
}

func (s *memoryStateStore) UpsertResource(_ context.Context, resource state.ManagedResource) error {
	s.resources[resource.ID] = resource
	return nil
}

func (s *memoryStateStore) MarkResourceRemoved(_ context.Context, resourceID string) error {
	resource, ok := s.resources[resourceID]
	if !ok {
		return fmt.Errorf("resource not found: %s", resourceID)
	}
	now := time.Unix(200, 0)
	resource.CurrentState = state.ResourceStateRemoved
	resource.RemovedAt = &now
	s.resources[resourceID] = resource
	return nil
}

func (s *memoryStateStore) GetRun(_ context.Context, runID string) (*state.TemplateRun, error) {
	run, ok := s.runs[runID]
	if !ok {
		return nil, fmt.Errorf("run not found: %s", runID)
	}
	return &run, nil
}

func (s *memoryStateStore) ListRuns(_ context.Context, filter state.RunFilter) ([]state.TemplateRun, error) {
	var runs []state.TemplateRun
	for _, run := range s.runs {
		if filter.TemplateID != "" && run.TemplateID != filter.TemplateID {
			continue
		}
		if filter.Action != "" && run.Action != filter.Action {
			continue
		}
		if filter.Status != "" && run.Status != filter.Status {
			continue
		}
		if len(filter.Statuses) > 0 {
			matched := false
			for _, status := range filter.Statuses {
				matched = matched || run.Status == status
			}
			if !matched {
				continue
			}
		}
		if filter.ActiveOnly && run.Status != state.RunStatusPending && run.Status != state.RunStatusRunning {
			continue
		}
		if !filter.StartedAtFrom.IsZero() && run.StartedAt.Before(filter.StartedAtFrom) {
			continue
		}
		if !filter.StartedAtTo.IsZero() && run.StartedAt.After(filter.StartedAtTo) {
			continue
		}
		if !filter.CompletedAtFrom.IsZero() {
			if run.CompletedAt == nil || run.CompletedAt.Before(filter.CompletedAtFrom) {
				continue
			}
		}
		if !filter.CompletedAtTo.IsZero() {
			if run.CompletedAt == nil || run.CompletedAt.After(filter.CompletedAtTo) {
				continue
			}
		}
		runs = append(runs, run)
	}
	sort.Slice(runs, func(i, j int) bool {
		if !runs[i].StartedAt.Equal(runs[j].StartedAt) {
			return runs[i].StartedAt.Before(runs[j].StartedAt)
		}
		return runs[i].ID < runs[j].ID
	})
	return runs, nil
}

func (s *memoryStateStore) GetResource(_ context.Context, resourceID string) (*state.ManagedResource, error) {
	resource, ok := s.resources[resourceID]
	if !ok {
		return nil, fmt.Errorf("resource not found: %s", resourceID)
	}
	return &resource, nil
}

func (s *memoryStateStore) ListResourcesByTemplate(_ context.Context, templateID string) ([]state.ManagedResource, error) {
	var resources []state.ManagedResource
	for _, resource := range s.resources {
		if resource.TemplateID == templateID {
			resources = append(resources, resource)
		}
	}
	return resources, nil
}

func (s *memoryStateStore) ListResourcesByRun(_ context.Context, runID string) ([]state.ManagedResource, error) {
	var resources []state.ManagedResource
	for _, resource := range s.resources {
		if resource.RunID == runID {
			resources = append(resources, resource)
		}
	}
	return resources, nil
}

func (s *memoryStateStore) ListOperationsByRun(_ context.Context, runID string) ([]state.OperationRecord, error) {
	var operations []state.OperationRecord
	for _, op := range s.operations {
		if op.RunID == runID {
			operations = append(operations, op)
		}
	}
	return operations, nil
}

func (s *memoryStateStore) Close() error {
	return nil
}

var _ = Describe("Template Execution Runtime", func() {
	var (
		store  *memoryStateStore
		plugin *recordingPluginExecutor
		plan   templates.ExecutionPlan
	)

	BeforeEach(func() {
		store = newMemoryStateStore()
		plugin = &recordingPluginExecutor{}
		plan = templates.ExecutionPlan{
			ID:              "databases-install-1",
			TemplateID:      "databases",
			TemplateVersion: "1.0.0",
			Action:          templates.LifecycleInstall,
			Inputs:          map[string]any{"postgres_password": "[REDACTED]"},
			CreatedAt:       time.Unix(100, 0),
			Steps: []templates.PlannedStep{
				{
					ID:          "postgres",
					Order:       10,
					Type:        templates.StepTypePlugin,
					DisplayName: "PostgreSQL",
					OnError:     templates.ErrorPolicyStop,
					Request: templates.ExecutionRequest{
						Plugin:  "package-manager-docker",
						Command: "install",
						Args:    []string{"postgres:16", "--name=devex-postgres"},
					},
					Resources: []templates.ResourceDeclaration{
						{Type: "container", Name: "devex-postgres", ExternalID: "devex-postgres"},
					},
				},
			},
		}
	})

	It("bridges typed plugin requests to command-first plugin args and records state", func() {
		runtime := templateexec.NewExecutionRuntime(store, plugin)
		runtime.Now = func() time.Time { return time.Unix(100, 0) }
		runtime.Hostname = func() (string, error) { return "test-host", nil }

		ctx := context.WithValue(context.Background(), testCtxKey{}, "test-value")
		result, err := runtime.Execute(ctx, plan, templateexec.ExecuteOptions{})

		Expect(err).ToNot(HaveOccurred())
		Expect(result.StepsExecuted).To(Equal(1))
		Expect(plugin.calls).To(HaveLen(1))
		Expect(plugin.calls[0].ctx.Value(testCtxKey{})).To(Equal("test-value"))
		Expect(plugin.calls[0].name).To(Equal("package-manager-docker"))
		Expect(plugin.calls[0].req.Command).To(Equal(sdk.CommandInstall))
		Expect(string(plugin.calls[0].req.Settings)).To(MatchJSON(`{"name":"devex-postgres"}`))
		Expect(plugin.calls[0].req.Items).To(HaveLen(1))
		Expect(string(plugin.calls[0].req.Items[0])).To(MatchJSON(`{"id":"postgres:16","packages":["postgres:16"]}`))
		Expect(store.runs[plan.ID].Status).To(Equal(state.RunStatusSucceeded))
		Expect(store.runs[plan.ID].Error).To(BeEmpty())
		Expect(store.runs[plan.ID].Inputs["postgres_password"]).To(Equal("[REDACTED]"))
		Expect(store.operations).To(HaveLen(1))
		Expect(store.operations["databases-install-1-001-postgres"].Status).To(Equal(state.OperationStatusSucceeded))
		Expect(store.resources["databases-install-1-001-postgres-resource-001"].CurrentState).To(Equal(state.ResourceStatePresent))
		Expect(store.resources["databases-install-1-001-postgres-resource-001"].DesiredState).To(Equal(state.ResourceStatePresent))
		Expect(store.resources["databases-install-1-001-postgres-resource-001"].UpdatedAt).ToNot(BeZero())
		Expect(store.resources["databases-install-1-001-postgres-resource-001"].Plugin).To(Equal("package-manager-docker"))
	})

	It("returns a dry-run result without creating run or operation records", func() {
		runtime := templateexec.NewExecutionRuntime(store, plugin)

		result, err := runtime.Execute(context.Background(), plan, templateexec.ExecuteOptions{DryRun: true})

		Expect(err).ToNot(HaveOccurred())
		Expect(result.DryRun).To(BeTrue())
		Expect(result.StepsPlanned).To(Equal(1))
		Expect(plugin.calls).To(BeEmpty())
		Expect(store.runs).To(BeEmpty())
		Expect(store.operations).To(BeEmpty())
		Expect(store.resources).To(BeEmpty())
	})

	It("marks the operation and run failed when a stop-policy step fails", func() {
		plugin.errs = map[string]error{"package-manager-docker": fmt.Errorf("docker failed")}
		runtime := templateexec.NewExecutionRuntime(store, plugin)

		_, err := runtime.Execute(context.Background(), plan, templateexec.ExecuteOptions{})

		Expect(err).To(MatchError("docker failed"))
		Expect(store.runs[plan.ID].Status).To(Equal(state.RunStatusFailed))
		Expect(store.runs[plan.ID].Error).To(Equal("docker failed"))
		Expect(store.operations["databases-install-1-001-postgres"].Status).To(Equal(state.OperationStatusFailed))
		Expect(store.resources).To(BeEmpty())
		Expect(store.locks).To(BeEmpty())
	})

	It("fails an is-installed step when the plugin reports a missing item", func() {
		plan.Steps[0].Request.Command = sdk.CommandIsInstalled
		plugin.resp = sdk.Response{Results: []sdk.Result{{Item: "postgres:16", Status: sdk.StatusNotInstalled}}}
		runtime := templateexec.NewExecutionRuntime(store, plugin)

		_, err := runtime.Execute(context.Background(), plan, templateexec.ExecuteOptions{})

		Expect(err).To(MatchError(ContainSubstring("not installed: postgres:16")))
		Expect(store.runs[plan.ID].Status).To(Equal(state.RunStatusFailed))
	})

	It("refuses a step that asks for a dry run in its args", func() {
		plan.Steps[0].Request.Args = append(plan.Steps[0].Request.Args, "--dry-run")
		runtime := templateexec.NewExecutionRuntime(store, plugin)

		_, err := runtime.Execute(context.Background(), plan, templateexec.ExecuteOptions{})

		Expect(err).To(MatchError(ContainSubstring("--dry-run is not allowed in step args")))
		Expect(plugin.calls).To(BeEmpty())
		Expect(store.runs[plan.ID].Status).To(Equal(state.RunStatusFailed))
	})

	It("refreshes the lifecycle lock while a step is still running", func() {
		plugin.delay = 35 * time.Millisecond
		runtime := templateexec.NewExecutionRuntime(store, plugin)

		_, err := runtime.Execute(context.Background(), plan, templateexec.ExecuteOptions{
			LockHeartbeatInterval: 10 * time.Millisecond,
		})

		Expect(err).ToNot(HaveOccurred())
		Expect(store.updates).To(BeNumerically(">=", 1))
		Expect(store.locks).To(BeEmpty())
	})

	It("continues after a failed continue-policy step and records later resources", func() {
		plan.Steps[0].OnError = templates.ErrorPolicyContinue
		plan.Steps = append(plan.Steps, templates.PlannedStep{
			ID:          "redis",
			Order:       20,
			Type:        templates.StepTypePlugin,
			DisplayName: "Redis",
			OnError:     templates.ErrorPolicyStop,
			Request: templates.ExecutionRequest{
				Plugin:  "package-manager-apt",
				Command: "install",
				Args:    []string{"redis-server"},
			},
			Resources: []templates.ResourceDeclaration{
				{Type: "package", Name: "redis-server", ExternalID: "redis-server"},
			},
		})
		plugin.errs = map[string]error{"package-manager-docker": fmt.Errorf("docker failed")}
		runtime := templateexec.NewExecutionRuntime(store, plugin)

		result, err := runtime.Execute(context.Background(), plan, templateexec.ExecuteOptions{})

		Expect(err).ToNot(HaveOccurred())
		Expect(result.RunID).To(Equal(plan.ID))
		Expect(result.StepsExecuted).To(Equal(1))
		Expect(result.ContinuedFailures).To(Equal([]templateexec.StepFailure{
			{StepID: "postgres", Error: "docker failed"},
		}))
		Expect(plugin.calls).To(HaveLen(2))
		Expect(store.runs[plan.ID].Status).To(Equal(state.RunStatusSucceeded))
		Expect(store.runs[plan.ID].Error).To(Equal("docker failed"))
		Expect(store.operations["databases-install-1-001-postgres"].Status).To(Equal(state.OperationStatusFailed))
		Expect(store.operations["databases-install-1-002-redis"].Status).To(Equal(state.OperationStatusSucceeded))
		Expect(store.resources).To(HaveLen(1))
		Expect(store.resources["databases-install-1-002-redis-resource-001"].CurrentState).To(Equal(state.ResourceStatePresent))
	})

	It("rejects plugin-dispatched steps that are missing a command", func() {
		plan.Steps[0].Request.Command = ""
		runtime := templateexec.NewExecutionRuntime(store, plugin)

		_, err := runtime.Execute(context.Background(), plan, templateexec.ExecuteOptions{})

		Expect(err).To(MatchError(`step "postgres" is missing a command`))
		Expect(plugin.calls).To(BeEmpty())
		Expect(store.operations["databases-install-1-001-postgres"].Status).To(Equal(state.OperationStatusFailed))
	})

	It("runs shell steps as a direct executable with their argument list, env, and working dir", func() {
		binDir := testhost.TempDir(GinkgoT())
		workDir := GinkgoT().TempDir()
		record := filepath.Join(GinkgoT().TempDir(), "argv")
		if runtime.GOOS == "windows" {
			srcDir := GinkgoT().TempDir()
			src := fmt.Sprintf(`package main
import ("fmt"; "os"; "strings")
func main() {
	wd, _ := os.Getwd()
	var b strings.Builder
	b.WriteString(wd + "\n")
	b.WriteString(os.Getenv("GREETING") + "\n")
	for _, a := range os.Args[1:] { fmt.Fprintf(&b, "[%%s]\n", a) }
	_ = os.WriteFile(%q, []byte(b.String()), 0o600)
}
`, record)
			Expect(os.WriteFile(filepath.Join(srcDir, "main.go"), []byte(src), 0o600)).To(Succeed())
			build := exec.CommandContext(context.Background(), "go", "build", "-o", filepath.Join(binDir, "argv-recorder.exe"), "main.go")
			build.Dir = srcDir
			out, err := build.CombinedOutput()
			Expect(err).NotTo(HaveOccurred(), string(out))
		} else {
			script := "#!/bin/sh\n{ pwd; echo \"$GREETING\"; for a in \"$@\"; do echo \"[$a]\"; done; } > " + record + "\n"
			Expect(os.WriteFile(filepath.Join(binDir, "argv-recorder"), []byte(script), 0o755)).To(Succeed())
		}
		GinkgoT().Setenv("PATH", binDir+string(os.PathListSeparator)+os.Getenv("PATH"))

		plan.Steps[0].Type = templates.StepTypeShell
		plan.Steps[0].Request = templates.ExecutionRequest{
			Command:    "argv-recorder",
			Args:       []string{"hello world", "$HOME", "*"},
			Env:        map[string]string{"GREETING": "hi"},
			WorkingDir: workDir,
		}
		execRuntime := templateexec.NewExecutionRuntime(store, plugin)

		_, err := execRuntime.Execute(context.Background(), plan, templateexec.ExecuteOptions{})

		Expect(err).NotTo(HaveOccurred())
		Expect(plugin.calls).To(BeEmpty())
		recorded, err := os.ReadFile(record)
		Expect(err).NotTo(HaveOccurred())
		resolvedWorkDir, err := filepath.EvalSymlinks(workDir)
		Expect(err).NotTo(HaveOccurred())
		Expect(string(recorded)).To(Equal(resolvedWorkDir + "\nhi\n[hello world]\n[$HOME]\n[*]\n"))
		Expect(store.operations["databases-install-1-001-postgres"].Status).To(Equal(state.OperationStatusSucceeded))
	})

	It("runs the current program with its settings for a devex step (#699)", func() {
		if runtime.GOOS == "windows" {
			Skip("uses a POSIX shell script as the program")
		}
		viper.Reset()
		DeferCleanup(viper.Reset)
		dir := GinkgoT().TempDir()
		record := filepath.Join(dir, "record")
		script := func(path, name string) {
			body := "#!/bin/sh\necho \"" + name + " $* offline=$DEVEX_OFFLINE skip=$DEVEX_SKIP_PLUGIN_DOWNLOAD no-cache=$DEVEX_NO_CACHE config=$DEVEX_CONFIG\" >> " + record + "\n"
			Expect(os.WriteFile(path, []byte(body), 0o755)).To(Succeed())
		}
		current := filepath.Join(dir, "devex-dev-build")
		script(current, "current")
		binDir := GinkgoT().TempDir()
		script(filepath.Join(binDir, "devex"), "path")
		GinkgoT().Setenv("PATH", binDir+string(os.PathListSeparator)+os.Getenv("PATH"))
		// A flag outranks the environment the child would otherwise inherit.
		GinkgoT().Setenv("DEVEX_SKIP_PLUGIN_DOWNLOAD", "true")
		configFile := filepath.Join(dir, "my.yaml")
		viper.Set("offline", true)
		viper.Set("skip-plugin-download", false)
		viper.Set("config", configFile)
		executor := templateexec.ShellStepExecutor{Executable: func() (string, error) { return current, nil }}
		step := templates.PlannedStep{ID: "install", Request: templates.ExecutionRequest{Command: "devex", Args: []string{"install", "bat"}}}

		outputs, err := executor.ExecuteStep(context.Background(), step)
		Expect(err).NotTo(HaveOccurred())
		Expect(outputs).To(HaveKeyWithValue("command", "devex"))
		// The step's own environment still wins.
		step.Request.Env = map[string]string{"DEVEX_OFFLINE": "false"}
		_, err = executor.ExecuteStep(context.Background(), step)
		Expect(err).NotTo(HaveOccurred())

		recorded, err := os.ReadFile(record)
		Expect(err).NotTo(HaveOccurred())
		Expect(string(recorded)).To(Equal(
			"current install bat offline=true skip=false no-cache=false config=" + configFile + "\n" +
				"current install bat offline=false skip=false no-cache=false config=" + configFile + "\n"))

		// ".." after a symlink stays, and --config= outranks the environment.
		GinkgoT().Setenv("DEVEX_CONFIG", "/inherited.yaml")
		Expect(os.Remove(record)).To(Succeed())
		cwd, err := os.Getwd()
		Expect(err).NotTo(HaveOccurred())
		for _, file := range []string{"link/../my.yaml", ""} {
			viper.Set("config", file)
			_, err = executor.ExecuteStep(context.Background(), step)
			Expect(err).NotTo(HaveOccurred())
		}
		recorded, err = os.ReadFile(record)
		Expect(err).NotTo(HaveOccurred())
		Expect(strings.Split(string(recorded), "\n")).To(HaveExactElements(
			HaveSuffix("config="+cwd+"/link/../my.yaml"), HaveSuffix("config="), ""))
	})

	It("fails a shell step when its executable exits non-zero", func() {
		plan.Steps[0].Type = templates.StepTypeShell
		if runtime.GOOS == "windows" {
			plan.Steps[0].Request = templates.ExecutionRequest{Command: "cmd", Args: []string{"/c", "exit 1"}}
		} else {
			plan.Steps[0].Request = templates.ExecutionRequest{Command: "false"}
		}
		execRuntime := templateexec.NewExecutionRuntime(store, plugin)

		_, err := execRuntime.Execute(context.Background(), plan, templateexec.ExecuteOptions{})

		Expect(err).To(MatchError(ContainSubstring("failed: exit status 1")))
		Expect(store.operations["databases-install-1-001-postgres"].Status).To(Equal(state.OperationStatusFailed))
	})

	It("returns from a canceled shell step while a background child is still running", func() {
		if runtime.GOOS == "windows" {
			Skip("POSIX subshell background-child cancellation test requires sh and sleep")
		}
		plan.Steps[0].Type = templates.StepTypeShell
		plan.Steps[0].Request = templates.ExecutionRequest{Command: "sh", Args: []string{"-c", "sleep 5 & sleep 5"}}
		execRuntime := templateexec.NewExecutionRuntime(store, plugin)
		ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
		defer cancel()

		started := time.Now()
		_, err := execRuntime.Execute(ctx, plan, templateexec.ExecuteOptions{})

		Expect(err).To(HaveOccurred())
		Expect(time.Since(started)).To(BeNumerically("<", 3*time.Second))
	})

	It("rejects shell steps that name a plugin or carry an unsafe executable", func() {
		plan.Steps[0].Type = templates.StepTypeShell
		plan.Steps[0].Request = templates.ExecutionRequest{Plugin: "tool-shell", Command: "echo"}
		runtime := templateexec.NewExecutionRuntime(store, plugin)

		_, err := runtime.Execute(context.Background(), plan, templateexec.ExecuteOptions{})
		Expect(err).To(MatchError(ContainSubstring("cannot name a plugin")))

		store = newMemoryStateStore()
		plan.Steps[0].Request = templates.ExecutionRequest{Command: "/bin/sh", Args: []string{"-c", "true"}}
		runtime = templateexec.NewExecutionRuntime(store, plugin)
		_, err = runtime.Execute(context.Background(), plan, templateexec.ExecuteOptions{})
		Expect(err).To(MatchError(ContainSubstring("base executable name")))
		Expect(plugin.calls).To(BeEmpty())
	})

	It("executes service steps through the local typed service executor", func() {
		var action string
		var serviceName string
		plan.Steps[0].Type = templates.StepTypeService
		plan.Steps[0].Request = templates.ExecutionRequest{
			Command: "restart",
			Args:    []string{"docker.service"},
		}
		runtime := templateexec.NewExecutionRuntime(store, plugin)
		runtime.Executors[templates.StepTypeService] = templateexec.ServiceStepExecutor{
			Run: func(_ context.Context, receivedAction string, receivedServiceName string) error {
				action = receivedAction
				serviceName = receivedServiceName
				return nil
			},
		}

		_, err := runtime.Execute(context.Background(), plan, templateexec.ExecuteOptions{})

		Expect(err).ToNot(HaveOccurred())
		Expect(action).To(Equal("restart"))
		Expect(serviceName).To(Equal("docker.service"))
		Expect(plugin.calls).To(BeEmpty())
	})

	It("preserves the install error when rollback policy is requested", func() {
		plan.Steps[0].OnError = templates.ErrorPolicyRollback
		plugin.errs = map[string]error{"package-manager-docker": fmt.Errorf("docker failed")}
		runtime := templateexec.NewExecutionRuntime(store, plugin)

		_, err := runtime.Execute(context.Background(), plan, templateexec.ExecuteOptions{})

		Expect(err).To(MatchError(`docker failed`))
		Expect(store.runs[plan.ID].Status).To(Equal(state.RunStatusFailed))
		Expect(store.runs[plan.ID].Error).To(Equal(`docker failed`))
	})

	It("records remove resources with removed desired and current state", func() {
		plan.Steps[0].Request.Command = string(templates.LifecycleRemove)
		runtime := templateexec.NewExecutionRuntime(store, plugin)

		_, err := runtime.Execute(context.Background(), plan, templateexec.ExecuteOptions{})

		Expect(err).ToNot(HaveOccurred())
		resource := store.resources["databases-install-1-001-postgres-resource-001"]
		Expect(resource.DesiredState).To(Equal(state.ResourceStateRemoved))
		Expect(resource.CurrentState).To(Equal(state.ResourceStateRemoved))
	})

	It("keeps duplicate resource names distinct when external IDs are absent", func() {
		plan.Steps[0].Resources = []templates.ResourceDeclaration{
			{Type: "file", Name: "config"},
			{Type: "file", Name: "config"},
		}
		runtime := templateexec.NewExecutionRuntime(store, plugin)

		_, err := runtime.Execute(context.Background(), plan, templateexec.ExecuteOptions{})

		Expect(err).ToNot(HaveOccurred())
		Expect(store.resources).To(HaveLen(2))
		Expect(store.resources).To(HaveKey("databases-install-1-001-postgres-resource-001"))
		Expect(store.resources).To(HaveKey("databases-install-1-001-postgres-resource-002"))
	})

	It("deep clones nested input maps when creating a run", func() {
		nested := map[string]any{"password": "redacted"}
		plan.Inputs["credentials"] = nested
		runtime := templateexec.NewExecutionRuntime(store, plugin)

		_, err := runtime.Execute(context.Background(), plan, templateexec.ExecuteOptions{})

		Expect(err).ToNot(HaveOccurred())
		nested["password"] = "mutated"
		persisted := store.runs[plan.ID].Inputs["credentials"].(map[string]any)
		Expect(persisted["password"]).To(Equal("redacted"))
	})

	It("persists only redacted sensitive-derived request, output, and resource data", func() {
		plan.Inputs = map[string]any{"postgres_password": "[REDACTED]"}
		plan.RawInputs = map[string]any{"postgres_password": "super-secret"}
		plan.SensitiveValues = []string{"super-secret"}
		plan.Steps[0].Request.Args = []string{"postgres:16", "--password=super-secret"}
		plan.Steps[0].Request.Env = map[string]string{"POSTGRES_PASSWORD": "super-secret"}
		plan.Steps[0].Request.Metadata = map[string]any{"dsn": "postgres://postgres:super-secret@localhost/postgres"}
		plan.Steps[0].Resources[0].Metadata = map[string]any{"password": "super-secret"}
		runtime := templateexec.NewExecutionRuntime(store, plugin)

		_, err := runtime.Execute(context.Background(), plan, templateexec.ExecuteOptions{})

		Expect(err).ToNot(HaveOccurred())
		Expect(plugin.calls[0].req.Command).To(Equal("install"))
		Expect(plugin.calls[0].req.Items).To(HaveLen(1))
		Expect(string(plugin.calls[0].req.Items[0])).To(ContainSubstring(`"id":"postgres:16"`))
		Expect(string(plugin.calls[0].req.Settings)).To(ContainSubstring(`"password":"super-secret"`))
		Expect(plugin.calls[0].opts.Env).To(Equal(map[string]string{"POSTGRES_PASSWORD": "super-secret"}))
		run := store.runs[plan.ID]
		Expect(run.Plan.Steps[0].Request.Args).To(ContainElement("--password=[REDACTED]"))
		Expect(run.Plan.Steps[0].Request.Env["POSTGRES_PASSWORD"]).To(Equal("[REDACTED]"))
		op := store.operations["databases-install-1-001-postgres"]
		Expect(op.Request.Args).To(ContainElement("--password=[REDACTED]"))
		Expect(op.Outputs["args"]).To(ContainElement("--password=[REDACTED]"))
		Expect(op.Outputs).ToNot(HaveKey("env"))
		resource := store.resources["databases-install-1-001-postgres-resource-001"]
		Expect(resource.Inputs["dsn"]).To(Equal("postgres://postgres:[REDACTED]@localhost/postgres"))
		Expect(resource.Metadata["password"]).To(Equal("[REDACTED]"))
	})

	It("passes plugin step env, working_dir and min_version to the plugin executor", func() {
		workDir := GinkgoT().TempDir()
		plan.Steps[0].Request.Env = map[string]string{"VIRTUAL_ENV": "/tmp/venv"}
		plan.Steps[0].Request.WorkingDir = workDir
		plan.Steps[0].Request.MinPluginVersion = "0.2.9"
		runtime := templateexec.NewExecutionRuntime(store, plugin)

		_, err := runtime.Execute(context.Background(), plan, templateexec.ExecuteOptions{})

		Expect(err).ToNot(HaveOccurred())
		Expect(plugin.calls).To(HaveLen(1))
		Expect(plugin.calls[0].opts.Env).To(Equal(map[string]string{"VIRTUAL_ENV": "/tmp/venv"}))
		Expect(plugin.calls[0].opts.WorkingDir).To(Equal(workDir))
		Expect(plugin.calls[0].opts.MinVersion).To(Equal("0.2.9"))
	})

	It("redacts sensitive answers in step errors and fails a step that can't be prepared", func() {
		dir := GinkgoT().TempDir()
		plan.SensitiveValues = []string{"super-secret"}
		plan.Steps = []templates.PlannedStep{
			{
				ID: "copy", Type: templates.StepTypeFile, OnError: templates.ErrorPolicyContinue,
				Request: templates.ExecutionRequest{Command: "copy", Metadata: map[string]any{"source": filepath.Join(dir, "super-secret"), "destination": filepath.Join(dir, "out")}},
			},
			{
				ID: "directory", Type: templates.StepTypeFile, OnError: templates.ErrorPolicyContinue,
				Request: templates.ExecutionRequest{Command: "write", Metadata: map[string]any{"destination": dir, "content": "x"}},
			},
		}

		result, err := templateexec.NewExecutionRuntime(store, plugin).Execute(context.Background(), plan, templateexec.ExecuteOptions{})

		Expect(err).NotTo(HaveOccurred())
		Expect(result.ContinuedFailures).To(HaveLen(2))
		copyOperation := store.operations["databases-install-1-001-copy"]
		for _, text := range []string{result.ContinuedFailures[0].Error, store.runs[plan.ID].Error, copyOperation.Error} {
			Expect(text).To(ContainSubstring("[REDACTED]"))
			Expect(text).NotTo(ContainSubstring("super-secret"))
		}
		Expect(store.operations["databases-install-1-002-directory"].Status).To(Equal(state.OperationStatusFailed))
		Expect(store.operations["databases-install-1-002-directory"].Error).To(ContainSubstring("non-regular file"))
	})

	It("does not write sensitive plaintext to the bbolt state file", func() {
		path := filepath.Join(GinkgoT().TempDir(), "state.db")
		boltStore, err := state.OpenBoltStore(path, 0o600)
		Expect(err).ToNot(HaveOccurred())
		plan.Inputs = map[string]any{"postgres_password": "[REDACTED]"}
		plan.RawInputs = map[string]any{"postgres_password": "super-secret"}
		plan.SensitiveValues = []string{"super-secret"}
		plan.Steps[0].Request.Args = []string{"postgres:16", "--password=super-secret"}
		plan.Steps[0].Request.Env = map[string]string{"POSTGRES_PASSWORD": "super-secret"}
		plan.Steps[0].Request.Metadata = map[string]any{"dsn": "postgres://postgres:super-secret@localhost/postgres"}
		plan.Steps[0].Resources[0].Metadata = map[string]any{"password": "super-secret"}
		runtime := templateexec.NewExecutionRuntime(boltStore, plugin)

		_, err = runtime.Execute(context.Background(), plan, templateexec.ExecuteOptions{})
		Expect(err).ToNot(HaveOccurred())
		Expect(boltStore.Close()).To(Succeed())

		data, err := os.ReadFile(path)
		Expect(err).ToNot(HaveOccurred())
		Expect(bytes.Contains(data, []byte("super-secret"))).To(BeFalse())
		Expect(bytes.Contains(data, []byte("[REDACTED]"))).To(BeTrue())
	})
})
