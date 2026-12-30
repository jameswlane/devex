package templateexec_test

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"github.com/spf13/viper"

	"github.com/jameswlane/devex/apps/cli/internal/state"
	"github.com/jameswlane/devex/apps/cli/internal/templateexec"
	"github.com/jameswlane/devex/apps/cli/internal/templates"
)

// secretPackageFake undoes a step with a request that names the secret.
type secretPackageFake struct {
	reversibleFake
	secret string
	undone []string
}

func (f *secretPackageFake) PrepareCompensation(context.Context, templates.PlannedStep) (templateexec.Compensation, error) {
	return templateexec.Compensation{Kind: "package-remove", AppName: f.secret, Request: templates.ExecutionRequest{Plugin: "tool-demo", Command: "uninstall", Args: []string{f.secret}}}, nil
}

func (f *secretPackageFake) Compensate(_ context.Context, c templateexec.Compensation) error {
	f.undone = append(f.undone, c.Request.Args...)
	return nil
}

var _ = Describe("Saved run records", func() {
	const secret = "Pl4inS3cret"
	var (
		db, dir string
		store   *state.BoltStore
		runtime *templateexec.ExecutionRuntime
	)

	open := func() {
		GinkgoHelper()
		var err error
		store, err = state.OpenBoltStore(db, 0o600)
		Expect(err).NotTo(HaveOccurred())
		runtime = templateexec.NewExecutionRuntime(store, nil)
	}
	// reopen stands for a later devex process, which only has the database.
	reopen := func() {
		GinkgoHelper()
		Expect(store.Close()).To(Succeed())
		data, err := readFile(db)
		Expect(err).NotTo(HaveOccurred())
		Expect(bytes.Contains(data, []byte(secret))).To(BeFalse(), "the database contains the sensitive answer")
		open()
	}
	fileStep := func(command, destination string) templates.PlannedStep {
		return templates.PlannedStep{
			ID: "file", Type: templates.StepTypeFile,
			Request:   templates.ExecutionRequest{Command: command, Metadata: map[string]any{"destination": destination, "content": "new"}},
			Resources: []templates.ResourceDeclaration{{Type: "file", Name: "settings", ExternalID: destination}},
		}
	}
	failingStep := templates.PlannedStep{ID: "boom", Type: templates.StepTypeGroup, OnError: templates.ErrorPolicyRollback}
	planOf := func(steps ...templates.PlannedStep) templates.ExecutionPlan {
		return templates.ExecutionPlan{ID: "run", TemplateID: "demo", Action: templates.LifecycleInstall, SensitiveValues: []string{secret, "An0therS3cret"}, Steps: steps}
	}

	BeforeEach(func() {
		dir = GinkgoT().TempDir()
		db = filepath.Join(GinkgoT().TempDir(), "state.db")
		previous := viper.Get(state.DBPathConfigKey)
		viper.Set(state.DBPathConfigKey, db)
		DeferCleanup(func() { viper.Set(state.DBPathConfigKey, previous) })
		open()
		DeferCleanup(func() { _ = store.Close() })
	})

	Context("when undoing a step needs a sensitive answer (#1452)", func() {
		DescribeTable("a later rollback names the step to undo by hand and changes nothing",
			func(command, path, existing, instruction string) {
				target := filepath.Join(dir, filepath.FromSlash(path))
				if existing != "" {
					Expect(os.MkdirAll(filepath.Dir(target), 0o700)).To(Succeed())
					Expect(os.WriteFile(target, []byte(existing), 0o600)).To(Succeed())
				}
				_, err := runtime.Execute(context.Background(), planOf(fileStep(command, dir+"/"+path)), templateexec.ExecuteOptions{})
				Expect(err).NotTo(HaveOccurred())
				reopen()

				for _, dryRun := range []bool{true, false, false} {
					outcomes, err := runtime.Rollback(context.Background(), "run", dryRun)
					Expect(err).NotTo(HaveOccurred())
					Expect(outcomes).To(HaveLen(1))
					Expect(outcomes[0].Status).To(Equal("manual"))
					Expect(outcomes[0].Detail).To(And(HavePrefix(instruction), ContainSubstring("[REDACTED]")))
				}
				Expect(target).To(BeAnExistingFile())
				reopen()
			},
			Entry("a new file", "write", secret+"/f", "", "Delete "),
			Entry("a new directory", "mkdir", secret, "", "Delete "),
			Entry("an overwritten file", "write", secret+"/f", "old", "Restore "),
		)

		DescribeTable("a rollback in the same run still undoes it",
			func(existing string) {
				target := filepath.Join(dir, secret, "f")
				if existing != "" {
					Expect(os.MkdirAll(filepath.Dir(target), 0o700)).To(Succeed())
					Expect(os.WriteFile(target, []byte(existing), 0o600)).To(Succeed())
				}
				delete(runtime.Executors, templates.StepTypeGroup)
				result, err := runtime.Execute(context.Background(), planOf(fileStep("write", target), failingStep), templateexec.ExecuteOptions{})
				Expect(err).To(HaveOccurred())
				Expect(result.Rollback).To(ContainElement(templateexec.RollbackOutcome{OperationID: "run-001-file", StepID: "file", Status: "completed"}))
				if existing == "" {
					Expect(filepath.Dir(target)).NotTo(BeAnExistingFile())
				} else {
					data, err := readFile(target)
					Expect(err).NotTo(HaveOccurred())
					Expect(string(data)).To(Equal(existing))
				}
				reopen()

				outcomes, err := runtime.Rollback(context.Background(), "run", false)
				Expect(err).NotTo(HaveOccurred())
				Expect(outcomes).To(ContainElement(templateexec.RollbackOutcome{OperationID: "run-001-file", StepID: "file", Status: "already-completed"}))
			},
			Entry("a new file", ""),
			Entry("an overwritten file", "old"),
		)

		It("treats a package named by the answer the same way", func() {
			fake := &secretPackageFake{secret: secret}
			runtime.Executors[templates.StepTypeShell] = fake
			delete(runtime.Executors, templates.StepTypeGroup)
			_, err := runtime.Execute(context.Background(), planOf(templates.PlannedStep{ID: "package", Type: templates.StepTypeShell}, failingStep), templateexec.ExecuteOptions{})
			Expect(err).To(HaveOccurred())
			Expect(fake.undone).To(Equal([]string{secret}))
			reopen()
		})

		It("hides an answer that cleaning the path leaves only a part of", func() {
			plan := planOf(fileStep("mkdir", dir+"/"+secret+"/rest/../kept"))
			plan.SensitiveValues = []string{secret + "/rest"}
			_, err := runtime.Execute(context.Background(), plan, templateexec.ExecuteOptions{})
			Expect(err).NotTo(HaveOccurred())
			Expect(filepath.Join(dir, secret, "kept")).To(BeADirectory())
			reopen()
		})

		It("keeps automatic rollback when only the file's content is sensitive", func() {
			target := filepath.Join(dir, "f")
			step := fileStep("write", target)
			step.Request.Metadata["content"] = secret
			_, err := runtime.Execute(context.Background(), planOf(step), templateexec.ExecuteOptions{})
			Expect(err).NotTo(HaveOccurred())
			reopen()
			outcomes, err := runtime.Rollback(context.Background(), "run", false)
			Expect(err).NotTo(HaveOccurred())
			Expect(outcomes).To(Equal([]templateexec.RollbackOutcome{{OperationID: "run-001-file", StepID: "file", Status: "completed"}}))
			Expect(target).NotTo(BeAnExistingFile())
		})
	})

	Context("when a step ID contains a sensitive answer (#1512)", func() {
		var target string
		var shell *reversibleFake
		write := func(id, content string, dependsOn ...string) templates.PlannedStep {
			step := fileStep("write", target)
			step.ID, step.DependsOn = id, dependsOn
			step.Request.Metadata["content"] = content
			return step
		}
		statuses := func(outcomes []templateexec.RollbackOutcome) []string {
			all := make([]string, len(outcomes))
			for index, outcome := range outcomes {
				all[index] = outcome.StepID + " " + outcome.Status
			}
			return all
		}
		present := func() []string {
			GinkgoHelper()
			resources, err := store.ListResourcesByRun(context.Background(), "run")
			Expect(err).NotTo(HaveOccurred())
			var names []string
			for _, resource := range resources {
				if resource.RemovedAt == nil {
					names = append(names, resource.Name)
				}
			}
			return names
		}

		BeforeEach(func() {
			target = filepath.Join(dir, "order.txt")
			Expect(os.WriteFile(target, []byte("orig"), 0o600)).To(Succeed())
			shell = &reversibleFake{original: errors.New("boom")}
		})

		DescribeTable("undoes the steps in reverse plan order", func(first, second string, later bool) {
			runtime.Executors[templates.StepTypeShell] = shell
			boom := templates.PlannedStep{ID: "failure", Type: templates.StepTypeShell, DependsOn: []string{second}}
			result, err := runtime.Execute(context.Background(), planOf(write(first, "one"), write(second, "two", first), boom), templateexec.ExecuteOptions{RollbackOnFailure: !later})
			Expect(err).To(MatchError(shell.original))
			outcomes := result.Rollback
			reopen()
			if later {
				runtime.Executors[templates.StepTypeShell] = shell
				outcomes, err = runtime.Rollback(context.Background(), "run", false)
				Expect(err).NotTo(HaveOccurred())
			}
			redacted := strings.NewReplacer(secret, "[REDACTED]", "An0therS3cret", "[REDACTED]")
			Expect(statuses(outcomes)).To(Equal([]string{"failure completed", redacted.Replace(second) + " completed", redacted.Replace(first) + " completed"}))
			data, err := readFile(target)
			Expect(err).NotTo(HaveOccurred())
			Expect(string(data)).To(Equal("orig"))
			Expect(present()).To(BeEmpty())
			reopen()
		},
			Entry("with --rollback-on-failure", "first-"+secret, "second-"+secret, false),
			Entry("with a later devex rollback --run", "first-"+secret, "second-"+secret, true),
			Entry("when redaction makes the IDs equal", "write-"+secret, "write-An0therS3cret", false),
			Entry("later, when redaction makes the IDs equal", "write-"+secret, "write-An0therS3cret", true),
		)

		It("undoes each step with its own type and keeps the resources of the others", func() {
			runtime.Executors[templates.StepTypeShell] = shell
			tool := templates.PlannedStep{
				ID: "set-An0therS3cret", Type: templates.StepTypeShell,
				Resources: []templates.ResourceDeclaration{{Type: "tool", Name: "tool", ExternalID: "tool"}},
			}
			_, err := runtime.Execute(context.Background(), planOf(tool, write("set-"+secret, "one")), templateexec.ExecuteOptions{})
			Expect(err).NotTo(HaveOccurred())
			Expect(present()).To(ConsistOf("settings", "tool"))
			reopen()

			// The tool's undo needs the answer, so it is left to the user.
			outcomes, err := runtime.Rollback(context.Background(), "run", false)
			Expect(err).NotTo(HaveOccurred())
			Expect(statuses(outcomes)).To(Equal([]string{"set-[REDACTED] completed", "set-[REDACTED] manual"}))
			Expect(readFile(target)).To(Equal([]byte("orig")))
			Expect(present()).To(Equal([]string{"tool"}))
		})

		// olderRun saves a run the way versions before the fix did: the plan is
		// redacted, and the operation IDs come from name.
		olderRun := func(name func(index int, stepID string) string) {
			GinkgoHelper()
			ctx := context.Background()
			plan := planOf(write("first-"+secret, "one"), write("second-"+secret, "two"))
			Expect(store.CreateRun(ctx, state.TemplateRun{ID: "run", TemplateID: "demo", Action: plan.Action, Status: state.RunStatusFailed, Plan: templates.RedactPlanWithSensitiveValues(plan)})).To(Succeed())
			for index, step := range plan.Steps {
				compensation, err := templateexec.FileStepExecutor{}.PrepareCompensation(ctx, step)
				Expect(err).NotTo(HaveOccurred())
				_, err = templateexec.FileStepExecutor{}.ExecuteStep(ctx, step)
				Expect(err).NotTo(HaveOccurred())
				Expect(store.RecordOperation(ctx, state.OperationRecord{
					ID: name(index, step.ID), RunID: "run", TemplateID: "demo", StepID: strings.ReplaceAll(step.ID, secret, "[REDACTED]"),
					Status: state.OperationStatusSucceeded, Outputs: map[string]any{"lifecycle_compensation": compensation},
				})).To(Succeed())
			}
		}

		It("rolls back a run an older version saved", func() {
			olderRun(func(index int, stepID string) string { return fmt.Sprintf("run-%03d-%s", index+1, stepID) })
			outcomes, err := runtime.Rollback(context.Background(), "run", false)
			Expect(err).NotTo(HaveOccurred())
			Expect(statuses(outcomes)).To(Equal([]string{"second-[REDACTED] completed", "first-[REDACTED] completed"}))
			Expect(readFile(target)).To(Equal([]byte("orig")))
		})

		It("changes nothing and says so when a record doesn't tell the order", func() {
			olderRun(func(_ int, stepID string) string { return "run-" + stepID })
			for _, dryRun := range []bool{true, false} {
				outcomes, err := runtime.Rollback(context.Background(), "run", dryRun)
				Expect(err).To(MatchError(And(ContainSubstring("can't roll back run run"), ContainSubstring("nothing was changed"))))
				Expect(outcomes).To(BeEmpty())
			}
			Expect(readFile(target)).To(Equal([]byte("two")))
		})

		It("skips a completed step on a resume, and never saves the answer", func() {
			shell.original = errors.New("boom")
			runtime.Executors[templates.StepTypeShell] = shell
			plan := planOf(
				templates.PlannedStep{ID: "done-" + secret, Type: templates.StepTypeShell, Idempotent: true},
				templates.PlannedStep{ID: "done-An0therS3cret", Type: templates.StepTypeShell, Idempotent: true, DependsOn: []string{"done-" + secret}},
				templates.PlannedStep{ID: "failure", Type: templates.StepTypeShell, Idempotent: true, DependsOn: []string{"done-An0therS3cret"}},
			)
			_, err := runtime.Execute(context.Background(), plan, templateexec.ExecuteOptions{})
			Expect(err).To(HaveOccurred())
			reopen()

			runtime.Executors[templates.StepTypeShell] = shell
			shell.calls, shell.original = nil, nil
			plan.ID = "resumed"
			_, err = runtime.Execute(context.Background(), plan, templateexec.ExecuteOptions{ResumeRunID: "run"})
			Expect(err).NotTo(HaveOccurred())
			Expect(shell.calls).To(Equal([]string{"execute:failure"}))
			reopen()
		})

		It("hides the answer when a step is left out because its dependency failed", func() {
			runtime.Executors[templates.StepTypeShell] = shell
			result, err := runtime.Execute(context.Background(), planOf(
				templates.PlannedStep{ID: "failure", Type: templates.StepTypeShell, OnError: templates.ErrorPolicyContinue},
				templates.PlannedStep{ID: "after-" + secret, Type: templates.StepTypeShell, OnError: templates.ErrorPolicyContinue, DependsOn: []string{"failure"}},
			), templateexec.ExecuteOptions{})
			Expect(err).NotTo(HaveOccurred())
			Expect(result.ContinuedFailures).To(ContainElement(templateexec.StepFailure{StepID: "after-[REDACTED]", Error: "after-[REDACTED]: dependency failed"}))
			reopen()
		})
	})

	DescribeTable("gives each declared resource its own record (#1435)",
		func(want int, steps ...templates.PlannedStep) {
			_, err := runtime.Execute(context.Background(), planOf(steps...), templateexec.ExecuteOptions{})
			Expect(err).NotTo(HaveOccurred())
			resources, err := store.ListResourcesByRun(context.Background(), "run")
			Expect(err).NotTo(HaveOccurred())
			Expect(resources).To(HaveLen(want))
		},
		Entry("different types", 2, declaring("db", "container|db|devex-db", "volume|db|devex-db")),
		Entry("different names", 2, declaring("db", "container|db|devex-db", "container|db-data|devex-db")),
		Entry("external IDs that differ in punctuation", 2, declaring("db", "container|db|a/b", "container|db|a-b")),
		Entry("external IDs that redaction makes equal", 2, declaring("db", "container|db|"+secret, "container|db|An0therS3cret")),
		Entry("steps whose ID and external ID join to the same text", 2, declaring("a", "container|db|b-c"), declaring("a-b", "container|db|c")),
		Entry("the same resource declared twice", 1, declaring("db", "container|db|devex-db", "container|db|devex-db")),
	)
})

// declaring returns a step that declares resources given as type|name|external ID.
func declaring(id string, resources ...string) templates.PlannedStep {
	step := templates.PlannedStep{ID: id, Type: templates.StepTypeGroup}
	for _, resource := range resources {
		fields := strings.Split(resource, "|")
		step.Resources = append(step.Resources, templates.ResourceDeclaration{Type: fields[0], Name: fields[1], ExternalID: fields[2]})
	}
	return step
}

func readFile(path string) ([]byte, error) {
	return fs.ReadFile(os.DirFS(filepath.Dir(path)), filepath.Base(path))
}
