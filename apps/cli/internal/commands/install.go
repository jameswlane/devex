package commands

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"reflect"
	"runtime"
	"slices"
	"sort"
	"strings"
	"time"

	devexpaths "github.com/jameswlane/devex/packages/plugin-sdk/paths"

	sdk "github.com/jameswlane/devex/packages/plugin-sdk"
	"github.com/spf13/cobra"
	"github.com/spf13/viper"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/trace"

	"github.com/jameswlane/devex/apps/cli/internal/agentapi"
	"github.com/jameswlane/devex/apps/cli/internal/bootstrap"
	"github.com/jameswlane/devex/apps/cli/internal/channels"
	"github.com/jameswlane/devex/apps/cli/internal/commands/installpreview"
	"github.com/jameswlane/devex/apps/cli/internal/config"
	"github.com/jameswlane/devex/apps/cli/internal/configfiles"
	"github.com/jameswlane/devex/apps/cli/internal/execinputs"
	"github.com/jameswlane/devex/apps/cli/internal/help"
	"github.com/jameswlane/devex/apps/cli/internal/installers"
	"github.com/jameswlane/devex/apps/cli/internal/interaction"
	"github.com/jameswlane/devex/apps/cli/internal/keepawake"
	"github.com/jameswlane/devex/apps/cli/internal/log"
	"github.com/jameswlane/devex/apps/cli/internal/pluginschema"
	"github.com/jameswlane/devex/apps/cli/internal/security"
	"github.com/jameswlane/devex/apps/cli/internal/state"
	"github.com/jameswlane/devex/apps/cli/internal/system"
	"github.com/jameswlane/devex/apps/cli/internal/templateexec"
	"github.com/jameswlane/devex/apps/cli/internal/templates"
	"github.com/jameswlane/devex/apps/cli/internal/tui"
	"github.com/jameswlane/devex/apps/cli/internal/types"
	"github.com/jameswlane/devex/apps/cli/internal/utils"
)

var tracer = otel.Tracer("devex/commands/install")

