package channels

import (
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/spf13/viper"

	"github.com/jameswlane/devex/apps/cli/internal/configfiles"
)

const ConflictKey = "conflict_choices"

type ConflictChoice struct {
	Keep     string `yaml:"keep" json:"keep"`
	LeaveOut string `yaml:"leave_out,omitempty" json:"leave_out,omitempty"`
	File     string `yaml:"file,omitempty" json:"file,omitempty"`
}

func (c ConflictChoice) SameDecision(other ConflictChoice) bool {
	if c.File != "" || other.File != "" {
		return c.File != "" && other.File != "" && configfiles.FileKey(c.File) == configfiles.FileKey(other.File)
	}
	return strings.EqualFold(c.Keep, other.Keep) && strings.EqualFold(c.LeaveOut, other.LeaveOut) ||
		strings.EqualFold(c.Keep, other.LeaveOut) && strings.EqualFold(c.LeaveOut, other.Keep)
}

func ConflictChoices(v *viper.Viper) ([]ConflictChoice, error) {
	if !v.IsSet(ConflictKey) && !slices.Contains(v.AllKeys(), ConflictKey) {
		return nil, nil
	}
	entries, ok := v.Get(ConflictKey).([]any)
	if !ok {
		return nil, errors.New("conflict_choices must be a list of {keep, leave_out} or {file, keep} entries")
	}
	choices := make([]ConflictChoice, 0, len(entries))
	for i, entry := range entries {
		fields, _ := entry.(map[string]any)
		var c ConflictChoice
		c.Keep, _ = fields["keep"].(string)
		c.LeaveOut, _ = fields["leave_out"].(string)
		c.File, _ = fields["file"].(string)
		c.Keep, c.LeaveOut = strings.TrimSpace(c.Keep), strings.TrimSpace(c.LeaveOut)
		if len(fields) != 2 || c.Keep == "" || (c.LeaveOut == "") == (strings.TrimSpace(c.File) == "") || strings.EqualFold(c.Keep, c.LeaveOut) {
			return nil, fmt.Errorf("conflict_choices[%d]: use {keep: app, leave_out: other-app} or {file: path, keep: app} with non-empty strings and distinct apps", i)
		}
		if slices.ContainsFunc(choices, c.SameDecision) {
			return nil, fmt.Errorf("conflict_choices[%d]: duplicate decision", i)
		}
		choices = append(choices, c)
	}
	return choices, nil
}
