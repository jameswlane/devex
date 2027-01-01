package main

import (
	"context"
	"fmt"

	sdk "github.com/jameswlane/devex/packages/plugin-sdk"
)

// KDEConfig represents a KDE configuration setting
type KDEConfig struct {
	File  string
	Group string
	Key   string
	Value string
	Desc  string
}

// WidgetInfo holds information about KDE Plasma widgets
type WidgetInfo struct {
	Name        string
	PackageName string
	Description string
	Category    string
}

// byKey names a setting by its group and key in messages, with its value.
func (c KDEConfig) byKey() (name, value string) { return c.Group + "." + c.Key, c.Value }

// byDescription names a setting by its description in messages.
func (c KDEConfig) byDescription() (name, value string) { return c.Desc, "" }

// kdeWrites returns the writes that store configs through set.
func kdeWrites(configs []KDEConfig, label func(KDEConfig) (name, value string), set func(context.Context, KDEConfig) error) []sdk.SettingWrite {
	writes := make([]sdk.SettingWrite, 0, len(configs))
	for _, config := range configs {
		name, value := label(config)
		writes = append(writes, sdk.SettingWrite{
			Name:  name,
			Value: value,
			Change: sdk.Change{
				Kind:   "kconfig",
				Action: "set",
				Name:   fmt.Sprintf("%s:%s.%s", config.File, config.Group, config.Key),
				Detail: map[string]any{"value": config.Value},
			},
			Write: func(ctx context.Context) error { return set(ctx, config) },
		})
	}
	return writes
}
