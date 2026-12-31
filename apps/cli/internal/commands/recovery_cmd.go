package commands

import (
	"errors"
	"fmt"
	"strings"
	"time"

	devexpaths "github.com/jameswlane/devex/packages/plugin-sdk/paths"

	"github.com/jameswlane/devex/apps/cli/internal/config"
	"github.com/jameswlane/devex/apps/cli/internal/help"
	"github.com/jameswlane/devex/apps/cli/internal/recovery"
	"github.com/jameswlane/devex/apps/cli/internal/types"
	"github.com/spf13/cobra"
)

// NewRecoveryCmd creates a new recovery command for error recovery assistance
func NewRecoveryCmd(repo types.Repository, settings config.CrossPlatformSettings) *cobra.Command {
	cmd := &cobra.Command{
		Use:   "recover",
		Short: "Guided recovery from failed operations",
		Args:  cobra.NoArgs,
		Long: `The recover command suggests ways to recover from a failed operation.

It looks at an error message, or at the last failed run in the run history
('devex runs list'), and can run the options that are automated, such as
restoring a backup or resetting the configuration. For the others it prints the
steps to follow.

Examples:
  devex recover --error "failed to install docker" --operation "install"
  devex recover --analyze-last      # Analyze the last failed install or template run
  devex recover --list-options      # Show available recovery strategies`,
		RunE: func(cmd *cobra.Command, args []string) error {
			errorMsg, _ := cmd.Flags().GetString("error")
			operation, _ := cmd.Flags().GetString("operation")
			analyzeLast, _ := cmd.Flags().GetBool("analyze-last")
			listOptions, _ := cmd.Flags().GetBool("list-options")
			execute, _ := cmd.Flags().GetString("execute")
			format, _ := cmd.Flags().GetString("format")
			dryRun, _ := cmd.Flags().GetBool("dry-run")

			baseDir := devexpaths.ForHome(settings.HomeDir).Config
			recoveryManager := recovery.NewRecoveryManager(baseDir)

			if listOptions {
				return showRecoveryCapabilities()
			}

			if !analyzeLast && execute == "" && errorMsg == "" && operation == "" {
				return cmd.Help()
			}

			ctx := recovery.RecoveryContext{Operation: operation, Error: errorMsg, Timestamp: time.Now()}
			if analyzeLast {
				last, err := recovery.LastFailedRun(cmd.Context())
				if err != nil {
					return fmt.Errorf("failed to find the last failed run: %w", err)
				}
				if last == nil {
					return reportNoFailedRun(format, execute)
				}
				ctx = *last
			}

			if execute != "" {
				return executeRecoveryOption(recoveryManager, execute, ctx, dryRun)
			}

			return analyzeRecoveryContext(recoveryManager, ctx, format)
		},
	}

	// Add flags
	cmd.Flags().String("error", "", "Error message to analyze")
	cmd.Flags().String("operation", "", "Operation that failed (install, config, init, etc.)")
	cmd.Flags().Bool("analyze-last", false, "Analyze the last failed install or template run")
	cmd.Flags().Bool("list-options", false, "List all available recovery strategies")
	cmd.Flags().String("execute", "", "Execute specific recovery option by ID")
	cmd.Flags().StringP("format", "f", "table", "Output format (table, json, yaml)")
	cmd.Flags().Bool("dry-run", false, "Show what would be done without executing")

	cmd.MarkFlagsMutuallyExclusive("analyze-last", "error")
	cmd.MarkFlagsMutuallyExclusive("analyze-last", "operation")

	// Add contextual help
	AddContextualHelp(cmd, help.ContextTroubleshooting, "recovery")

	return cmd
}

// showRecoveryCapabilities lists every recovery option and when it is offered
func showRecoveryCapabilities() error {
	fmt.Println("🔧 DevEx Recovery Options")
	fmt.Println("🤖 --execute runs it, 👤 --execute prints steps for you to follow")
	fmt.Println()

	for _, strategy := range recovery.Strategies() {
		fmt.Printf("%s %s: %s\n", automationIcon(strategy.Automated), strategy.ID, strategy.Title)
		fmt.Printf("   Offered when: %s\n", strategy.OfferedWhen)
	}

	fmt.Println("\n💡 Use 'devex recover --error \"<message>\" --operation <command>' to see which ones apply")
	return nil
}

// reportNoFailedRun answers --analyze-last when no failed run is recorded.
func reportNoFailedRun(format, execute string) error {
	const message = "no failed install or template run is recorded"
	switch {
	case execute != "":
		return errors.New(message)
	case format == "json" || format == "yaml":
		return outputRecovery(recovery.RecoveryContext{}, nil, format)
	}
	fmt.Println("No failed install or template run is recorded.")
	fmt.Println("💡 To analyze another error, use 'devex recover --error \"<message>\" --operation <command>'")
	return nil
}

// automationIcon tells options DevEx runs from those the user follows.
func automationIcon(automated bool) string {
	if automated {
		return "🤖"
	}
	return "👤"
}

// analyzeRecoveryContext analyzes a recovery context and displays options
func analyzeRecoveryContext(recoveryManager *recovery.RecoveryManager, ctx recovery.RecoveryContext, format string) error {
	options, err := recoveryManager.AnalyzeError(ctx)
	if err != nil {
		return fmt.Errorf("failed to analyze error: %w", err)
	}

	if len(options) == 0 {
		fmt.Println("🤔 No automated recovery options available for this error")
		fmt.Println("💡 Try 'devex help' for manual troubleshooting guidance")
		return nil
	}

	switch format {
	case "json", "yaml":
		return outputRecovery(ctx, options, format)
	default:
		return displayRecoveryOptions(ctx, options)
	}
}

