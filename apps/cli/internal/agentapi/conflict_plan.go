package agentapi

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"reflect"
	"slices"

	"github.com/spf13/viper"

	"github.com/jameswlane/devex/apps/cli/internal/channels"
	"github.com/jameswlane/devex/apps/cli/internal/config"
	"github.com/jameswlane/devex/apps/cli/internal/types"
)

func (r PlanRequest) choices() ([]channels.ConflictChoice, error) {
	if r.Candidate != nil {
		return r.Candidate.Conflicts, nil
	}
	saved, err := channels.ConflictChoices(viper.GetViper())
	return slices.Concat(saved, r.Choices), ConfigError(err)
}

func selectResolved(ctx context.Context, s config.CrossPlatformSettings, r PlanRequest) (SelectionResult, error) {
	choices, err := r.choices()
	if err != nil {
		return SelectionResult{}, err
	}
	plan, err := selectExpanded(ctx, s, r, nil)
	if err != nil {
		return plan, err
	}
	apps, notes, err := ResolveSelection(plan.Apps, choices, plan.Settings.GetAllApps(), r.Repo, func(omit map[string]bool) ([]types.CrossPlatformApp, error) {
		var e error
		plan, e = selectExpanded(ctx, s, r, omit)
		return plan.Apps, e
	})
	if err != nil {
		return plan, err
	}
	plan.Apps = apps
	plan.Warnings = uniqueWarnings(plan.Warnings, notes, SharedDestinationWarnings(plan.Apps, r.Repo))
	if r.RefuseChannelSwitch && r.Repo != nil {
		if err := channels.CheckRefusedChannelSwitches(r.Repo, plan.Apps); err != nil {
			return SelectionResult{Settings: plan.Settings}, &Error{Category: "invalid_request", Message: err.Error(), cause: err}
		}
	}
	return plan, nil
}

// PendingSelection leaves choices open for a prompt. Noninteractive callers
// must use SelectApplicationsWithWarnings, which enforces the default policy.
func PendingSelection(ctx context.Context, s config.CrossPlatformSettings, r PlanRequest) (SelectionResult, []Conflict, error) {
	if r.FreshSystem {
		r.Repo = nil
		r.RecordedChannel = nil
	}
	plan, err := selectResolved(ctx, s, r)
	if err != nil {
		return plan, nil, err
	}
	return plan, DetectConflicts(plan.Apps, r.Repo), nil
}

func (r PlanRequest) Options(ctx context.Context, s config.CrossPlatformSettings, plan SelectionResult, c Conflict) Conflict {
	return c.WithOptions(plan.Apps, func(a Resolution) ([]types.CrossPlatformApp, error) {
		next, err := selectResolved(ctx, s, r.WithResolution(a))
		return next.Apps, err
	})
}

func SelectApplicationsWithWarnings(ctx context.Context, s config.CrossPlatformSettings, r PlanRequest) (SelectionResult, error) {
	plan, conflicts, err := PendingSelection(ctx, s, r)
	if err != nil {
		return plan, err
	}
	for _, c := range conflicts {
		if c.File == "" {
			return plan, r.Options(ctx, s, plan, c).Refusal(s.HomeDir)
		}
		plan.Warnings = append(plan.Warnings, c.Warning())
	}
	if need := plan.Homebrew; len(need.Apps) > 0 {
		if !need.Planned {
			return plan, &Error{Category: "invalid_request", Message: need.Refusal().Error()}
		}
		plan.Warnings = append(plan.Warnings, need.Warning())
	}
	return plan, ctx.Err()
}

// ValidateChoiceSettings also checks inline applications in the active file.
// Setup may not have resolved the list before the wizard starts.
func ValidateChoiceSettings(ctx context.Context, settings config.CrossPlatformSettings) error {
	if _, _, present, err := ConfiguredApplications(ctx, settings); present || err != nil {
		return err
	}
	return config.RequireValidUserConfig(ctx, settings)
}

// CheckChoiceSave catches an unusable file before a question. Saving checks
// the edited document again under the configuration lock.
func CheckChoiceSave(ctx context.Context, settings config.CrossPlatformSettings) error {
	path, _ := channels.ChoicesPath(settings.HomeDir)
	if err := channels.CheckChoicesFile(settings.HomeDir, path); err != nil {
		return fmt.Errorf("cannot save choices to %s: %w", path, err)
	}
	if err := ValidateChoiceSettings(ctx, settings); err != nil {
		return fmt.Errorf("cannot save choices to %s: %w", path, err)
	}
	return nil
}

// ValidateCandidate replays the original request without any prompt overrides.
// An equal plan also has the same conflicts, so they need no second check.
func ValidateCandidate(ctx context.Context, plan SelectionResult, r PlanRequest, candidate channels.Candidate) error {
	r.Candidate = &candidate
	r.AppChannels = nil
	// "Don't install" is an answer for this run only, so the file doesn't have it.
	r.Backends = maps.Clone(r.Backends)
	maps.DeleteFunc(r.Backends, func(_, backend string) bool { return backend != types.BackendNone })
	r.Choices = nil
	if err := config.RequireValidUserConfig(ctx, plan.Settings); err != nil {
		return err
	}
	next, err := selectResolved(ctx, plan.Settings, r)
	if err != nil {
		return err
	}
	if !reflect.DeepEqual(plan.Apps, next.Apps) {
		return errors.New("saved choices would change the confirmed plan")
	}
	return nil
}