func NewInstallCmdWithPluginProvider(repo types.Repository, settings config.CrossPlatformSettings, getPluginBootstrap pluginBootstrapProvider) *cobra.Command {
	var (
		templateID     string
		answers        []string
		answerFiles    []string
		nonInteractive bool
		expectPlan     string
		approvalFile   string
	)

	cmd := &cobra.Command{
		Annotations: map[string]string{catalogAnnotation: catalogRequired},
		Use:         "install [apps...]",
		Short:       "Install development applications",
		Long: `Install applications with cross-platform package manager support.

The install command automates the installation of your development environment with:
  • Cross-platform package manager selection (APT, DNF, Pacman, Flatpak, Brew, etc.)
  • Dependency resolution and conflict handling
  • Post-installation configuration and shell startup lines
  • Theme application and desktop environment setup

Installation never changes your login shell. Run 'devex shell <shell>' when you want to change it.
When stdin or stdout is not a terminal, installation prints a one-line notice and uses plain output (same as --non-interactive).

If applications conflict, choose which to keep or switch to a compatible
channel. For a shared destination, Enter keeps the last copy. Confirm to
back up the YAML configuration and save conflict_choices and channels.
Without prompts, unresolved application conflicts stop installation and
shared files use the last copy with a warning. --dry-run saves nothing.

In a terminal, DevEx asks before adding a prerequisite such as Homebrew
or a third-party repository. Decline to skip the apps that need it.
Without prompts, name the prerequisite explicitly or install it first.

On macOS, the progress screen pauses during a Homebrew install so you can
answer an administrator password prompt. Press Ctrl+C to cancel.

Exit code 3 means all attempted installs succeeded and some remain.
Follow the printed commands for apps waiting for Docker on macOS or Windows
or requiring another Windows terminal.

Configuration hierarchy (highest to lowest priority):
  • Command-line flags
  • Environment variables (DEVEX_*)
  • Configuration files ($DEVEX_CONFIG_DIR/config.yaml)
  • Default values

Configuration files are located in $DEVEX_DATA_DIR/config/:
  • applications.yaml - Development tools and applications
  • environment.yaml - Programming languages and fonts
  • desktop.yaml - Themes, extensions, and desktop settings
  • system.yaml - Git configuration and system settings`,
		Example: `  # Install default applications
  devex install

  # Install specific applications
  devex install docker neovim "Visual Studio Code"

  # Install with categories
  devex install --categories "Development Tools,Databases"

  # Install without prompts (also DEVEX_NONINTERACTIVE=1 or CI)
  devex install --non-interactive --config ./server.yaml

  # Install a lifecycle template
  devex install --template databases --answer databases=postgres,redis --non-interactive

  # Dry run to preview changes
  devex install --dry-run

  # Install with verbose output
  devex install --verbose`,
		Args: cobra.ArbitraryArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			ctx := cmd.Context()
			if ctx == nil {
				ctx = context.Background()
			}
			dryRun := viper.GetBool("dry-run")
			// Decide headless mode once before planning or execution so template
			// installs, rollback batches, confirmed plans, and normal installs all
			// run plugins unattended when no interactive terminal is attached.
			headless := interaction.IsInteractiveMode() && !installHasTerminal(cmd)
			if !interaction.IsInteractiveMode() || headless {
				ctx = sdk.WithUnattended(ctx)
			}
			headlessNoticeWritten := false
			announceHeadless := func(out io.Writer) {
				if !headless || dryRun || headlessNoticeWritten {
					return
				}
				headlessNoticeWritten = true
				fmt.Fprintln(out, headlessPlainNotice)
			}
			// Sections plugins own are checked before anything is planned, so
			// a misconfigured provider fails the dry run rather than an
			// install already under way.
			// Inline application definitions from --config are merged after
			// this gate, so the checker travels with the settings and the
			// sections those definitions carry are validated too.
			settings.PluginSchemas = pluginSchemaChecker(settings.HomeDir, getPluginBootstrap)
			if err := config.RequirePluginConfig(ctx, settings.PluginSchemas, settings); err != nil {
				if format, _ := cmd.Flags().GetString("format"); format == "json" {
					return writeAPIJSON(cmd, nil, &agentapi.Error{Category: "invalid_config", Message: err.Error()})
				}
				return err
			}
			channel := strings.TrimSpace(viper.GetString("channel"))
			if cmd.Flags().Changed("channel") {
				flagVal, _ := cmd.Flags().GetString("channel")
				channel = strings.TrimSpace(flagVal)
			}
			format, _ := cmd.Flags().GetString("format")
			if format == "json" && !viper.GetBool("dry-run") {
				return writeAPIJSON(cmd, nil, &agentapi.Error{Category: "invalid_request", Message: "JSON install requires --dry-run"})
			}
			if format == "json" && templateID == "" {
				planReq := agentapi.PlanRequest{
					Names:               args,
					Categories:          viper.GetStringSlice("categories"),
					Channel:             channel,
					Repo:                repo,
					RefuseChannelSwitch: true,
				}
				snapshot, err := resolveInstallExecution(ctx, settings, planReq, currentExecutionPolicy(), currentExecutionTrust())
				planned := make([]plannedInstall, len(snapshot.Plan.Apps))
				for i, app := range snapshot.Plan.Apps {
					planned[i].PlannedApp = app
				}
				if err == nil {
					origins, err := config.LoadAppOrigins(snapshot.Settings)
					if err != nil {
						return writeAPIJSON(cmd, nil, agentapi.APIError(err))
					}
					for i := range planned {
						origin := origins.Of(planned[i].Name)
						planned[i].Origin = &origin
					}
					if err := describePlannedInstalls(ctx, repo, &snapshot, planned, newInstallDescriber(getPluginBootstrap != nil, snapshot.Settings.Plugins)); err != nil {
						return writeAPIJSON(cmd, nil, agentapi.APIError(err))
					}
					snapshot.Plan.Warnings = plannedWarnings(snapshot.Plan.Warnings, planned)
					for _, app := range snapshot.Roots {
						if app.SelectedOption().SystemRequirements.DockerDesktop && !snapshot.Policy.RollbackOnFailure {
							continue
						}
						if previewExistingDocker(ctx, cmd.ErrOrStderr(), repo, app) {
							continue
						}
						if slices.ContainsFunc(planned, func(p plannedInstall) bool { return p.AlreadyInstalled && p.Name == app.Name }) {
							continue
						}
						_ = system.CheckApplicationRequirements(ctx, app.Name, app.SelectedOption().SystemRequirements, func(message string) { fmt.Fprintln(cmd.ErrOrStderr(), message) })
					}
				}
				// The digest lets a caller confirm this plan and install exactly it
				// with --expect-plan. Roots are the applications whose lifecycles
				// run, including the missing catalog dependencies they declare.
				if err := writeAPIJSON(cmd, struct {
					agentapi.Plan
					Apps   []plannedInstall         `json:"apps"`
					Roots  []string                 `json:"roots"`
					Policy agentapi.ExecutionPolicy `json:"policy"`
					Digest string                   `json:"digest"`
					// Machine says which machines/ folder counts.
					Machine config.MachineReport `json:"machine"`
				}{snapshot.Plan, planned, snapshot.RootNames(), snapshot.Policy, snapshot.Digest, settings.MachineReport()}, err); err != nil {
					return err
				}
				return refusedInstalls(planned)
			}
			if format != "table" && format != "json" {
				return fmt.Errorf("unsupported format %q", format)
			}

			// Get configuration from Viper (respects hierarchy)
			verbose := viper.GetBool("verbose")
			categories := viper.GetStringSlice("categories")

			if approvalFile != "" && expectPlan == "" {
				return fmt.Errorf("--approval approves a confirmed plan; use it with --expect-plan <digest>")
			}
			if expectPlan != "" {
				if dryRun {
					return fmt.Errorf("--expect-plan installs a confirmed plan; it cannot be combined with --dry-run")
				}
				if err := validateInstallInputs(args, categories); err != nil {
					return fmt.Errorf("invalid inputs: %w", err)
				}
				// Resolve once, verify, then execute exactly this snapshot: its
				// roots, settings and policy, never a fresh selection.
				snapshot, err := resolveInstallExecution(ctx, settings, agentapi.PlanRequest{
					Names:               args,
					Categories:          categories,
					Channel:             channel,
					Repo:                repo,
					RefuseChannelSwitch: true,
				}, currentExecutionPolicy(), currentExecutionTrust())
				if err != nil {
					return fmt.Errorf("check the confirmed plan: %w", err)
				}
				if snapshot.Digest != expectPlan {
					recordPlanChangedApproval(settings.HomeDir, expectPlan, approvalFile)
					return fmt.Errorf("%s (confirmed %s, now %s); nothing was installed; review the plan again with --dry-run --format json", agentapi.PlanChangedMessage, expectPlan, snapshot.Digest)
				}
				ctx, err = approvePlan(ctx, settings.HomeDir, snapshot, approvalFile)
				if err != nil {
					return err
				}
				noticeOut := cmd.OutOrStdout()
				if snapshot.Policy.RollbackOnFailure {
					noticeOut = cmd.ErrOrStderr()
				}
				announceHeadless(noticeOut)
				return executeSnapshot(ctx, cmd, snapshot, verbose, repo, getPluginBootstrap)
			}

			if !dryRun {
				if err := refuseUnapprovedInstall(ctx, settings.HomeDir); err != nil {
					return err
				}
			}
			if templateID != "" {
				if len(args) > 0 || len(categories) > 0 {
					return fmt.Errorf("--template cannot be combined with app arguments or --categories")
				}
				// Templates install each app's catalog default; they do not
				// apply channel preferences.
				if channel != "" {
					return fmt.Errorf("--template does not support install channels: unset --channel or DEVEX_CHANNEL (%q), or install the apps by name with --channel", channel)
				}
				return executeTemplateInstall(ctx, templateID, templateInstallOptions{
					Out:            cmd.OutOrStdout(),
					Format:         format,
					Answers:        answers,
					AnswerFiles:    answerFiles,
					NonInteractive: nonInteractive || headless,
					HeadlessNotice: headless && !dryRun && format != "json",
					DryRun:         dryRun,
					Repo:           repo,
				}, settings, getPluginBootstrap)
			}

			if viper.GetBool("rollback-on-failure") && !dryRun {
				selection, proceed, err := selectInstallProviders(ctx, cmd, settings, dryRun, getPluginBootstrap, agentapi.PlanRequest{
					Names:               args,
					Categories:          categories,
					Channel:             channel,
					Repo:                repo,
					RefuseChannelSwitch: true,
				})
				if err != nil || !proceed {
					return err
				}
				if len(args)+len(categories) == 0 {
					defer reportDroppedApps(cmd.ErrOrStderr(), repo, selection)
				}
				for _, warning := range selection.Warnings {
					fmt.Fprintln(cmd.OutOrStdout(), warning)
				}
				if len(selection.Apps) == 0 {
					return ctx.Err()
				}
				announceHeadless(cmd.ErrOrStderr())
				fmt.Fprintln(cmd.ErrOrStderr(), rollbackEnabledNotice)
				return runRollbackBatch(ctx, cmd.ErrOrStderr(), selection.Apps, repo, selection.Settings, getPluginBootstrap)
			}
			if dryRun {
				if viper.GetBool("rollback-on-failure") {
					ctx = context.WithValue(ctx, rollbackPreviewKey{}, true)
				}
				return executeInstallWithOutputAndChannel(ctx, args, categories, channel, verbose, true, repo, settings, cmd.OutOrStdout(), getPluginBootstrap)
			}
			return executeInstallWithChannelPolicy(ctx, cmd, args, categories, channel, false, verbose, false, repo, settings, cmd.OutOrStdout(), getPluginBootstrap)
		},
		SilenceUsage: true, // Prevent usage spam on runtime errors
	}

	cmd.Flags().Bool("rollback-on-failure", false, "Roll back reversible steps if installation fails")
	_ = viper.BindPFlag("rollback-on-failure", cmd.Flags().Lookup("rollback-on-failure"))
	cmd.Flags().String("format", "table", "Output format (table, json; JSON requires --dry-run)")
	// Define command-specific flags
	cmd.Flags().String("channel", "", "Install channel to use (for example official, mise, brew); env: DEVEX_CHANNEL; not supported with --template")
	cmd.Flags().StringSlice("categories", nil, "Install apps from specific categories")
	cmd.Flags().StringVar(&templateID, "template", "", "Install a DevEx lifecycle template by ID or path")
	cmd.Flags().StringArrayVar(&answers, "answer", nil, "Template input answer in key=value form")
	cmd.Flags().StringArrayVar(&answerFiles, "answers", nil, "YAML file containing template input answers")
	cmd.Flags().StringVar(&expectPlan, "expect-plan", "", "Install only if the plan digest from 'install --dry-run --format json' still matches")
	cmd.Flags().StringVar(&approvalFile, "approval", "", "Signed plan approval file for --expect-plan, when the organization policy requires one")
	cmd.Flags().BoolVar(&nonInteractive, "non-interactive", false, "Install without the TUI; fail instead of prompting for template inputs")

	cmd.MarkFlagsMutuallyExclusive("template", "expect-plan")
	cmd.MarkFlagsMutuallyExclusive("template", "categories")

	// Bind flags to Viper for hierarchical config
	_ = viper.BindPFlag("channel", cmd.Flags().Lookup("channel"))
	_ = viper.BindPFlag("categories", cmd.Flags().Lookup("categories"))
	_ = viper.BindPFlag("non-interactive", cmd.Flags().Lookup("non-interactive"))

	// Add contextual help integration
	AddContextualHelp(cmd, help.ContextCommand, "install")

	return cmd
}

func executeInstallWithOutputAndChannel(ctx context.Context, apps, categories []string, channel string, verbose, dryRun bool, repo types.Repository, settings config.CrossPlatformSettings, out io.Writer, provider pluginBootstrapProvider) error {
	return executeInstallWithChannelPolicy(ctx, nil, apps, categories, channel, ctx.Value(rollbackPreviewKey{}) != nil, verbose, dryRun, repo, settings, out, provider)
}