// displayRecoveryOptions displays recovery options in a user-friendly format
func displayRecoveryOptions(ctx recovery.RecoveryContext, options []recovery.RecoveryOption) error {
	fmt.Printf("🔍 Error Analysis\n")
	if ctx.RunID != "" {
		fmt.Printf("Run: %s\n", ctx.RunID)
		fmt.Printf("Target: %s\n", ctx.Target)
	}
	fmt.Printf("Operation: %s\n", ctx.Operation)
	fmt.Printf("Error: %s\n", ctx.Error)
	fmt.Printf("Time: %s\n\n", ctx.Timestamp.Format(time.RFC3339))

	fmt.Printf("🛠️  Suggested Recovery Options (%d available)\n\n", len(options))

	for i, option := range options {
		priorityIcon := getPriorityIcon(option.Priority)
		fmt.Printf("%s %s %s %s\n", priorityIcon, automationIcon(option.Automated), option.ID, option.Title)
		fmt.Printf("   %s\n", option.Description)

		if len(option.Risks) > 0 {
			fmt.Printf("   ⚠️  Risks: %s\n", strings.Join(option.Risks, ", "))
		}

		if len(option.Steps) > 0 {
			fmt.Printf("   📝 Steps: %d\n", len(option.Steps))
		}

		if i < len(options)-1 {
			fmt.Println()
		}
	}

	// The options depend on the error, so --execute needs the same flags again.
	fmt.Printf("\n💡 To use an option, run this command again with --execute <option-id>\n")

	return nil
}

// getPriorityIcon returns an icon for the recovery priority
func getPriorityIcon(priority recovery.RecoveryPriority) string {
	switch priority {
	case recovery.PriorityCritical:
		return "🚨"
	case recovery.PriorityRecommended:
		return "✅"
	case recovery.PriorityOptional:
		return "💡"
	case recovery.PriorityLastResort:
		return "🔧"
	default:
		return "❓"
	}
}

// executeRecoveryOption executes a specific recovery option
func executeRecoveryOption(recoveryManager *recovery.RecoveryManager, optionID string, ctx recovery.RecoveryContext, dryRun bool) error {
	options, err := recoveryManager.AnalyzeError(ctx)
	if err != nil {
		return fmt.Errorf("failed to analyze error: %w", err)
	}

	var selectedOption *recovery.RecoveryOption
	for _, option := range options {
		if option.ID == optionID {
			selectedOption = &option
			break
		}
	}

	if selectedOption == nil {
		return fmt.Errorf("recovery option '%s' not found", optionID)
	}

	// DevEx can't run a manual option, so it must not report it as completed.
	if !selectedOption.Automated {
		fmt.Printf("👤 %s: DevEx can't do this for you. Follow these steps:\n", selectedOption.Title)
		for i, step := range selectedOption.Steps {
			fmt.Printf("%d. %s: %s\n", i+1, step.Title, step.Description)
		}
		return nil
	}

	if dryRun {
		fmt.Printf("Would execute recovery option: %s\n", selectedOption.Title)
		if len(selectedOption.Risks) > 0 {
			fmt.Printf("⚠️  Risks: %s\n", strings.Join(selectedOption.Risks, ", "))
		}
		for _, step := range selectedOption.Steps {
			fmt.Printf("  - %s: %s\n", step.Title, step.Description)
		}
		return nil
	}

	fmt.Printf("🚀 Executing recovery option: %s\n", selectedOption.Title)
	fmt.Printf("📝 %s\n", selectedOption.Description)
	if len(selectedOption.Risks) > 0 {
		fmt.Printf("⚠️  Risks: %s\n", strings.Join(selectedOption.Risks, ", "))
	}
	fmt.Println()

	result, runErr := recoveryManager.ExecuteRecovery(*selectedOption, ctx)
	if err := recoveryManager.SaveRecoveryLog(ctx, options, result); err != nil {
		fmt.Printf("⚠️  Warning: failed to save recovery log: %s\n", err)
	}
	if message, ok := result.Metadata["undo_message"].(string); ok {
		fmt.Println(message)
	}
	if warnings, ok := result.Metadata["undo_warnings"].([]string); ok {
		for _, warning := range warnings {
			fmt.Printf("⚠️  Warning: %s\n", warning)
		}
	}
	if runErr != nil {
		fmt.Printf("❌ Recovery failed: %s\n", runErr)
		return runErr
	}

	fmt.Printf("✅ Recovery completed successfully in %s\n", result.Duration)
	if len(result.StepsRun) > 0 {
		fmt.Printf("📊 Steps executed: %d\n", len(result.StepsRun))
	}
	if selectedOption.Type == recovery.RecoveryTypeCacheCleanup {
		noteSystemArtifacts("cleared", "clear", "clear")
	}
	return nil
}

// outputRecovery prints the analyzed failure and its recovery options as JSON or YAML
func outputRecovery(ctx recovery.RecoveryContext, options []recovery.RecoveryOption, format string) error {
	if options == nil {
		options = []recovery.RecoveryOption{}
	}
	payload := map[string]any{
		"recovery_options": options,
		"count":            len(options),
		"timestamp":        time.Now(),
		"operation":        ctx.Operation,
		"error":            ctx.Error,
	}
	if ctx.RunID != "" {
		payload["run_id"] = ctx.RunID
		payload["target"] = ctx.Target
		payload["failed_at"] = ctx.Timestamp
	}
	if format == "yaml" {
		return printYAML(payload)
	}
	return printJSON(payload)
}
