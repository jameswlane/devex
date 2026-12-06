package setup

import (
	"bytes"
	"context"
	"fmt"
	"strings"

	sdk "github.com/jameswlane/devex/packages/plugin-sdk"
)

// shellSetupRequest builds the v2 request for tool-shell setup.
// selected_shell limits configuration to that shell and does not switch
// the user's login shell.
func shellSetupRequest(shell string) (sdk.Request, error) {
	switch shell {
	case "bash", "zsh", "fish":
	default:
		return sdk.Request{}, fmt.Errorf("unsupported shell %q; select bash, zsh, or fish", shell)
	}
	settings, err := sdk.MarshalSettings(map[string]any{"selected_shell": shell})
	if err != nil {
		return sdk.Request{}, fmt.Errorf("encode shell setup settings: %w", err)
	}
	req := sdk.NewRequest("setup")
	req.Settings = settings
	return req, nil
}

func runShellSetup(ctx context.Context, executor configurationPluginExecutor, shell string) error {
	req, err := shellSetupRequest(shell)
	if err != nil {
		return err
	}
	var stdout, stderr bytes.Buffer
	resp, runErr := executor.RunPluginWithOptions(ctx, "tool-shell", req, sdk.PluginRunOptions{
		IO: sdk.OperationIO{Stdout: &stdout, Stderr: &stderr},
	})
	if ctx.Err() != nil {
		return ctx.Err()
	}
	if resErr := resp.Err(); resErr != nil {
		return fmt.Errorf("tool-shell setup failed: %w", resErr)
	}
	if runErr != nil {
		return fmt.Errorf("tool-shell setup failed: %w; %s", runErr, strings.TrimSpace(stderr.String()))
	}
	return nil
}

func (m *SetupModel) recordShellConfigurationFailure(shell string, err error) {
	m.installation.addError(fmt.Sprintf("Shell configuration failed: %v\n  Recover: devex plugin run tool-shell setup --selected-shell=%s", err, singleQuote(shell)))
}

// singleQuote quotes s for a POSIX shell so it cannot break out of the quotes.
func singleQuote(s string) string {
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}
