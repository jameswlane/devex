package state

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"testing"

	"github.com/jameswlane/devex/apps/cli/internal/log"
	"github.com/jameswlane/devex/apps/cli/internal/testhelper"
	"github.com/jameswlane/devex/packages/plugin-sdk/sdktest"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"github.com/spf13/viper"
)

func TestAudit(t *testing.T) { RegisterFailHandler(Fail); RunSpecs(t, "Installation audit") }

var _ = Describe("Installation audit persistence", func() {
	BeforeEach(func() {
		testhelper.SetProfileEnv(GinkgoT(), GinkgoT().TempDir())
		GinkgoT().Setenv("XDG_STATE_HOME", GinkgoT().TempDir())
		GinkgoT().Setenv("DEVEX_STATE_DIR", "")
		GinkgoT().Setenv("SUDO_USER", "")
		GinkgoT().Setenv("USER", "auditor")
		viper.Reset()
		DeferCleanup(viper.Reset)
		log.InitTestLogger()
		sdktest.NewRecorder(GinkgoT())
	})
	read := func() []AuditEvent {
		path, err := ConfiguredDBPath()
		Expect(err).NotTo(HaveOccurred())
		store, err := OpenBoltStore(path, 0o600)
		Expect(err).NotTo(HaveOccurred())
		defer store.Close()
		events, err := store.ListAudit(AuditFilter{})
		Expect(err).NotTo(HaveOccurred())
		return events
	}
	It("persists correlated start/result snapshots, metadata and skipped steps", func() {
		DeferCleanup(log.SetCLIVersion, log.CLIVersion())
		log.SetCLIVersion("1.2.3")
		ctx, done := BeginApplication(context.Background(), "editor", "plain", map[string]string{"app": "editor"})
		Expect(AuditStep(ctx, "install", true, func() error { return nil })).To(Succeed())
		done(nil)
		events := read()
		Expect(events).To(HaveLen(12))
		Expect(events[0].Actor).To(Equal("devex-test-user"))
		Expect(events[0].ToolVersion).To(Equal("1.2.3"))
		Expect(events[0].PlanID).To(HavePrefix("sha256:"))
		Expect(events[0].PolicyID).To(Equal("installation-v1"))
		Expect(events[0].Event).To(Equal("start"))
		Expect(events[0].Status).To(Equal(OperationStatusRunning))
		Expect(events[11].ID).To(Equal(events[0].ID))
		Expect(events[11].Status).To(Equal(OperationStatusSucceeded))
		Expect(events[11].CompletedAt).NotTo(BeNil())
		for i, event := range events {
			Expect(event.Sequence).To(Equal(uint64(i + 1)))
			Expect(event.RunID).To(Equal(events[0].RunID))
			Expect(event.SchemaVersion).To(Equal(1))
			Expect(event.Timestamp.IsZero()).To(BeFalse())
		}
		path, err := ConfiguredDBPath()
		Expect(err).NotTo(HaveOccurred())
		info, err := os.Stat(path)
		Expect(err).NotTo(HaveOccurred())
		if runtime.GOOS != "windows" {
			Expect(info.Mode().Perm()).To(Equal(os.FileMode(0o600)))
		}
	})
	It("redacts credentials in errors and metadata before writing any bytes", func() {
		GinkgoT().Setenv("DEPLOY_TOKEN", "environment-secret")
		ctx, done := BeginApplication(context.Background(), "password=target-secret", "plain", map[string]string{"password": "unlabeled-plan-value"})
		err := AuditStep(ctx, "install", true, func() error {
			return fmt.Errorf("password='two word secret' --token flag-secret https://alice:url-secret@example.org/a?token=query-secret Bearer bearer-secret environment-secret Authorization: Bearer header-secret unlabeled-plan-value")
		})
		done(err)
		data, marshalErr := json.Marshal(read())
		Expect(marshalErr).NotTo(HaveOccurred())
		for _, secret := range []string{"target-secret", "two word secret", "flag-secret", "url-secret", "query-secret", "bearer-secret", "environment-secret", "header-secret", "unlabeled-plan-value"} {
			Expect(string(data)).NotTo(ContainSubstring(secret))
		}
		Expect(string(data)).To(ContainSubstring("[REDACTED"))
	})
	It("does not redact short flag-like secret environment values in unlabeled audit text", func() {
		GinkgoT().Setenv("GITHUB_TOKEN", "1")
		GinkgoT().Setenv("API_SECRET", "true")
		GinkgoT().Setenv("DEPLOY_TOKEN", "ghp_a1b2c3d4e5f6g7h8i9j0")
		RecordApprovalDecision("sha256:plan", "alice", "acme@2026.11.1", fmt.Errorf("failed with ghp_a1b2c3d4e5f6g7h8i9j0 token=1 step 1 enabled=true"))
		events := read()
		Expect(events).To(HaveLen(1))
		Expect(events[0].PolicyID).To(Equal("acme@2026.11.1"))
		Expect(events[0].Error).To(Equal("failed with [REDACTED] token=[REDACTED] step 1 enabled=true"))
	})
	It("preserves versions and targets when plan secrets are short while still scrubbing error echoes", func() {
		plan := map[string]string{"install_command": "USE_TOKEN=1 PIN_SECRET=4821 USER_TOKEN=devex install.sh"}
		DeferCleanup(log.SetCLIVersion, log.CLIVersion())
		log.SetCLIVersion("1.2.3")
		ctx, done := BeginApplication(context.Background(), "node18", "plain", plan)
		err := AuditStep(ctx, "install", true, func() error {
			return fmt.Errorf("authentication failed for 4821")
		})
		done(err)
		events := read()
		Expect(events).NotTo(BeEmpty())
		for _, event := range events {
			Expect(event.ToolVersion).To(Equal("1.2.3"))
			Expect(event.Target).To(Equal("node18"))
			Expect(event.Actor).To(Equal("devex-test-user"))
		}
		// The PIN contains the other secret, 1; no part of it may be left behind.
		Expect(events[len(events)-1].Error).To(Equal("authentication failed for [REDACTED]"))
	})
	It("still redacts longer plan secrets from both errors and targets", func() {
		plan := map[string]string{"install_command": "API_TOKEN=s3cr3tval install.sh"}
		DeferCleanup(log.SetCLIVersion, log.CLIVersion())
		log.SetCLIVersion("1.2.3")
		ctx, done := BeginApplication(context.Background(), "app-s3cr3tval", "plain", plan)
		err := AuditStep(ctx, "install", true, func() error {
			return fmt.Errorf("failed with s3cr3tval")
		})
		done(err)
		events := read()
		Expect(events).NotTo(BeEmpty())
		for _, event := range events {
			Expect(event.Target).To(Equal("app-[REDACTED]"))
		}
		Expect(events[len(events)-1].Error).To(Equal("failed with [REDACTED]"))
	})
	It("redacts overlapping plan secrets without leaving a tail behind", func() {
		plan := map[string]string{"first_token": "abcdefg7", "second_token": "cdefg7hi"}
		ctx, done := BeginApplication(context.Background(), "editor", "plain", plan)
		err := AuditStep(ctx, "install", true, func() error {
			return fmt.Errorf("got abcdefg7hi here")
		})
		done(err)
		events := read()
		Expect(events).NotTo(BeEmpty())
		Expect(events[len(events)-1].Error).To(Equal("got [REDACTED] here"))
	})
	It("redacts overlapping environment secrets without leaving a tail behind", func() {
		GinkgoT().Setenv("FIRST_AUDIT_TOKEN", "abcdefg7")
		GinkgoT().Setenv("SECOND_AUDIT_TOKEN", "cdefg7hi")
		ctx, done := BeginApplication(context.Background(), "editor", "plain", map[string]string{"app": "editor"})
		err := AuditStep(ctx, "install", true, func() error {
			return fmt.Errorf("got abcdefg7hi here")
		})
		done(err)
		events := read()
		Expect(events).NotTo(BeEmpty())
		Expect(events[len(events)-1].Error).To(Equal("got [REDACTED] here"))
	})
	It("redacts an environment secret overlapping a plan secret without leaving a tail behind", func() {
		GinkgoT().Setenv("DEPLOY_TOKEN", "abcdefg7")
		plan := map[string]string{"password": "cdefg7hi"}
		ctx, done := BeginApplication(context.Background(), "editor", "plain", plan)
		err := AuditStep(ctx, "install", true, func() error {
			return fmt.Errorf("got abcdefg7hi here")
		})
		done(err)
		events := read()
		Expect(events).NotTo(BeEmpty())
		Expect(events[len(events)-1].Error).To(Equal("got [REDACTED] here"))
	})
	It("redacts a whole environment secret with a comma when labelled or unlabelled", func() {
		GinkgoT().Setenv("DB_PASSWORD", "abc,defgh")
		ctx, done := BeginApplication(context.Background(), "editor", "plain", map[string]string{"app": "editor"})
		err := AuditStep(ctx, "install", true, func() error {
			return fmt.Errorf("login failed: password=abc,defgh")
		})
		done(err)
		events := read()
		Expect(events).NotTo(BeEmpty())
		Expect(events[len(events)-1].Error).To(Equal("login failed: password=[REDACTED]"))

		ctx2, done2 := BeginApplication(context.Background(), "editor", "plain", map[string]string{"app": "editor"})
		err2 := AuditStep(ctx2, "install", true, func() error {
			return fmt.Errorf("login failed: abc,defgh")
		})
		done2(err2)
		events = read()
		Expect(events[len(events)-1].Error).To(Equal("login failed: [REDACTED]"))
	})
	It("redacts a whole plan secret with a comma when labelled or unlabelled", func() {
		plan := map[string]string{"password": "abc,defgh"}
		ctx, done := BeginApplication(context.Background(), "editor", "plain", plan)
		err := AuditStep(ctx, "install", true, func() error {
			return fmt.Errorf("login failed: password=abc,defgh")
		})
		done(err)
		events := read()
		Expect(events).NotTo(BeEmpty())
		Expect(events[len(events)-1].Error).To(Equal("login failed: password=[REDACTED]"))

		ctx2, done2 := BeginApplication(context.Background(), "editor", "plain", plan)
		err2 := AuditStep(ctx2, "install", true, func() error {
			return fmt.Errorf("login failed: abc,defgh")
		})
		done2(err2)
		events = read()
		Expect(events[len(events)-1].Error).To(Equal("login failed: [REDACTED]"))
	})
	It("redacts whole labelled secrets containing spaces, semicolons, or Bearer headers", func() {
		GinkgoT().Setenv("SPACE_PASSWORD", "abc defgh")
		GinkgoT().Setenv("SEMI_PASSWORD", "abc;defgh")
		GinkgoT().Setenv("BEARER_TOKEN", "abc,defgh")
		ctx, done := BeginApplication(context.Background(), "editor", "plain", map[string]string{"app": "editor"})
		err := AuditStep(ctx, "install", true, func() error {
			return fmt.Errorf("password=abc defgh | password=abc;defgh | Authorization: Bearer abc,defgh")
		})
		done(err)
		events := read()
		Expect(events).NotTo(BeEmpty())
		Expect(events[len(events)-1].Error).To(Equal("password=[REDACTED] | password=[REDACTED] | Authorization: [REDACTED]"))
	})
	It("redacts a whole labelled plan secret from audit metadata", func() {
		plan := map[string]string{"password": "abc,defgh"}
		_, done := BeginApplication(context.Background(), "password=abc,defgh", "plain", plan)
		done(nil)
		events := read()
		Expect(events).NotTo(BeEmpty())
		for _, event := range events {
			Expect(event.Target).To(Equal("password=[REDACTED]"))
		}
	})
	It("redacts a whole labelled secret even when a one-character plan secret is also present", func() {
		plan := map[string]string{"short_token": "a", "password": "abc,defgh"}
		ctx, done := BeginApplication(context.Background(), "editor", "plain", plan)
		err := AuditStep(ctx, "install", true, func() error {
			return fmt.Errorf("login failed: password=abc,defgh")
		})
		done(err)
		events := read()
		Expect(events).NotTo(BeEmpty())
		Expect(events[len(events)-1].Error).NotTo(ContainSubstring("abc"))
		Expect(events[len(events)-1].Error).NotTo(ContainSubstring("defgh"))
	})
	It("records cancellation even though the caller context can no longer perform I/O", func() {
		ctx, cancel := context.WithCancel(context.Background())
		ctx, done := BeginApplication(ctx, "editor", "tui", "plan")
		cancel()
		err := AuditStep(ctx, "install", true, func() error { Fail("must not execute after cancellation"); return nil })
		Expect(err).To(MatchError(context.Canceled))
		done(err)
		events := read()
		Expect(events[2].Status).To(Equal(OperationStatusCanceled))
		Expect(events[len(events)-1].Status).To(Equal(OperationStatusCanceled))
	})
	It("retains the newest configurable number of events across reopen and supports filters", func() {
		viper.Set("audit.max_entries", 3)
		_, done := BeginApplication(context.Background(), "editor", "plain", "plan")
		done(nil)
		events := read()
		Expect(events).To(HaveLen(3))
		Expect(events[0].Sequence).To(Equal(uint64(10)))
		path, err := ConfiguredDBPath()
		Expect(err).NotTo(HaveOccurred())
		store, err := OpenBoltStore(path, 0o600)
		Expect(err).NotTo(HaveOccurred())
		defer store.Close()
		filtered, err := store.ListAudit(AuditFilter{RunID: events[0].RunID, Target: "editor", Mode: "plain", Event: "result", Status: OperationStatusSucceeded})
		Expect(err).NotTo(HaveOccurred())
		Expect(filtered).To(HaveLen(1))
		empty, err := store.ListAudit(AuditFilter{Target: "unknown"})
		Expect(err).NotTo(HaveOccurred())
		Expect(empty).To(BeEmpty())
		Expect(empty).NotTo(BeNil())
	})
	It("logs a write failure and preserves the operation's success", func() {
		var output bytes.Buffer
		log.InitDefaultLogger(&output)
		DeferCleanup(log.InitTestLogger)
		file := filepath.Join(GinkgoT().TempDir(), "file")
		Expect(os.WriteFile(file, nil, 0o600)).To(Succeed())
		viper.Set(DBPathConfigKey, filepath.Join(file, "state.db"))
		ctx, done := BeginApplication(context.Background(), "editor", "plain", "plan")
		Expect(AuditStep(ctx, "install", true, func() error { return nil })).To(Succeed())
		done(nil)
		Expect(output.String()).To(ContainSubstring("Installation audit write failed"))
	})
})
