package commands

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/spf13/cobra"
	"github.com/spf13/viper"
)

// loadCommandConfig runs initializeConfig. A broken config file stops most
// commands, but not the agent commands that don't need it, which people run to
// diagnose a broken setup, nor the MCP server, which reports the problem to its
// client. Those continue on flags, environment and defaults. A flag or
// environment variable that is itself invalid still fails.
func loadCommandConfig(cmd *cobra.Command) error {
	err := initializeConfig(cmd)
	serving := mcpServeCommand(cmd)
	if !serving && !agentCommandIgnoresConfig(cmd) {
		return err
	}
	if err == nil {
		err = checkInstallConcurrency()
	}
	if err == nil {
		return nil
	}

	// Drop whatever the config file set, then resolve the rest again.
	viper.SetConfigType("yaml")
	if resetErr := viper.ReadConfig(strings.NewReader("")); resetErr != nil {
		return errors.Join(err, resetErr)
	}
	noFile := func(string) error { return nil }
	if retryErr := initializeConfigFrom(cmd, noFile); retryErr != nil {
		return retryErr
	}
	if retryErr := checkInstallConcurrency(); retryErr != nil {
		return retryErr
	}
	if serving {
		cmd.SetContext(WithMCPConfigError(cmd.Context(), err))
	}
	cmd.PrintErrf("Warning: ignoring the broken DevEx configuration: %v\n", err)
	return nil
}

// agentCommandIgnoresConfig reports whether cmd is an agent subcommand that
// runs with a broken config.yaml. The ones that change files are left out,
// because the file they would ignore can say dry-run. Install-skill is the
// exception: people need it to set up an agent that can repair DevEx.
func agentCommandIgnoresConfig(cmd *cobra.Command) bool {
	if cmd.Name() == "list" && isAgentSkillsCommand(cmd) {
		return true
	}
	if cmd.Parent() == nil || cmd.Parent().Name() != "agent" {
		return false
	}
	switch cmd.Name() {
	case "sandbox", "doctor", "login", "install-skill":
		return true
	}
	return false
}

type mcpConfigErrorKey struct{}

// WithMCPConfigError returns a context that tells "devex mcp serve" its
// configuration could not be loaded, so the server starts and reports err
// instead of leaving the client with a dead process.
func WithMCPConfigError(ctx context.Context, err error) context.Context {
	if earlier := mcpConfigError(ctx); earlier != nil {
		err = fmt.Errorf("%w; %w", earlier, err)
	}
	return context.WithValue(ctx, mcpConfigErrorKey{}, err)
}

func mcpConfigError(ctx context.Context) error {
	err, _ := ctx.Value(mcpConfigErrorKey{}).(error)
	return err
}