// executeInstallWithChannelPolicy selects and installs or previews apps.
func executeInstallWithChannelPolicy(ctx context.Context, cmd *cobra.Command, apps, categories []string, channel string, refuseChannelSwitch, verbose, dryRun bool, repo types.Repository, settings config.CrossPlatformSettings, out io.Writer, provider pluginBootstrapProvider) error {
	_, span := tracer.Start(ctx, "install_command",
		trace.WithAttributes(
			attribute.StringSlice("apps", apps),
			attribute.StringSlice("categories", categories),
			attribute.Bool("verbose", verbose),
			attribute.Bool("dry_run", dryRun),
			attribute.String("platform", runtime.GOOS),
		),
	)
	defer span.End()

	// Note: Context will be properly propagated when TUI and other functions support it

	// Update settings with runtime configuration
	settings.Verbose = verbose

	log.Debug("Starting installation process",
		"verbose", verbose,
		"dry-run", dryRun,
		"apps", apps,
		"categories", categories,
		"channel", channel,
	)

	// Validate inputs
	if err := validateInstallInputs(apps, categories); err != nil {
		span.RecordError(err)
		span.SetStatus(codes.Error, "Input validation failed")
		return fmt.Errorf("invalid inputs: %w", err)
	}

	request := agentapi.PlanRequest{
		Names:               apps,
		Categories:          categories,
		Channel:             channel,
		Repo:                repo,
		RefuseChannelSwitch: refuseChannelSwitch,
	}
	selection, proceed, err := selectInstallProviders(ctx, cmd, settings, dryRun, provider, request)
	if dryRun && err != nil {
		showConflictPreview(ctx, out, settings, request, selection)
	}
	if err != nil || !proceed {
		return err
	}
	if len(apps)+len(categories) == 0 {
		defer reportDroppedApps(out, repo, selection)
	}
	err = executeSelection(ctx, span, cmd, selection, refuseChannelSwitch, dryRun, repo, out, provider, nil)
	if (err == nil || errors.Is(err, tui.ErrPendingInstalls)) && dryRun && asksForProviders(settings) {
		printProviderChoices(out, agentapi.OpenProviderChoices(ctx, selection, request))
		for _, c := range agentapi.DetectConflicts(selection.Apps, repo) {
			fmt.Fprintf(out, "In a terminal, install asks which copy to use for %s.\n", terminalText(c.File))
		}
	}
	return err
}

func reportDroppedApps(out io.Writer, repo types.Repository, selection agentapi.SelectionResult) {
	printLines(out, agentapi.DroppedAppWarnings(repo, selection))
}

// policyApps are installed by a later step of the same run: a dry run checks
// them against the organization policy with the selection, but does not preview them.
func executeSelection(ctx context.Context, span trace.Span, cmd *cobra.Command, selection agentapi.SelectionResult, refuseChannelSwitch, dryRun bool, repo types.Repository, out io.Writer, provider pluginBootstrapProvider, policyApps []types.CrossPlatformApp) error {
	for _, warning := range selection.Warnings {
		fmt.Fprintln(out, warning)
	}
	appsToInstall := selection.Apps
	settings := selection.Settings

	// Handle dry run
	if dryRun {
		checkPolicy := func(switches map[string]bool) error {
			policySelection := selection
			// Only switches in this terminal check policy individually in their preview.
			policySelection.Apps = slices.DeleteFunc(slices.Clone(selection.Apps), func(app types.CrossPlatformApp) bool {
				return !refuseChannelSwitch && switches[app.Name]
			})
			for _, app := range policyApps {
				// The list can define a prerequisite differently, so a matching name is not enough.
				if !slices.ContainsFunc(selection.Apps, func(selected types.CrossPlatformApp) bool { return reflect.DeepEqual(selected, app) }) {
					policySelection.Apps = append(policySelection.Apps, app)
				}
			}
			_, err := agentapi.CheckOrgPolicy(ctx, policySelection)
			return err
		}
		if err := printAppOrigins(out, settings, appsToInstall); err != nil {
			return err
		}
		return previewInstallationWithSettings(ctx, appsToInstall, repo, settings, provider, out, checkPolicy)
	}
	if len(appsToInstall) == 0 && (len(selection.Warnings) > 0 || interaction.IsInteractiveMode()) {
		return nil
	}
	return installSelected(ctx, span, cmd, appsToInstall, repo, settings, out, provider)
}

// printAppOrigins says which configuration tier each application comes from.
func printAppOrigins(out io.Writer, settings config.CrossPlatformSettings, apps []types.CrossPlatformApp) error {
	names := make([]string, 0, len(apps))
	for _, app := range apps {
		names = append(names, app.Name)
	}
	lines, err := config.OriginLines(settings, names)
	printLines(out, lines)
	return err
}

// templateCatalogApps returns the applications that steps take from the
// configuration or the catalog, not those the template defines.
func templateCatalogApps(settings config.CrossPlatformSettings, steps []templates.PlannedStep) []types.CrossPlatformApp {
	var apps []types.CrossPlatformApp
	for _, step := range steps {
		if step.Type != templates.StepTypeApp || step.App == nil || !step.CatalogArgs {
			continue
		}
		if app, err := settings.GetApplicationByName(step.App.Name); err == nil && app != nil {
			apps = append(apps, types.CrossPlatformApp{Name: app.Name})
		}
	}
	return apps
}

// approvePlan verifies a signed approval of the confirmed plan digest when the
// organization policy requires one (or when one is supplied), records the
// decision in the audit log, and marks ctx as running the approved plan.
func approvePlan(ctx context.Context, homeDir string, snapshot agentapi.ExecutionSnapshot, approvalFile string) (context.Context, error) {
	digest := snapshot.Digest
	policy, err := security.LoadOrgPolicy(homeDir)
	if err != nil {
		return ctx, err
	}
	// The approval binds the policy the plan was resolved with.
	planned := ""
	if ref := snapshot.Plan.OrganizationPolicy; ref != nil {
		planned = ref.SHA256
	}
	current := ""
	if policy != nil {
		current = policy.SHA256
	}
	if planned != current {
		recordPlanChangedApproval(homeDir, digest, approvalFile)
		return ctx, fmt.Errorf("%s (the organization policy changed); nothing was installed; review the plan again with --dry-run --format json", agentapi.PlanChangedMessage)
	}
	if approvalFile == "" {
		if !policy.ApprovalRequired() {
			return ctx, nil
		}
		err := policy.CheckApproval(ctx)
		state.RecordApprovalDecision(digest, "", approvalPolicyID(policy), err)
		return ctx, err
	}
	approval, err := security.LoadPlanApproval(approvalFile)
	if err != nil {
		state.RecordApprovalDecision(digest, "", approvalPolicyID(policy), err)
		return ctx, err
	}
	approved, err := policy.VerifyApproval(approval, digest, time.Now())
	state.RecordApprovalDecision(digest, approval.Approver, approvalPolicyID(policy), err)
	if err != nil {
		return ctx, err
	}
	log.Info("Plan approval verified", "digest", digest, "approver", approved.Approver, "expires_at", approved.ExpiresAt)
	return security.WithApprovedPlan(ctx, approved), nil
}

// refuseUnapprovedInstall refuses an unconfirmed install up front when the
// organization policy requires approved plans; the installers enforce it too.
func refuseUnapprovedInstall(ctx context.Context, homeDir string) error {
	policy, err := security.LoadOrgPolicy(homeDir)
	if err != nil || !policy.ApprovalRequired() {
		return err
	}
	err = policy.CheckApproval(ctx)
	state.RecordApprovalDecision("", "", approvalPolicyID(policy), err)
	return err
}

// recordPlanChangedApproval audits a refused approved plan whose plan or
// policy changed after it was confirmed.
func recordPlanChangedApproval(homeDir, digest, approvalFile string) {
	policy, err := security.LoadOrgPolicy(homeDir)
	if err != nil || (approvalFile == "" && !policy.ApprovalRequired()) {
		return
	}
	approver := ""
	if approvalFile != "" {
		if approval, loadErr := security.LoadPlanApproval(approvalFile); loadErr == nil {
			approver = approval.Approver
		}
	}
	state.RecordApprovalDecision(digest, approver, approvalPolicyID(policy), fmt.Errorf("%s; nothing was installed", agentapi.PlanChangedMessage))
}

func approvalPolicyID(policy *security.OrgPolicy) string {
	if policy == nil {
		return ""
	}
	return policy.DisplayName() + "@" + policy.Version
}

const rollbackEnabledNotice = "Rollback enabled: failed batches remove newly installed APT packages and restore backed-up files; hooks and dependencies may require manual recovery."

// currentExecutionPolicy reads the effective install policy that a confirmed
// plan digest binds.
func currentExecutionPolicy() agentapi.ExecutionPolicy {
	return agentapi.ExecutionPolicy{
		RollbackOnFailure:  viper.GetBool("rollback-on-failure"),
		InstallConcurrency: installConcurrency(),
		Offline:            viper.GetBool("offline"),
		NoCache:            viper.GetBool("no-cache"),
		SkipPluginDownload: viper.GetBool("skip-plugin-download"),
	}
}

