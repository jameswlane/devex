//go:build integration

package main_test

import (
	"context"
	"fmt"
	"os"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	main "github.com/jameswlane/devex/packages/package-manager-docker"
	sdk "github.com/jameswlane/devex/packages/plugin-sdk"
	"github.com/jameswlane/devex/packages/plugin-sdk/sdktest"
)

// MockDockerLogger captures log output for error handling tests.
type MockDockerLogger struct {
	messages []string
	errors   []string
	warnings []string
	silent   bool
}

func (m *MockDockerLogger) Printf(format string, args ...any) {
	if !m.silent {
		m.messages = append(m.messages, fmt.Sprintf(format, args...))
	}
}

func (m *MockDockerLogger) Println(msg string, args ...any) {
	if !m.silent {
		if len(args) > 0 {
			m.messages = append(m.messages, fmt.Sprintf(msg, args...))
		} else {
			m.messages = append(m.messages, msg)
		}
	}
}

func (m *MockDockerLogger) Success(msg string, args ...any) {
	if !m.silent {
		m.messages = append(m.messages, fmt.Sprintf("SUCCESS: "+msg, args...))
	}
}

func (m *MockDockerLogger) Warning(msg string, args ...any) {
	if !m.silent {
		m.warnings = append(m.warnings, fmt.Sprintf(msg, args...))
	}
}

func (m *MockDockerLogger) ErrorMsg(msg string, args ...any) {
	if !m.silent {
		m.errors = append(m.errors, fmt.Sprintf(msg, args...))
	}
}

func (m *MockDockerLogger) Info(msg string, _ ...any) {
	if !m.silent {
		m.messages = append(m.messages, "INFO: "+msg)
	}
}

func (m *MockDockerLogger) Warn(msg string, _ ...any) {
	if !m.silent {
		m.warnings = append(m.warnings, "WARN: "+msg)
	}
}

func (m *MockDockerLogger) Error(msg string, err error, _ ...any) {
	if !m.silent {
		if err != nil {
			m.errors = append(m.errors, fmt.Sprintf("ERROR: %s - %v", msg, err))
		} else {
			m.errors = append(m.errors, "ERROR: "+msg)
		}
	}
}

func (m *MockDockerLogger) Debug(msg string, _ ...any) {
	if !m.silent {
		m.messages = append(m.messages, "DEBUG: "+msg)
	}
}

var _ = Describe("Docker Plugin Error Handling", Label("integration"), func() {
	var (
		plugin     *main.DockerInstaller
		mockLogger *MockDockerLogger
		tempDir    string
	)

	BeforeEach(func() {
		mockLogger = &MockDockerLogger{}
		plugin = main.NewDockerPlugin()
		plugin.SetLogger(mockLogger)

		var err error
		tempDir, err = os.MkdirTemp("", "docker-error-test-*")
		Expect(err).NotTo(HaveOccurred())
	})

	AfterEach(func() {
		if tempDir != "" {
			_ = os.RemoveAll(tempDir)
		}
	})

	It("rejects invalid commands and missing arguments", func() {
		for _, cmd := range []string{sdk.CommandInstall, sdk.CommandUninstall, "start", "stop", "restart", "pull", "push", "rmi", "logs", "exec", "compose"} {
			_, err := sdktest.RunProvider(context.Background(), plugin, sdktest.NewRequest(cmd).Build())
			Expect(err).To(MatchError(MatchRegexp("no .+ specified|docker exec takes")), "expected error for empty %s", cmd)
		}

		_, err := sdktest.RunProvider(context.Background(), plugin, sdktest.NewRequest("invalid-docker-command").Build())
		Expect(err).To(MatchError(ContainSubstring("unknown command")))
	})
})
