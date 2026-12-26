package main_test

import (
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"

	sdk "github.com/jameswlane/devex/packages/plugin-sdk"
	devexpaths "github.com/jameswlane/devex/packages/plugin-sdk/paths"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	devex "github.com/jameswlane/devex/apps/cli/cmd"
	"github.com/jameswlane/devex/apps/cli/internal/log"
	"github.com/jameswlane/devex/apps/cli/internal/testhelper"
)

var _ = Describe("Elevated home ownership hand-back on CLI exit", func() {
	var tempHome string

	captureStderr := func(fn func()) string {
		origStderr := os.Stderr
		r, w, err := os.Pipe()
		Expect(err).NotTo(HaveOccurred())
		os.Stderr = w
		defer func() { os.Stderr = origStderr }()

		fn()

		Expect(w.Close()).To(Succeed())
		out, err := io.ReadAll(r)
		Expect(err).NotTo(HaveOccurred())
		Expect(r.Close()).To(Succeed())
		return string(out)
	}

	BeforeEach(func() {
		if sdk.NewPrivilegeResolver().Elevated {
			Skip("elevated processes resolve the invoking account's home instead of the spec's")
		}
		tempHome = GinkgoT().TempDir()
		testhelper.SetProfileEnv(GinkgoT(), tempHome)
		GinkgoT().Setenv("DEVEX_OFFLINE", "true")
		GinkgoT().Setenv("DEVEX_DISABLE_UPDATE_CHECK", "true")
		GinkgoT().Setenv("DEVEX_NO_UPDATE_CHECK", "1")

		originalExit := devex.Exit
		DeferCleanup(func() {
			devex.Exit = originalExit
			log.InitTestLogger()
		})
	})

	It("hands back before calling Exit in handleError", func() {
		var events []string
		DeferCleanup(devex.SetHandBackForTest(func() error {
			events = append(events, "handback")
			return nil
		}))
		exitCode := 0
		devex.Exit = func(code int) {
			exitCode = code
			events = append(events, "exit")
		}

		captureStderr(func() {
			devex.HandleErrorForTest("testing", errors.New("boom"))
		})

		Expect(exitCode).To(Equal(1))
		Expect(events).To(Equal([]string{"handback", "exit"}))
	})

	It("prints one stderr warning line with a chown hint and preserves exit code when hand-back fails", func() {
		DeferCleanup(devex.SetHandBackForTest(func() error {
			return errors.Join(errors.New("refusing symlinked path /home/alice/.cache/devex"), errors.New("permission denied"))
		}))
		exitCode := 0
		devex.Exit = func(code int) { exitCode = code }

		stderr := captureStderr(func() {
			devex.HandleErrorForTest("testing", errors.New("boom"))
		})

		Expect(exitCode).To(Equal(1))
		var warningLines []string
		for _, line := range strings.Split(strings.TrimSpace(stderr), "\n") {
			if strings.Contains(line, "Warning:") && strings.Contains(line, "root") {
				warningLines = append(warningLines, line)
			}
		}
		Expect(warningLines).To(HaveLen(1), stderr)
		Expect(warningLines[0]).To(ContainSubstring("chown"))
		Expect(warningLines[0]).To(ContainSubstring("refusing symlinked path"))
		Expect(warningLines[0]).To(ContainSubstring("permission denied"))
	})

	It("hands back once on normal early-route exit of main", func() {
		calls := 0
		DeferCleanup(devex.SetHandBackForTest(func() error {
			calls++
			return nil
		}))

		origArgs := os.Args
		DeferCleanup(func() { os.Args = origArgs })
		os.Args = []string{"devex", "--version"}

		exitCalled := false
		devex.Exit = func(int) { exitCalled = true }

		devex.MainForTest()

		Expect(exitCalled).To(BeFalse())
		Expect(calls).To(Equal(1))
	})

	It("hands back before exiting when a command line is rejected", func() {
		var events []string
		DeferCleanup(devex.SetHandBackForTest(func() error {
			events = append(events, "handback")
			return nil
		}))
		origArgs := os.Args
		DeferCleanup(func() { os.Args = origArgs })
		os.Args = []string{"devex", "notacommand"}
		devex.Exit = func(int) { events = append(events, "exit") }

		captureStderr(devex.MainForTest)

		Expect(events[:2]).To(Equal([]string{"handback", "exit"}))
	})

	It("repairs before log initialization and hands back once after closing state on the full normal path", func() {
		dirs := devexpaths.ForHome(tempHome)
		dbPath := filepath.Join(dirs.State, "datastore.db")
		var dbExistedAtCall []bool
		DeferCleanup(devex.SetHandBackForTest(func() error {
			_, err := os.Stat(dbPath)
			dbExistedAtCall = append(dbExistedAtCall, err == nil)
			return nil
		}))

		origArgs := os.Args
		DeferCleanup(func() { os.Args = origArgs })
		os.Args = []string{"devex", "status", "--skip-plugin-download"}

		exitCalled := false
		devex.Exit = func(int) { exitCalled = true }

		devex.MainForTest()

		Expect(exitCalled).To(BeFalse())
		// First call is startup repair before log/db initialization; second is on exit after db/log close.
		Expect(dbExistedAtCall).To(Equal([]bool{false, true}))
	})

	It("hands back once on the notification helper return path", func() {
		calls := 0
		DeferCleanup(devex.SetHandBackForTest(func() error {
			calls++
			return nil
		}))

		origArgs := os.Args
		DeferCleanup(func() { os.Args = origArgs })
		os.Args = []string{"devex", "__devex-update-check"}

		exitCalled := false
		devex.Exit = func(int) { exitCalled = true }

		devex.MainForTest()

		Expect(exitCalled).To(BeFalse())
		Expect(calls).To(Equal(1))
	})

	It("hands back on dry-run invocations", func() {
		calls := 0
		DeferCleanup(devex.SetHandBackForTest(func() error {
			calls++
			return nil
		}))

		origArgs := os.Args
		DeferCleanup(func() { os.Args = origArgs })
		os.Args = []string{"devex", "status", "--dry-run", "--skip-plugin-download"}

		exitCalled := false
		devex.Exit = func(int) { exitCalled = true }

		devex.MainForTest()

		Expect(exitCalled).To(BeFalse())
		// Startup repair plus exit hand-back.
		Expect(calls).To(Equal(2))
	})
})