// executeSnapshot installs a verified snapshot's roots with its settings,
// choosing the execution path from its policy.
func executeSnapshot(ctx context.Context, cmd *cobra.Command, snapshot agentapi.ExecutionSnapshot, verbose bool, repo types.Repository, provider pluginBootstrapProvider) error {
	_, span := tracer.Start(ctx, "install_command",
		trace.WithAttributes(
			attribute.StringSlice("apps", snapshot.RootNames()),
			attribute.String("plan_digest", snapshot.Digest),
			attribute.String("platform", runtime.GOOS),
		),
	)
	defer span.End()
	snapshot.Settings.Verbose = verbose
	out := cmd.OutOrStdout()
	if snapshot.Policy.RollbackOnFailure {
		out = cmd.ErrOrStderr()
	}
	defer printLines(out, snapshot.DroppedApps)
	return executeSnapshotObserved(ctx, cmd.OutOrStdout(), cmd.ErrOrStderr(), snapshot, repo, provider, nil)
}

func executeSnapshotObserved(ctx context.Context, out, errOut io.Writer, snapshot agentapi.ExecutionSnapshot, repo types.Repository, provider pluginBootstrapProvider, observe installObserver) error {
	if err := channels.CheckRefusedChannelSwitches(repo, snapshot.Roots); err != nil {
		return err
	}
	settings := snapshot.Settings
	if err := pinExecution(snapshot); err != nil {
		return err
	}
	for _, warning := range snapshot.Plan.Warnings {
		if strings.HasPrefix(warning, "Skipped ") && !slices.Contains(snapshot.DroppedApps, warning) {
			fmt.Fprintln(out, warning)
		}
	}
	if len(snapshot.Roots) == 0 && (snapshot.Policy.RollbackOnFailure || len(snapshot.Plan.Warnings) > len(snapshot.DroppedApps)) {
		return ctx.Err()
	}
	// Pin the confirmed local files for every step that reads them.
	ctx = execinputs.With(ctx, snapshot.Inputs)
	approved := map[string]agentapi.PlannedApp{}
	for _, app := range snapshot.Plan.Apps {
		if app.AlreadyInstalled || slices.Contains(app.Effects, dockerRepairEffect) {
			approved[app.Name] = app
		}
	}
	ctx = context.WithValue(ctx, confirmedChangesKey{}, approved)
	if snapshot.Policy.RollbackOnFailure {
		fmt.Fprintln(errOut, rollbackEnabledNotice)
		return runObservedRollback(ctx, errOut, snapshot.Roots, repo, settings, provider, observe)
	}
	// A confirmed install always runs the plain lifecycle, never the TUI, and never switches channels.
	return runPlainInstallObserved(ctx, out, snapshot.Roots, repo, settings, provider, observe, false)
}

// currentExecutionTrust reads the effective plugin trust configuration that a
// confirmed plan digest binds.
func currentExecutionTrust() agentapi.ExecutionTrust {
	trust := agentapi.ExecutionTrust{PluginRegistryURL: bootstrap.GetRegistryURL(), PluginPublicKey: viper.GetString("plugin.public-key")}
	if trust.PluginPublicKey != "" {
		trust.PluginPublicKeyDigest = execinputs.Fingerprint(trust.PluginPublicKey)
	}
	return trust
}

// pinExecution makes the rest of the process read the confirmed policy and
// trust values, so later reads of configuration, the environment or
// config.yaml cannot change them. Viper values set here take precedence over
// flags, environment and config files.
func pinExecution(snapshot agentapi.ExecutionSnapshot) error {
	if key := snapshot.Trust.PluginPublicKey; key != "" && execinputs.Fingerprint(key) != snapshot.Trust.PluginPublicKeyDigest {
		return fmt.Errorf("plugin public key %s %w; nothing was installed", key, execinputs.ErrChanged)
	}
	policy := snapshot.Policy
	viper.Set("rollback-on-failure", policy.RollbackOnFailure)
	viper.Set("install-concurrency", policy.InstallConcurrency)
	viper.Set("offline", policy.Offline)
	viper.Set("no-cache", policy.NoCache)
	viper.Set("skip-plugin-download", policy.SkipPluginDownload)
	viper.Set("plugin.public-key", snapshot.Trust.PluginPublicKey)
	// The environment variable takes precedence over config.yaml, which plugin
	// bootstrap would otherwise read again.
	if err := os.Setenv("DEVEX_PLUGIN_REGISTRY_URL", snapshot.Trust.PluginRegistryURL); err != nil {
		return fmt.Errorf("pin the plugin registry: %w", err)
	}
	return nil
}

const headlessPlainNotice = "No interactive terminal detected; using plain output (same as --non-interactive)."

// installSelected installs already selected applications.
func installSelected(ctx context.Context, span trace.Span, cmd *cobra.Command, appsToInstall []types.CrossPlatformApp, repo types.Repository, settings config.CrossPlatformSettings, out io.Writer, provider pluginBootstrapProvider) error {
	if !interaction.IsInteractiveMode() {
		return runPlainInstall(ctx, out, appsToInstall, repo, settings, provider)
	}
	if !installHasTerminal(cmd) {
		fmt.Fprintln(out, headlessPlainNotice)
		return runPlainInstall(sdk.WithUnattended(ctx), out, appsToInstall, repo, settings, provider)
	}

	// This run includes the channel switches in prepare.
	ctx, release := keepawake.NewRun(ctx)
	var initErr error
	initialize := func() error {
		initErr = prepareApplicationInstallers(ctx, provider)
		return initErr
	}

	// Start TUI installation with cross-platform apps
	span.AddEvent("starting_installation", trace.WithAttributes(
		attribute.Int("app_count", len(appsToInstall)),
	))

	// Pass context to tui.StartInstallation for proper cancellation support
	switches := channelSwitchRun{settings: settings}
	defer switches.report(out, repo)
	prepare := func(ready []types.CrossPlatformApp) error {
		return switches.prepareChannelSwitches(ctx, out, ready, repo)
	}
	outcomes := tui.NewOutcomeRecorder()
	err := startInteractiveInstall(tui.WithOutcomeRecorder(ctx, outcomes), appsToInstall, repo, settings, out, initialize, prepare)
	release()
	reportInstalled(out, outcomes)
	if err != nil {
		if initErr != nil || errors.Is(err, tui.ErrPendingInstalls) {
			return err
		}
		span.RecordError(err)
		span.SetStatus(codes.Error, "Installation failed")
		return fmt.Errorf("installation failed: %w", err)
	}

	span.SetStatus(codes.Ok, "Installation completed successfully")
	return nil
}

// reportInstalled repeats the results that disappear with the full-screen view.
func reportInstalled(out io.Writer, outcomes *tui.OutcomeRecorder) {
	for _, result := range outcomes.Results() {
		switch result.Outcome {
		case tui.OutcomeInstalled:
			fmt.Fprintf(out, "installed %s\n", result.Name)
		case tui.OutcomeUpdated:
			fmt.Fprintf(out, "updated %s\n", result.Name)
		case tui.OutcomeSkipped:
			fmt.Fprintf(out, "skipped %s (already installed)\n", result.Name)
		case tui.OutcomeRestartNeeded:
			fmt.Fprintln(out, tui.RestartMessage(result.Name))
		}
	}
}

type templateInstallOptions struct {
	// Out is where the plan and the result go, stdout if nil.
	Out            io.Writer
	Format         string
	Answers        []string
	AnswerFiles    []string
	NonInteractive bool
	HeadlessNotice bool
	DryRun         bool
	Repo           types.Repository
}

type pluginBootstrapExecutor struct {
	bootstrap *bootstrap.PluginBootstrap
}

var templateInstallPluginExecutorResolver = resolveTemplateInstallPluginExecutor

func (e pluginBootstrapExecutor) RunPlugin(ctx context.Context, pluginName string, req sdk.Request, opts templateexec.PluginExecOptions) (sdk.Response, error) {
	if err := ctx.Err(); err != nil {
		return sdk.Response{}, err
	}
	if e.bootstrap == nil {
		return sdk.Response{}, fmt.Errorf("plugin bootstrap is required")
	}
	if opts.MinVersion != "" {
		if _, err := e.bootstrap.EnsurePluginVersionWithContext(ctx, pluginName, opts.MinVersion); err != nil {
			return sdk.Response{}, err
		}
	}
	return e.bootstrap.RunPluginWithOptions(ctx, pluginName, req, sdk.PluginRunOptions{
		IO:  sdk.OperationIO{Stdin: os.Stdin, Stdout: os.Stderr, Stderr: os.Stderr},
		Env: sortedEnvSlice(opts.Env),
		Dir: opts.WorkingDir,
	})
}

