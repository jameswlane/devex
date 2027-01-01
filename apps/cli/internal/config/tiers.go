package config

import (
	"context"
	"fmt"
)

// Keys of the configuration tiers, as exports name them.
const (
	TierDefault    = "default"
	TierDefaultEnv = "default_env"
	TierTeam       = "team"
	TierTeamEnv    = "team_env"
	TierUser       = "user"
	TierUserEnv    = "user_env"
	// TierMachine is a folder in the user tier, where exports put its files.
	TierMachine = "machine"
)

// Tier is one layer of the configuration.
type Tier struct {
	Key string
	// Name is what messages call it, as in "user environment dev".
	Name string
	Dir  string
}

// ConfigTiers returns the tiers in the order they load: a later one overrides
// an earlier one. The machine tier is absent when this machine has no name.
func ConfigTiers(settings CrossPlatformSettings) []Tier {
	return ConfigTiersFor(settings, settings.GetEnvironment())
}

// WithoutMachineTier returns settings as they are on a machine without a folder
// of its own, for output that is meant for another machine.
func WithoutMachineTier(ctx context.Context, settings CrossPlatformSettings) (CrossPlatformSettings, error) {
	if !settings.Machine().Found {
		return settings, nil
	}
	var dirs []string
	for _, tier := range ConfigTiers(settings) {
		if tier.Key != TierMachine {
			dirs = append(dirs, tier.Dir)
		}
	}
	shared, err := LoadConfigDirs(ctx, settings.HomeDir, dirs, FileApplicationLoader{})
	if err != nil {
		return CrossPlatformSettings{}, fmt.Errorf("load the configuration without the folder for this machine: %w", err)
	}
	shared.HomeDir = settings.HomeDir
	shared.Verbose = settings.Verbose
	shared.DebugMode = settings.DebugMode
	shared.Config = settings.Config
	shared.Catalog = settings.Catalog
	shared.PluginSchemas = settings.PluginSchemas
	return shared, nil
}

// ConfigTiersFor is ConfigTiers for a named environment (profile).
func ConfigTiersFor(settings CrossPlatformSettings, env string) []Tier {
	d, t, u, e := settings.ConfigDirsForEnvironment(env)
	tiers := []Tier{
		{TierDefault, "default", d},
		{TierDefaultEnv, "default environment " + env, e["default"]},
		{TierTeam, "team", t},
		{TierTeamEnv, "team environment " + env, e["team"]},
		{TierUser, "user", u},
		{TierUserEnv, "user environment " + env, e["user"]},
	}
	if machine := MachineIn(u); machine.Dir != "" {
		tiers = append(tiers, Tier{TierMachine, "machine " + machine.Name, machine.Dir})
	}
	return tiers
}
