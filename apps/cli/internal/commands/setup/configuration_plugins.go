package setup

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"strings"
	"sync"

	"github.com/jameswlane/devex/apps/cli/internal/log"
	sdk "github.com/jameswlane/devex/packages/plugin-sdk"
)

// configurationPluginExecutor runs a plugin through the bootstrap, which
// updates a plugin built for an older protocol before running it.
type configurationPluginExecutor interface {
	RunPluginWithOptions(context.Context, string, sdk.Request, sdk.PluginRunOptions) (sdk.Response, error)
}

// The SDK wraps stderr separately, so stdout and stderr can write concurrently.
type configurationOutput struct {
	buffer bytes.Buffer
	mu     sync.Mutex
}

func (b *configurationOutput) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buffer.Write(p)
}

func (b *configurationOutput) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buffer.String()
}

func gitConfigurationRequest(name, email string) sdk.Request {
	settings := map[string]any{}
	if name != "" {
		settings["name"] = name
	}
	if email != "" {
		settings["email"] = email
	}
	req := sdk.NewRequest("config")
	if len(settings) > 0 {
		raw, _ := sdk.MarshalSettings(settings)
		req.Settings = raw
	}
	return req
}

func gitSSHRequest(mode, path string, apply bool) sdk.Request {
	settings := map[string]any{
		"mode": mode,
		"path": path,
	}
	if apply {
		settings["apply"] = true
	}
	raw, _ := sdk.MarshalSettings(settings)
	req := sdk.NewRequest("ssh")
	req.Settings = raw
	return req
}

func desktopConfigurationRequest(acceptedHash string) sdk.Request {
	raw, _ := sdk.MarshalSettings(map[string]any{"expected_plan": acceptedHash})
	req := sdk.NewRequest("configure")
	req.Settings = raw
	return req
}

// Capture plugin output while setup owns the terminal, including plugin errors.
func runConfigurationPlugin(ctx context.Context, manager configurationPluginExecutor, pluginName string, req sdk.Request) error {
	var buf configurationOutput
	_, runErr := manager.RunPluginWithOptions(ctx, pluginName, req, sdk.PluginRunOptions{
		IO: sdk.OperationIO{Stdout: &buf, Stderr: &buf},
	})
	output := buf.String()
	if logPath := log.GetLogFile(); logPath != "" && len(output) > 0 {
		file, err := os.OpenFile(logPath, os.O_APPEND|os.O_WRONLY, 0600)
		if err != nil {
			log.Warn("Could not open setup log for plugin output", "error", err)
		} else {
			if _, err := fmt.Fprintf(file, "\n%s %s:\n%s\n", pluginName, req.Command, output); err != nil {
				log.Warn("Could not write setup plugin output", "error", err)
			}
			if err := file.Close(); err != nil {
				log.Warn("Could not close setup plugin log", "error", err)
			}
		}
	}
	if runErr != nil {
		const maxErrorOutput = 4096
		if len(output) > maxErrorOutput {
			output = output[len(output)-maxErrorOutput:]
		}
		return fmt.Errorf("%s %s: %w; %s", pluginName, req.Command, runErr, strings.TrimSpace(output))
	}
	return nil
}
