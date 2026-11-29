package setup

import (
	"fmt"
	"strings"

	"github.com/jameswlane/devex/apps/cli/internal/config"
	"github.com/jameswlane/devex/apps/cli/internal/constants"
	"github.com/jameswlane/devex/apps/cli/internal/log"
	"github.com/jameswlane/devex/apps/cli/internal/platform"
	"github.com/jameswlane/devex/apps/cli/internal/types"
)

// The setup flow's variables for the choices whose catalog entries setup installs.
const (
	languagesVariable = "selected_languages"
	databasesVariable = "selected_databases"
)

// flowChoices are the options of one setup flow question: the labels shown,
// the catalog name each label installs, and the labels selected by default.
type flowChoices struct {
	labels   []string
	names    map[string]string
	defaults map[string]bool
}

// loadDefaultFlow is replaced in tests.
var loadDefaultFlow = config.LoadDefaultSetupConfig

// ValidateSetupFlow reports a setup flow that cannot be loaded, such as an
// invalid user setup.yaml, before setup starts.
func ValidateSetupFlow() error {
	if _, err := loadDefaultFlow(); err != nil {
		return fmt.Errorf("setup flow: %w", err)
	}
	return nil
}

// defaultFlowChoices returns the languages and databases the default setup
// flow (config/setup.yaml) offers. Without a usable flow, languages fall back
// to the configured ones and no databases are offered.
func defaultFlowChoices(settings config.CrossPlatformSettings, detectedPlatform platform.DetectionResult) (languages, databases flowChoices) {
	flow, err := loadDefaultFlow()
	if err != nil {
		log.Warn("Could not load the setup flow; offering the configured languages only", "error", err)
		return flowChoices{labels: getProgrammingLanguageNames(settings)}, flowChoices{}
	}
	executor := NewSetupExecutor(flow, settings, nil, detectedPlatform)
	languages, ok := questionChoices(executor, languagesVariable)
	if !ok {
		languages = flowChoices{labels: getProgrammingLanguageNames(settings)}
	}
	databases, _ = questionChoices(executor, databasesVariable)
	return languages, databases
}

// questionChoices loads the options of the flow question that stores variable.
// A question whose step is hidden on this platform offers nothing; when every
// such question is hidden, there are no choices.
func questionChoices(executor *SetupExecutor, variable string) (flowChoices, bool) {
	hidden := false
	for _, step := range executor.config.Steps {
		if step.Question == nil || step.Question.Variable != variable {
			continue
		}
		if step.ShowIf != nil {
			if shown, err := executor.conditionEval.Evaluate(step.ShowIf); err != nil || !shown {
				hidden = true
				continue
			}
		}
		options, err := executor.LoadOptions(step.Question)
		if err != nil {
			log.Warn("Could not load setup options", "variable", variable, "error", err)
			return flowChoices{}, false
		}
		choices := flowChoices{names: make(map[string]string, len(options)), defaults: make(map[string]bool)}
		for _, option := range options {
			label := strings.TrimSpace(option.Label)
			if label == "" {
				label = strings.TrimSpace(option.Value)
			}
			if label == "" {
				continue
			}
			choices.labels = append(choices.labels, label)
			if value := strings.TrimSpace(option.Value); value != "" {
				choices.names[label] = value
			}
			if option.Default {
				choices.defaults[label] = true
			}
		}
		return choices, true
	}
	return flowChoices{}, hidden
}

// defaultSelection returns the indexes of the labels selected by default.
func (c flowChoices) defaultSelection() map[int]bool {
	selected := make(map[int]bool, len(c.defaults))
	for i, label := range c.labels {
		if c.defaults[label] {
			selected[i] = true
		}
	}
	return selected
}

// catalogName returns the catalog entry a choice installs: the option's value,
// or the label itself.
func catalogName(names map[string]string, label string) string {
	if name, ok := names[label]; ok {
		return name
	}
	return label
}

// languageEntriesFor returns the configured programming languages, followed
// by the catalog's languages that configuration doesn't define (all of them
// before a first run writes the configuration).
func languageEntriesFor(settings config.CrossPlatformSettings) []types.CrossPlatformApp {
	languages := append([]types.CrossPlatformApp(nil), settings.ProgrammingLanguages...)
	configured := make(map[string]bool, len(languages))
	for _, language := range languages {
		configured[dependencyKey(language.Name)] = true
	}
	for _, app := range settings.GetAllApps() {
		if strings.EqualFold(app.Category, constants.CategoryLanguages) && !configured[dependencyKey(app.Name)] {
			configured[dependencyKey(app.Name)] = true
			languages = append(languages, app)
		}
	}
	return languages
}
