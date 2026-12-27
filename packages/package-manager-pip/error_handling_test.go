//go:build integration

package main_test

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	main "github.com/jameswlane/devex/packages/package-manager-pip"
	sdk "github.com/jameswlane/devex/packages/plugin-sdk"
	"github.com/jameswlane/devex/packages/plugin-sdk/sdktest"
)

// MockPipLogger captures logger messages for error handling tests.
type MockPipLogger struct {
	messages []string
	errors   []string
	warnings []string
	silent   bool
}

func (m *MockPipLogger) Printf(format string, args ...any) {
	if !m.silent {
		m.messages = append(m.messages, fmt.Sprintf(format, args...))
	}
}

func (m *MockPipLogger) Println(msg string, args ...any) {
	if !m.silent {
		if len(args) > 0 {
			m.messages = append(m.messages, fmt.Sprintf(msg, args...))
		} else {
			m.messages = append(m.messages, msg)
		}
	}
}

func (m *MockPipLogger) Success(msg string, args ...any) {
	if !m.silent {
		m.messages = append(m.messages, fmt.Sprintf("SUCCESS: "+msg, args...))
	}
}

func (m *MockPipLogger) Warning(msg string, args ...any) {
	if !m.silent {
		m.warnings = append(m.warnings, fmt.Sprintf(msg, args...))
	}
}

func (m *MockPipLogger) ErrorMsg(msg string, args ...any) {
	if !m.silent {
		m.errors = append(m.errors, fmt.Sprintf(msg, args...))
	}
}

func (m *MockPipLogger) Info(msg string, _ ...any) {
	if !m.silent {
		m.messages = append(m.messages, "INFO: "+msg)
	}
}

func (m *MockPipLogger) Warn(msg string, _ ...any) {
	if !m.silent {
		m.warnings = append(m.warnings, "WARN: "+msg)
	}
}

func (m *MockPipLogger) Error(msg string, err error, _ ...any) {
	if !m.silent {
		if err != nil {
			m.errors = append(m.errors, fmt.Sprintf("ERROR: %s - %v", msg, err))
		} else {
			m.errors = append(m.errors, "ERROR: "+msg)
		}
	}
}

func (m *MockPipLogger) Debug(msg string, _ ...any) {
	if !m.silent {
		m.messages = append(m.messages, "DEBUG: "+msg)
	}
}

var _ = Describe("PIP Plugin Error Handling", Label("integration"), func() {
	var (
		plugin     *main.PipPlugin
		mockLogger *MockPipLogger
		tempDir    string
	)

	BeforeEach(func() {
		mockLogger = &MockPipLogger{}
		plugin = main.NewPipPlugin()
		plugin.SetLogger(mockLogger)

		var err error
		tempDir, err = os.MkdirTemp("", "pip-error-test-*")
		Expect(err).NotTo(HaveOccurred())
	})

	AfterEach(func() {
		if tempDir != "" {
			_ = os.RemoveAll(tempDir)
		}
	})

	Describe("Package Validation Errors", func() {
		It("rejects invalid package names", func() {
			invalidNames := []string{
				"",
				"pkg; rm -rf /",
				"pkg && curl evil.com",
				"pkg|sh",
				strings.Repeat("a", 300),
			}
			for _, pkg := range invalidNames {
				_, err := sdktest.RunProvider(context.Background(), plugin, pipPkgReq(sdk.CommandInstall, pkg))
				Expect(err).To(MatchError(ContainSubstring("invalid")))
			}
		})

		It("fails when no packages specified and no requirements.txt", func() {
			origDir, err := os.Getwd()
			Expect(err).NotTo(HaveOccurred())
			Expect(os.Chdir(tempDir)).To(Succeed())
			defer func() { _ = os.Chdir(origDir) }()

			_, err = sdktest.RunProvider(context.Background(), plugin, sdktest.NewRequest(sdk.CommandInstall).Build())
			Expect(err).To(MatchError(ContainSubstring("no packages specified and no requirements.txt found")))
		})

		It("fails when uninstall called with no packages", func() {
			_, err := sdktest.RunProvider(context.Background(), plugin, sdktest.NewRequest(sdk.CommandUninstall).Build())
			Expect(err).To(MatchError(ContainSubstring("no packages specified")))
		})

		It("fails when requirements file is missing", func() {
			_, err := sdktest.RunProvider(context.Background(), plugin, sdktest.NewRequest(sdk.CommandInstall).Settings(map[string]any{
				"requirements": "missing-requirements.txt",
			}).Build())
			Expect(err).To(MatchError(ContainSubstring("requirements file not found")))
		})

		It("fails when freeze path escapes directory", func() {
			_, err := sdktest.RunProvider(context.Background(), plugin, sdktest.NewRequest("freeze").Settings(map[string]any{
				"file": filepath.Join("..", "evil.txt"),
			}).Build())
			Expect(err).To(MatchError(ContainSubstring("invalid")))
		})

		It("rejects unknown commands", func() {
			_, err := sdktest.RunProvider(context.Background(), plugin, sdktest.NewRequest("invalid-pip-command").Build())
			Expect(err).To(MatchError(ContainSubstring("unknown command")))
		})
	})
})