func (e pluginBootstrapExecutor) PluginSettings(pluginName string) map[string]any {
	if e.bootstrap == nil {
		return nil
	}
	return e.bootstrap.PluginSettings(pluginName)
}

func (e pluginBootstrapExecutor) Schemas() *pluginschema.Store {
	if e.bootstrap == nil {
		return nil
	}
	return e.bootstrap.Schemas()
}

func (e pluginBootstrapExecutor) InstalledPlugins(ctx context.Context) map[string]sdk.PluginMetadata {
	if e.bootstrap == nil {
		return nil
	}
	return e.bootstrap.InstalledPlugins(ctx)
}

func (e pluginBootstrapExecutor) EnsurePluginWithContext(ctx context.Context, pluginName string) (sdk.PluginMetadata, error) {
	if e.bootstrap == nil {
		return sdk.PluginMetadata{}, fmt.Errorf("plugin bootstrap is required")
	}
	return e.bootstrap.EnsurePluginWithContext(ctx, pluginName)
}

func (e pluginBootstrapExecutor) UpdatePluginForItems(ctx context.Context, pluginName, version string, req sdk.Request) (bool, error) {
	if e.bootstrap == nil {
		return false, fmt.Errorf("plugin bootstrap is required")
	}
	return e.bootstrap.UpdatePluginForItems(ctx, pluginName, version, req)
}

func (e pluginBootstrapExecutor) PreparePlugin(ctx context.Context, pluginName, minVersion string) error {
	if e.bootstrap == nil {
		return fmt.Errorf("plugin bootstrap is required")
	}
	return e.bootstrap.PreparePlugin(ctx, pluginName, minVersion)
}

