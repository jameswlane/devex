package sdk

import (
	"context"
	"fmt"
)

// SettingsBatch tracks an operation's independent, best-effort settings writes.
// A failed write is warned about and the remaining writes still run. The
// operation fails only when it was cancelled or when every attempted write
// failed, because then nothing was configured.
type SettingsBatch struct {
	Applied int
	Failed  int
	First   error // the first failure
}

// SettingWrite is one write of a SettingsBatch.
type SettingWrite struct {
	Name   string // names the setting in messages
	Value  string // added to the success message, unless empty
	Change Change
	Write  func(ctx context.Context) error
}

// Apply runs the writes in order, reports each one on stdout and returns the
// changes of those that worked. It starts no write after ctx is cancelled.
func (b *SettingsBatch) Apply(ctx context.Context, writes []SettingWrite) []Change {
	var changes []Change
	for _, setting := range writes {
		if ctx.Err() != nil {
			break
		}
		if err := b.Record(setting.Write(ctx)); err != nil {
			fmt.Printf("Warning: Failed to set %s: %v\n", setting.Name, err)
			continue
		}
		if setting.Value == "" {
			fmt.Printf("✓ Set %s\n", setting.Name)
		} else {
			fmt.Printf("✓ Set %s to %s\n", setting.Name, setting.Value)
		}
		changes = append(changes, setting.Change)
	}
	return changes
}

// Record counts one write's result and returns it unchanged.
func (b *SettingsBatch) Record(err error) error {
	if err == nil {
		b.Applied++
		return nil
	}
	b.Failed++
	if b.First == nil {
		b.First = err
	}
	return err
}

// Err reports a cancelled operation or a complete failure; any other partial
// success returns nil. A complete failure wraps the first native failure, so
// its exit status is preserved.
func (b *SettingsBatch) Err(ctx context.Context, operation string) error {
	if err := ctx.Err(); err != nil {
		return fmt.Errorf("%s stopped after %d settings: %w", operation, b.Applied, err)
	}
	if b.Applied > 0 || b.Failed == 0 {
		return nil
	}
	return fmt.Errorf("%s applied no settings: all %d writes failed: %w", operation, b.Failed, b.First)
}

// GSetting is a key of a GSettings schema and the value to give it.
type GSetting struct {
	Schema string
	Key    string
	Value  string
}

// GSettingWrites returns the writes that give settings their values through set.
// A plugin can keep its table in a type of its own with the fields of GSetting.
func GSettingWrites[S ~struct{ Schema, Key, Value string }](settings []S, set func(ctx context.Context, schema, key, value string) error) []SettingWrite {
	writes := make([]SettingWrite, 0, len(settings))
	for _, entry := range settings {
		setting := GSetting(entry)
		name := setting.Schema + "." + setting.Key
		writes = append(writes, SettingWrite{
			Name:   name,
			Value:  setting.Value,
			Change: Change{Kind: "gsetting", Action: "set", Name: name, Detail: map[string]any{"value": setting.Value}},
			Write: func(ctx context.Context) error {
				return set(ctx, setting.Schema, setting.Key, setting.Value)
			},
		})
	}
	return writes
}

// ApplySettings runs writes as one batch and returns the changes, or the error
// of a cancelled operation or a complete failure.
func ApplySettings(ctx context.Context, operation string, writes []SettingWrite) ([]Change, error) {
	var batch SettingsBatch
	changes := batch.Apply(ctx, writes)
	if err := batch.Err(ctx, operation); err != nil {
		return nil, err
	}
	return changes, nil
}

// ThemeApplied reports the theme that an operation stored under name, and
// returns its result. The writes after the first are best-effort, so a
// cancellation would otherwise pass for success: it returns that error instead.
func ThemeApplied(ctx context.Context, theme, kind, name string) ([]Result, error) {
	if err := ctx.Err(); err != nil {
		return nil, fmt.Errorf("theme was only partly applied: %w", err)
	}
	fmt.Printf("✓ Theme '%s' applied successfully!\n", theme)
	return settingResult(theme, kind, name, "theme"), nil
}

// WallpaperSet is ThemeApplied for the wallpaper at path.
func WallpaperSet(ctx context.Context, path, kind, name string) ([]Result, error) {
	if err := ctx.Err(); err != nil {
		return nil, fmt.Errorf("wallpaper was only partly applied: %w", err)
	}
	fmt.Printf("✓ Wallpaper set to: %s\n", path)
	return settingResult(path, kind, name, "path"), nil
}

func settingResult(item, kind, name, detail string) []Result {
	change := Change{Kind: kind, Action: "set", Name: name, Detail: map[string]any{detail: item}}
	return []Result{{Item: item, Status: StatusInstalled, Changes: []Change{change}}}
}