func sortedEnvSlice(env map[string]string) []string {
	if len(env) == 0 {
		return nil
	}
	keys := make([]string, 0, len(env))
	for k := range env {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	out := make([]string, 0, len(keys))
	for _, k := range keys {
		out = append(out, k+"="+env[k])
	}
	return out
}

func executeTemplateInstall(ctx context.Context, idOrPath string, opts templateInstallOptions, settings config.CrossPlatformSettings, getPluginBootstrap pluginBootstrapProvider) error {
	if opts.Out == nil {
		opts.Out = os.Stdout
	}
	homeDir, err := devexHomeDir()
	if err != nil {
		return fmt.Errorf("failed to determine user home directory: %w", err)
	}

	planner := newTemplatePlanner(templates.NewTemplateManager(homeDir), settings, opts.Repo, getPluginBootstrap) //nolint:contextcheck // DependencyPresent takes no context; its probes have their own timeouts
	spec, plan, err := planner.PlanWithSpec(ctx, idOrPath, templates.PlanOptions{
		Action: templates.LifecycleInstall,
		InputOptions: templates.InputResolverOptions{
			Answers:        opts.Answers,
			AnswerFiles:    opts.AnswerFiles,
			NonInteractive: opts.NonInteractive,
		},
	})
	if err != nil {
		return err
	}
	if err := requireTemplatePrerequisites(os.Stderr, plan.Steps, opts.DryRun); err != nil {
		return err
	}
	if opts.HeadlessNotice {
		fmt.Fprintln(opts.Out, headlessPlainNotice)
	}

	var store state.StateStore
	if !opts.DryRun {
		dbPath, err := state.ConfiguredDBPath()
		if err != nil {
			return err
		}
		boltStore, err := state.OpenBoltStore(dbPath, 0o600)
		if err != nil {
			return err
		}
		defer boltStore.Close()
		store = boltStore
	}

	pluginExecutor, err := templateInstallPluginExecutorResolver(getPluginBootstrap, opts.DryRun)
	if err != nil {
		return err
	}
	execRuntime, err := newTemplateRuntime(store, pluginExecutor, settings)
	if err != nil {
		return err
	}
	result, err := execRuntime.Execute(ctx, *plan, templateexec.ExecuteOptions{Concurrency: installConcurrency(), Source: idOrPath, DryRun: opts.DryRun, RollbackOnFailure: viper.GetBool("rollback-on-failure"), PluginSettings: settings.Plugins})
	reportRollback(os.Stderr, result)
	reportContinuedFailures(os.Stderr, result)
	if err != nil {
		return err
	}
	redactedPlan := templates.RedactPlan(*spec, *plan)
	if result.DryRun {
		if opts.Format != "json" {
			fmt.Fprintf(opts.Out, "Template install plan %s contains %d step(s)\n\n", result.RunID, result.StepsPlanned)
			if err := printAppOrigins(opts.Out, settings, templateCatalogApps(settings, plan.Steps)); err != nil {
				return err
			}
			fmt.Fprintln(opts.Out)
		}
		return displayExecutionPlan(ctx, opts.Out, &redactedPlan, opts.Format, settings.Plugins)
	}
	printSkippedSteps(opts.Out, redactedPlan.SkippedSteps)
	fmt.Fprintf(opts.Out, "Template install run %s completed: %d/%d step(s) executed\n", result.RunID, result.StepsExecuted, result.StepsPlanned)
	return nil
}

func resolveTemplateInstallPluginExecutor(getPluginBootstrap pluginBootstrapProvider, dryRun bool) (templateexec.PluginExecutor, error) {
	if getPluginBootstrap != nil {
		if pluginBootstrap := getPluginBootstrap(); pluginBootstrap != nil {
			return pluginBootstrapExecutor{bootstrap: pluginBootstrap}, nil
		}
	}
	if dryRun {
		return nil, nil
	}
	return nil, fmt.Errorf("plugin runtime is unavailable for template install")
}

func resolveAppsByName(s config.CrossPlatformSettings, names []string) ([]types.CrossPlatformApp, error) {
	return agentapi.ResolveAppsByName(s, names)
}
func normalizeInstallLookup(value string) string { return strings.ToLower(strings.TrimSpace(value)) }

// validateInstallInputs validates the installation inputs
func validateInstallInputs(apps []string, categories []string) error {
	// Apps and categories are mutually exclusive for clarity
	if len(apps) > 0 && len(categories) > 0 {
		return fmt.Errorf("cannot specify both specific apps and categories - choose one approach")
	}
	return nil
}

// rollbackPreviewKey marks the preview of a --rollback-on-failure run, which
// neither skips installed apps other than Docker nor splits them by terminal.
type rollbackPreviewKey struct{}

// plannedInstall is an application in the JSON plan, with what its plugin and
// hooks change. Installed changes are bound to the digest separately from
// plugin descriptions, which can depend on the host.
type plannedInstall struct {
	agentapi.PlannedApp

	// Origin is the configuration tier the definition comes from. It is not in
	// the digest, which covers the definition itself.
	Origin        *config.AppOrigin   `json:"origin,omitempty"`
	Changes       []sdk.PlannedAction `json:"changes,omitempty"`
	Notes         []string            `json:"notes,omitempty"`
	Downloads     []string            `json:"downloads,omitempty"`
	ChecksumFiles []string            `json:"checksum_files,omitempty"`
	Signatures    []string            `json:"signatures,omitempty"`
	Hooks         []tui.HookStep      `json:"hooks,omitempty"`
	// Refused is why installing the application would fail.
	Refused string `json:"refused,omitempty"`
}

// refuse marks an application whose install would fail. hooks are the
// pre-install steps that still run, the only effect it has.
func (p *plannedInstall) refuse(reason string, hooks []tui.HookStep) {
	p.Refused = reason
	p.Hooks = hooks
	p.Effects = []string{}
	if len(hooks) > 0 {
		p.Effects = []string{"pre_install_hooks"}
	}
	p.UnknownEffects = false
}

// refusedInstalls returns the error of a JSON plan with applications that
// would fail. The plan itself names the reasons.
func refusedInstalls(planned []plannedInstall) error {
	var names []string
	for _, app := range planned {
		if app.Refused != "" {
			names = append(names, app.Name)
		}
	}
	return installpreview.Result(names)
}

// describePlannedInstalls adds the changes, hook steps and installed state of
// the applications that a confirmed install of snapshot would run.
func describePlannedInstalls(ctx context.Context, repo types.Repository, snapshot *agentapi.ExecutionSnapshot, planned []plannedInstall, describer *installDescriber) error {
	terminal := tui.TerminalPlan{Ready: snapshot.Roots}
	if !snapshot.Policy.RollbackOnFailure {
		terminal = planTerminalInstalls(ctx, snapshot.Roots, repo, nil, true)
	}
	installed := previewSkippedApps(ctx, repo, terminal.Ready, previewSwitches(repo, terminal.Ready), snapshot.Policy.RollbackOnFailure, true)
	if installed == nil {
		installed = map[string]bool{}
	}
	for _, name := range terminal.Present {
		installed[name] = true
	}
	describer.prepare(ctx, slices.DeleteFunc(slices.Clone(snapshot.Roots), func(app types.CrossPlatformApp) bool { return installed[app.Name] }))
	var hooks tui.HookPreview
	var willInstall []types.CrossPlatformApp
	var refused []string
	dependencies := types.InRunDependencies(snapshot.Roots)
	for _, app := range snapshot.Roots {
		i := slices.IndexFunc(planned, func(p plannedInstall) bool { return p.Name == app.Name })
		if i < 0 {
			continue
		}
		docker := existingDocker(ctx, repo, app)
		if !snapshot.Policy.RollbackOnFailure && (planned[i].AlreadyInstalled || docker != dockerInstalls) {
			installed[app.Name] = true
		}
		if docker == dockerNeedsRepair {
			planned[i].Effects = []string{dockerRepairEffect}
			continue
		}
		if planned[i].AlreadyInstalled || installed[app.Name] || docker == dockerReady {
			planned[i].AlreadyInstalled = true
			planned[i].Effects = []string{}
			planned[i].UnknownEffects = false
			continue
		}
		if dependency := installpreview.FailedDependency(app.Name, dependencies, refused); dependency != "" {
			refused = append(refused, app.Name)
			planned[i].refuse(dependencyRefusal(dependency), nil)
			continue
		}
		if requirements := app.SelectedOption().SystemRequirements; requirements.DockerDesktop {
			// The warnings already have the other checks.
			if err := system.CheckApplicationRequirements(ctx, app.Name, requirements, func(string) {}); err != nil {
				refused = append(refused, app.Name)
				planned[i].refuse(err.Error(), nil)
				continue
			}
		}
		changes, err := describer.describe(ctx, app)
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if reason := refusedReason(err); reason != "" {
			refused = append(refused, app.Name)
			// Only its pre-install hooks run, before the plugin refuses it.
			pre, _, err := new(tui.HookPreview).Steps(ctx, app, snapshot.Settings.Plugins)
			if err != nil {
				return fmt.Errorf("preview %s hooks: %w", app.Name, err)
			}
			planned[i].refuse(reason, pre)
			continue
		}
		steps := &hooks
		if slices.ContainsFunc(terminal.Ready, func(ready types.CrossPlatformApp) bool { return ready.Name == app.Name }) {
			willInstall = append(willInstall, app)
		} else {
			// Another terminal installs it, so this run can still remove its lines.
			steps = &tui.HookPreview{}
		}
		pre, post, hookErr := steps.Steps(ctx, app, snapshot.Settings.Plugins)
		if hookErr != nil {
			return fmt.Errorf("preview %s hooks: %w", app.Name, hookErr)
		}
		planned[i].Hooks = slices.Concat(pre, post)
		if err != nil && app.SelectedOption().IsVisualStudio() {
			// The effects stay unknown, as in the text preview, which shows this reason too.
			snapshot.Plan.Warnings = append(snapshot.Plan.Warnings, fmt.Sprintf("preview %s: %s", app.Name, terminalText(err.Error())))
		}
		planned[i].Notes = changes.notes
		if err == nil {
			planned[i].Changes = changes.actions
			planned[i].Downloads = changes.downloads
			planned[i].ChecksumFiles = changes.checksumFiles
			planned[i].Signatures = changes.signatures
			planned[i].UnknownEffects = false
			planned[i].Privileges = string(sdk.ScopeUser)
			if changes.system {
				planned[i].Privileges = string(sdk.ScopeSystem)
			}
		}
	}
	if !snapshot.Policy.RollbackOnFailure {
		tui.PreviewInstalledChanges(ctx, repo, snapshot.Settings, snapshot.Roots, installed, &hooks)
	}
	byApp, warnings := tui.PreviewOldStartupLines(ctx, repo, snapshot.Settings, willInstall, &hooks, nil)
	for i := range planned {
		if steps := byApp[planned[i].Name]; len(steps) > 0 {
			planned[i].Hooks = append(planned[i].Hooks, steps...)
		}
	}
	snapshot.Plan.Warnings = append(snapshot.Plan.Warnings, warnings...)
	return nil
}

// plannedWarnings limits the unknown effects warning to the apps it is still
// true for, once their plugins were asked.
func plannedWarnings(warnings []string, planned []plannedInstall) []string {
	var unknown []string
	for _, app := range planned {
		if app.UnknownEffects {
			unknown = append(unknown, app.Name)
		}
	}
	updated := []string{}
	for _, warning := range warnings {
		if warning != agentapi.UnknownEffectsWarning {
			updated = append(updated, warning)
		} else if len(unknown) > 0 {
			updated = append(updated, "Plugin effects and required privileges are unknown for "+strings.Join(unknown, ", ")+"; no hooks were executed.")
		}
	}
	return updated
}

func previewSwitches(repo types.Repository, apps []types.CrossPlatformApp) map[string]bool {
	switching := make(map[string]bool)
	for _, app := range apps {
		if _, ok := detectChannelSwitch(repo, app); ok {
			switching[app.Name] = true
		}
	}
	return switching
}

// previewSkippedApps returns the apps that a real run would skip as already
// installed. An app that has to switch channels isn't skipped, and Docker on
// Linux has its own preview.
func previewSkippedApps(ctx context.Context, repo types.Repository, apps []types.CrossPlatformApp, switching map[string]bool, rollback, plain bool) map[string]bool {
	if rollback {
		return nil
	}
	tracked := nativeApplicationInstalled
	if !plain {
		tracked = nil
	}
	return tui.PreviewInstalledApps(ctx, repo, apps, switching, tracked)
}

func previewInstallationWithSettings(ctx context.Context, apps []types.CrossPlatformApp, repo types.Repository, settings config.CrossPlatformSettings, provider pluginBootstrapProvider, out io.Writer, checkPolicy func(map[string]bool) error) (result error) {
	var manager *sdk.ExecutableManager
	var plugins map[string]sdk.PluginMetadata
	if provider != nil {
		if b := provider(); b != nil {
			manager = b.GetManager()
			plugins = manager.ListPluginsWithContext(ctx)
		}
	}

	// Normal install defers bootstrap until after preview; discover existing local
	// metadata directly so dry runs can still display privileges.
	if plugins == nil {
		if home, err := utils.GetHomeDir(); err == nil {
			manager = sdk.NewExecutableManager(devexpaths.ForHome(home).Plugins())
			manager.SetPluginFilter(security.PluginFilter(home))
			plugins = manager.ListPluginsWithContext(ctx)
		}
	}
	plugins = tui.PreviewPlugins(plugins)
	privilegeOf := func(app types.CrossPlatformApp) *sdk.OperationPrivilege {
		opt := app.SelectedOption()
		return tui.InstallPrivilege(opt, plugins[types.InstallPluginName(opt.Provider, opt.InstallCommand())].PluginInfo)
	}
	describer := newInstallDescriber(provider != nil, settings.Plugins)
	rollback := ctx.Value(rollbackPreviewKey{}) != nil
	confirming := ctx.Value(confirmPreviewKey{}) != nil
	plan := tui.RollbackPlan(ctx, apps, true)
	if !rollback {
		plan = planTerminalInstalls(ctx, apps, repo, manager, true)
	}
	switches := previewSwitches(repo, plan.Ready)
	if checkPolicy != nil {
		if err := checkPolicy(switches); err != nil {
			return err
		}
	}
	if rollback {
		if err := checkRollbackTerminals(ctx, apps, repo, manager, true); err != nil {
			if confirming {
				return err
			}
			fmt.Fprintf(out, "Rollback batch would fail: %v\n", err)
			return ctx.Err()
		}
	}
	defer func() { result = plan.Report(out, result) }()
	describer.switching = switches
	dependencies := types.InRunDependencies(apps)
	var refused []string
	refuse := func(app types.CrossPlatformApp, reason string) {
		fmt.Fprintf(out, "%s would fail: %s\n", app.Name, reason)
		refused = append(refused, app.Name)
		if app.SelectedOption().SystemRequirements.DockerDesktop {
			plan.RefuseDesktop()
		}
	}
	installed := previewSkippedApps(ctx, repo, plan.Ready, switches, rollback, !interaction.IsInteractiveMode())
	describer.prepare(ctx, slices.DeleteFunc(slices.Clone(apps), func(app types.CrossPlatformApp) bool {
		opt := app.SelectedOption()
		if opt.IsVisualStudio() {
			return false
		}
		return installed[app.Name] || slices.Contains(plan.Present, app.Name)
	}))
	allApps := apps
	apps = plan.Ready
	if installed == nil {
		installed = map[string]bool{}
	}
	for _, name := range plan.Present {
		installed[name] = true
	}
	if !confirming {
		log.Info("Dry run - showing what would be installed:")
	}

	var hooks tui.HookPreview
	var willInstall []types.CrossPlatformApp
	for _, app := range apps {
		if installed[app.Name] {
			continue
		}
		if dependency := installpreview.FailedDependency(app.Name, dependencies, refused); dependency != "" {
			refuse(app, dependencyRefusal(dependency))
			continue
		}
		if !rollback && installers.IsLinuxDockerOption(app.SelectedOption()) && tui.CanUpdateInstalled(repo, app) {
			switch existingDocker(ctx, repo, app) {
			case dockerNeedsRepair:
				previewExistingDocker(ctx, out, repo, app)
				installed[app.Name] = installers.DockerSetupRefusal(ctx) == nil
				continue
			case dockerReady:
				installed[app.Name] = true
				continue
			}
		}
		if switchPlan, switching := detectChannelSwitch(repo, app); switching {
			if !switchPlan.preview(ctx, out, repo, settings, describer.plugins, &hooks) {
				if ctx.Err() != nil {
					return ctx.Err()
				}
				refused = append(refused, app.Name)
				continue
			}
		}
		// Preview reports failures without executing hooks or installations.
		opt := app.SelectedOption()
		if previewExistingDocker(ctx, out, repo, app) {
			continue
		}
		if reqErr := system.CheckApplicationRequirements(ctx, app.Name, opt.SystemRequirements, func(message string) { fmt.Fprintln(out, message) }); reqErr != nil && opt.SystemRequirements.DockerDesktop {
			fmt.Fprintf(out, "Cannot install %s via %s until the prerequisites above are met.\n", app.Name, opt.Provider)
			plan.RefuseDesktop()
			continue
		}
		changes, describeErr := describer.describe(ctx, app)
		if ctx.Err() != nil {
			return ctx.Err()
		}
		reason := refusedReason(describeErr)
		steps := &hooks
		if reason != "" {
			// Only its pre-install hooks run, before the plugin refuses it.
			steps = new(tui.HookPreview)
		}
		pre, post, err := steps.Steps(ctx, app, settings.Plugins)
		if err != nil {
			return fmt.Errorf("preview %s hooks: %w", app.Name, err)
		}
		if reason != "" {
			post = nil
		}
		if len(pre)+len(post) > 0 {
			user, err := sdk.NewPrivilegeResolver().Plan(sdk.ExecutionRequest{Privilege: sdk.OperationPrivilege{Scope: sdk.ScopeUser}, Name: "install-hooks"})
			if err != nil {
				return fmt.Errorf("preview %s hooks: %w", app.Name, err)
			}
			fmt.Fprintf(out, "  Hooks and configuration copies: scope=user, intended user=%s\n", user.IntendedUser.Username)
		}
		printHookSteps(out, pre)
		if reason != "" {
			printLines(out, changes.sideLines)
			refuse(app, reason)
			continue
		}
		files := configfiles.Apply(ctx, app.Name, opt.ConfigFiles, true, func(message string) { fmt.Fprintln(out, message) })
		if opt.Provider == types.InstallMethodConfig && len(files.Warnings) > 0 {
			fmt.Fprintf(out, "Would fail to configure %s: its configuration files can't be applied\n", app.Name)
			continue
		}
		printHookSteps(out, post)

		pluginName := types.InstallPluginName(opt.Provider, opt.InstallCommand())
		note := undescribedNote(describeErr)
		privilege := privilegeOf(app)
		if privilege == nil {
			// The plugin isn't installed, but the describer may have fetched it.
			privilege = tui.InstallPrivilege(opt, changes.plugin)
		}
		channelDetail := formatDryRunChannelDetail(app)
		switch {
		case opt.Provider == types.InstallMethodConfig:
			fmt.Fprintf(out, "Would configure %s%s (installs no package)\n", app.Name, channelDetail)
		case types.CatalogOS() == "windows" && opt.SystemRequirements.DockerDesktop && opt.Provider != types.InstallMethodVendor:
			// DevEx runs without these rights and Docker's installer asks for them.
			fmt.Fprintf(out, "Would install %s%s (scope: system; Docker's installer asks for administrator rights%s)\n", app.Name, channelDetail, note)
		case privilege == nil && changes.scope != "":
			fmt.Fprintf(out, "Would install %s%s (scope: %s)\n", app.Name, channelDetail, changes.scope)
		case privilege == nil:
			fmt.Fprintf(out, "Would install %s%s (scope: unspecified; legacy or unavailable plugin metadata%s)\n", app.Name, channelDetail, note)
		default:
			plan, err := sdk.NewPrivilegeResolver().Plan(sdk.ExecutionRequest{Privilege: *privilege, Name: pluginName})
			if err != nil {
				return fmt.Errorf("preview %s privilege: %w", app.Name, err)
			}
			fmt.Fprintf(out, "Would install %s%s (scope: %s, intended user: %s, elevation required: %t%s)\n", app.Name, channelDetail, previewScope(app, privilege), plan.IntendedUser.Username, plan.Elevate, note)
		}
		printLines(out, changes.sideLines)
		willInstall = append(willInstall, app)
	}
	// The apps for another terminal come last, as they can need the ones above.
	for _, app := range allApps {
		if !slices.Contains(plan.Other, app.Name) {
			continue
		}
		changes, err := describer.describe(ctx, app)
		if ctx.Err() != nil {
			return ctx.Err()
		}
		reason := refusedReason(err)
		if dependency := installpreview.FailedDependency(app.Name, dependencies, refused); dependency != "" {
			reason = dependencyRefusal(dependency)
		}
		if reason != "" {
			refuse(app, reason)
			plan.Other = slices.DeleteFunc(plan.Other, func(name string) bool { return name == app.Name })
			continue
		}
		privilege := plan.DeferredPrivilege(app.Name, privilegeOf(app))
		if privilege == nil && app.SelectedOption().Provider == types.InstallMethodVendor {
			// This plugin declares no privilege, as each app has its own scope.
			privilege = &sdk.OperationPrivilege{Scope: cmp.Or(changes.scope, sdk.ScopeUser)}
		}
		if privilege == nil {
			continue
		}
		terminal := "a regular terminal"
		if privilege.Scope == sdk.ScopeSystem {
			terminal = "an elevated terminal"
		}
		fmt.Fprintf(out, "Would install %s%s (scope: %s, needs %s%s)\n", app.Name, formatDryRunChannelDetail(app), previewScope(app, privilege), terminal, undescribedNote(err))
		printLines(out, changes.sideLines)
	}
	var changes map[string][]string
	if !rollback {
		changes = tui.PreviewInstalledChanges(ctx, repo, settings, allApps, installed, &hooks)
	}
	for _, app := range tui.InstalledSubset(allApps, installed) {
		fmt.Fprintf(out, "Already installed: %s\n", app.Name)
		if opt := app.SelectedOption(); opt.IsVisualStudio() {
			details, _ := describer.describe(ctx, app) // sideLines hold the reason of a failure
			if ctx.Err() != nil {
				return ctx.Err()
			}
			printLines(out, details.sideLines)
		}
		printLines(out, changes[app.Name])
	}
	_, warnings := tui.PreviewOldStartupLines(ctx, repo, settings, willInstall, &hooks, func(line string) { fmt.Fprintln(out, line) })
	printLines(out, warnings)

	log.Info("Total applications", "count", len(apps))
	log.Info("Use --verbose for detailed installation commands")

	return installpreview.Result(refused)
}

// dependencyRefusal is why an app fails when one it needs does.
func dependencyRefusal(dependency string) string {
	return "dependency " + dependency + " cannot be installed"
}

func printHookSteps(out io.Writer, steps []tui.HookStep) {
	for _, step := range steps {
		printLines(out, step.Lines())
	}
}

func printLines(out io.Writer, lines []string) {
	for _, line := range lines {
		fmt.Fprintln(out, line)
	}
}

// previewScope names the scope an install uses: the one winget is given, or
// else the scope its plugin runs at.
func previewScope(app types.CrossPlatformApp, privilege *sdk.OperationPrivilege) string {
	if scope := tui.WingetScope(app.SelectedOption()); scope != "" {
		return scope
	}
	return string(privilege.Scope)
}

func formatDryRunChannelDetail(app types.CrossPlatformApp) string {
	selected := strings.TrimSpace(app.SelectedChannel())
	if selected == "" {
		return ""
	}
	infos := app.Channels()
	ordered := make([]types.ChannelInfo, 0, len(infos))
	for _, ch := range infos {
		if ch.Default {
			ordered = append(ordered, ch)
		}
	}
	for _, ch := range infos {
		if !ch.Default {
			ordered = append(ordered, ch)
		}
	}
	offered := types.FormatAvailableChannels(ordered)
	if offered != "" && offered != "none" {
		return fmt.Sprintf(" via channel %s (channels: %s)", selected, offered)
	}
	return fmt.Sprintf(" via channel %s", selected)
}

// Bind the installed apps' host-specific changes to the same digest for the
// CLI and MCP. ResolveExecution already fingerprints sources and markers.
func resolveInstallExecution(ctx context.Context, settings config.CrossPlatformSettings, request agentapi.PlanRequest, policy agentapi.ExecutionPolicy, trust agentapi.ExecutionTrust) (snapshot agentapi.ExecutionSnapshot, result error) {
	snapshot, err := agentapi.ResolveExecution(ctx, settings, request, policy, trust)
	if err == nil && policy.RollbackOnFailure {
		if dockerErr := tui.CheckRollbackDocker(ctx, snapshot.Roots, true); dockerErr != nil {
			snapshot.Plan.Warnings = append(snapshot.Plan.Warnings, fmt.Sprintf("Rollback batch would fail: %v", dockerErr))
		}
	}
	if err != nil || policy.RollbackOnFailure || !slices.ContainsFunc(snapshot.Roots, func(app types.CrossPlatformApp) bool {
		opt := app.SelectedOption()
		return tui.CanUpdateInstalled(request.Repo, app) || opt.SystemRequirements.DockerDesktop || (types.CatalogOS() != "linux" && opt.Provider == "docker")
	}) {
		return snapshot, err
	}
	terminal := planTerminalInstalls(ctx, snapshot.Roots, request.Repo, nil, true)
	installed := previewSkippedApps(ctx, request.Repo, terminal.Ready, nil, false, true)
	installed = confirmedInstalledApps(ctx, request.Repo, terminal, installed)
	// Docker can start between the plan and its confirmation, so its state stays
	// out of the digest.
	defer func() {
		if result == nil {
			desktopPlanWarnings(ctx, &snapshot, terminal, installed)
		}
	}()
	apps := tui.InstalledSubset(snapshot.Roots, installed)
	apps = slices.DeleteFunc(apps, func(app types.CrossPlatformApp) bool { return !tui.CanUpdateInstalled(request.Repo, app) })
	if len(apps) == 0 {
		return snapshot, nil
	}
	if err := describeInstalledUpdates(ctx, request.Repo, &snapshot, apps, terminal.Ready, installed); err != nil {
		return snapshot, err
	}
	data, err := json.Marshal(snapshot.Plan.Apps)
	if err != nil {
		return snapshot, err
	}
	snapshot.Digest = execinputs.Digest(append([]byte(snapshot.Digest), data...))
	return snapshot, nil
}

func desktopPlanWarnings(ctx context.Context, snapshot *agentapi.ExecutionSnapshot, terminal tui.TerminalPlan, installed map[string]bool) {
	showReport := len(terminal.Waiting) > 0
	refused := map[string]bool{}
	for _, app := range snapshot.Roots {
		req := app.SelectedOption().SystemRequirements
		showReport = showReport || req.DockerDesktop
		if req.DockerDesktop && !installed[app.Name] {
			if err := system.CheckApplicationRequirements(ctx, app.Name, req, func(message string) {
				snapshot.Plan.Warnings = append(snapshot.Plan.Warnings, message)
			}); err != nil {
				refused[app.Name] = true
				terminal.RefuseDesktop()
			}
		}
	}
	for i := range snapshot.Plan.Apps {
		app := &snapshot.Plan.Apps[i]
		if refused[app.Name] {
			app.Effects = []string{"Nothing: this computer doesn't meet its requirements"}
			app.UnknownEffects = false
		}
		if slices.Contains(terminal.Waiting, app.Name) {
			app.AlreadyInstalled = false
			app.Effects = append([]string{"Waiting for Docker: " + terminal.WaitReason}, app.Effects...)
		}
	}
	if showReport {
		var report strings.Builder
		_ = terminal.Report(&report, nil)
		if report.Len() > 0 {
			snapshot.Plan.Warnings = append(snapshot.Plan.Warnings, strings.Split(strings.TrimSpace(report.String()), "\n")...)
		}
	}
}

func confirmedInstalledApps(ctx context.Context, repo types.Repository, terminal tui.TerminalPlan, present map[string]bool) map[string]bool {
	installed := map[string]bool{}
	for _, name := range terminal.Present {
		installed[name] = true
	}
	for _, app := range terminal.Ready {
		if present[app.Name] || existingDocker(ctx, repo, app) != dockerInstalls {
			installed[app.Name] = true
		}
	}
	return installed
}

func describeInstalledUpdates(ctx context.Context, repo types.Repository, snapshot *agentapi.ExecutionSnapshot, apps, ready []types.CrossPlatformApp, installed map[string]bool) error {
	var hooks tui.HookPreview
	for _, app := range ready {
		if !installed[app.Name] {
			if _, _, err := hooks.Steps(ctx, app, snapshot.Settings.Plugins); err != nil {
				return err
			}
		}
	}
	updates := tui.UpdateInstalled(execinputs.With(ctx, snapshot.Inputs), repo, snapshot.Settings, apps, &hooks)
	for index, u := range updates {
		if u.Err != nil {
			return fmt.Errorf("preview %s: %w", u.Name, u.Err)
		}
		i := slices.IndexFunc(snapshot.Plan.Apps, func(app agentapi.PlannedApp) bool { return app.Name == u.Name })
		if i < 0 {
			return fmt.Errorf("missing %s from confirmed plan", u.Name)
		}
		app := &snapshot.Plan.Apps[i]
		app.InstalledChanges = u.Lines
		if existingDocker(ctx, repo, apps[index]) == dockerNeedsRepair {
			app.Effects = []string{dockerRepairEffect}
			continue
		}
		app.AlreadyInstalled = true
		app.UnknownEffects = false
		app.Effects = []string{}
		app.Privileges = string(sdk.ScopeUser)
	}
	return nil
}

const dockerRepairEffect = "docker_daemon_setup"

type confirmedChangesKey struct{}

func confirmedUpdates(ctx context.Context) map[string]agentapi.PlannedApp {
	changes, _ := ctx.Value(confirmedChangesKey{}).(map[string]agentapi.PlannedApp)
	return changes
}

func applyPlainUpdates(ctx context.Context, repo types.Repository, settings config.CrossPlatformSettings, apps []types.CrossPlatformApp) []tui.InstalledUpdate {
	if confirmed := confirmedUpdates(ctx); confirmed != nil && ctx.Err() == nil {
		preview := tui.UpdateInstalled(ctx, repo, settings, apps, &tui.HookPreview{})
		if !matchesConfirmedUpdates(confirmed, preview) {
			return changedInstallPlan(preview)
		}
	}
	return tui.UpdateInstalled(ctx, repo, settings, apps, nil)
}

func matchesConfirmedUpdates(confirmed map[string]agentapi.PlannedApp, preview []tui.InstalledUpdate) bool {
	if confirmed == nil {
		return true
	}
	for _, u := range preview {
		approved, known := confirmed[u.Name]
		if u.Err != nil || !slices.Equal(approved.InstalledChanges, u.Lines) || (!known && u.Updated) {
			return false
		}
	}
	return true
}

func changedInstallPlan(preview []tui.InstalledUpdate) []tui.InstalledUpdate {
	for i := range preview {
		preview[i].Err = errors.Join(errors.New(agentapi.PlanChangedMessage), preview[i].Err)
	}
	return preview
}
