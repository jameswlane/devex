package main

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"regexp"
	"strings"

	sdk "github.com/jameswlane/devex/packages/plugin-sdk"
)

const community = "https://community.chocolatey.org/api/v2/"

type settings struct {
	Scope  string `json:"scope,omitempty"`
	Source string `json:"source,omitempty" devex:"source=repository,description=Chocolatey HTTPS feed URL"`
}

// Catalog flags arrive under options. Use the same source annotation here
// as on the provider section and the settings decoded from plugin run.
type options settings

func (o *options) UnmarshalJSON(data []byte) error {
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.DisallowUnknownFields()
	return decoder.Decode((*settings)(o))
}

type item struct {
	ID       string   `json:"id" devex:"describes=install|ensure-installed|upgrade|search"`
	Packages []string `json:"packages,omitempty"`
	Options  options  `json:"options,omitempty"`
	Scope    string   `json:"scope,omitempty"`
	Source   string   `json:"source,omitempty" devex:"source=repository,description=Chocolatey HTTPS feed URL"`
}

// NuGet.Packaging's PackageIdValidator permits single separators between words.
var packageID = regexp.MustCompile(`^\w+([.-]\w+)*$`)

func validID(id string) bool {
	lower := strings.ToLower(id)
	return len(id) <= 100 && packageID.MatchString(id) && lower != "all" && !strings.HasSuffix(lower, ".config") && !strings.HasSuffix(lower, ".nupkg")
}

func validateSource(value string) error {
	if value == "" {
		return nil
	}
	u, err := url.Parse(value)
	// NugetCommon splits a source list on either separator, even in a URL path.
	if err != nil || u.Scheme != "https" || u.Hostname() == "" || u.User != nil ||
		strings.ContainsAny(value, "?#;,\\ \t\r\n") || strings.ContainsAny(u.Path, ";,") {
		return errors.New("use one absolute HTTPS source URL without credentials, query, fragment or separators. Chocolatey can reuse credentials saved for the same URL")
	}
	return nil
}

func validateScope(cmd string, values ...string) error {
	for _, s := range values {
		switch s {
		case "", "system", "machine":
		case "user":
			if changesPackages(cmd) {
				return errors.New("cannot guarantee --scope=user with Chocolatey because installer helpers can request UAC. Open a terminal with Run as administrator and use --scope=system")
			}
		default:
			return errors.New("invalid Chocolatey scope. Use system or machine")
		}
	}
	return nil
}

// Validate the whole batch before starting even the version probe.
func prepare(ctx context.Context, cmd, scope string, items []item, defaults settings) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if cmd == update {
		return errors.New("choco has no local index to refresh. Use upgrade <id> to upgrade an installed package")
	}
	if len(items) == 0 && cmd != sdk.CommandList {
		return errors.New("specify at least one Chocolatey package ID")
	}
	if err := validateScope(cmd, scope, defaults.Scope); err != nil {
		return err
	}
	if err := validateSource(defaults.Source); err != nil {
		return err
	}
	for i := range items {
		if err := items[i].resolve(cmd, defaults.Source); err != nil {
			return err
		}
	}
	return nil
}

func (it *item) resolve(cmd, fallback string) error {
	if err := validateScope(cmd, it.Scope, it.Options.Scope); err != nil {
		return err
	}
	if it.Source != "" && it.Options.Source != "" && it.Source != it.Options.Source {
		return errors.New("conflicting Chocolatey item sources")
	}
	it.Source = cmp.Or(it.Source, it.Options.Source, fallback, community)
	if err := validateSource(it.Source); err != nil {
		return err
	}
	if len(it.Packages) == 0 {
		it.Packages = []string{it.ID}
	}
	for _, id := range it.Packages {
		if !validID(id) {
			return errors.New("invalid Chocolatey package ID. Use a NuGet ID of at most 100 characters, excluding all, .config and .nupkg files")
		}
	}
	it.ID = cmp.Or(it.ID, it.Packages[0])
	return nil
}

func verb(cmd string) string {
	if cmd == sdk.CommandEnsureInstalled {
		return sdk.CommandInstall
	}
	return cmd
}

func describe(ctx context.Context, cc *sdk.CommandContext, cmd string, items []item, defaults settings) (sdk.Description, error) {
	var plan sdk.Description
	if err := prepare(ctx, cmd, cc.Options.Scope, items, defaults); err != nil {
		return plan, err
	}
	if !changesPackages(cmd) && cmd != search {
		return plan, sdk.ErrDescribeUnsupported
	}
	for _, it := range items {
		if usesFeed(cmd) {
			plan.Downloads = append(plan.Downloads, sdk.PlannedDownload{URL: it.Source, Detail: "Chocolatey package feed"})
		}
		if cmd == search {
			continue
		}
		for _, id := range it.Packages {
			if usesFeed(cmd) && it.Source != community {
				plan.Actions = append(plan.Actions, sdk.PlannedAction{Kind: sdk.ActionRepository, Target: it.Source, Scope: sdk.ScopeSystem, Detail: "package source for " + id})
			}
			plan.Actions = append(plan.Actions, sdk.PlannedAction{Kind: sdk.ActionPackage, Target: id, Scope: sdk.ScopeSystem, Detail: fmt.Sprintf("choco %s %s", verb(cmd), id)})
		}
	}
	return plan, nil
}

func preview(cmd string, items []item) []sdk.Result {
	results := make([]sdk.Result, 0, len(items))
	for _, it := range items {
		result := sdk.Result{Item: it.ID, Status: sdk.StatusPlanned}
		for _, id := range it.Packages {
			change := sdk.Change{Kind: "package", Action: verb(cmd), Name: id}
			if usesFeed(cmd) {
				change.Detail = map[string]any{"source": it.Source}
				if it.Source != community {
					fmt.Printf("Would use package source for %s: %s\n", id, it.Source)
				}
			}
			result.Changes = append(result.Changes, change)
		}
		results = append(results, result)
	}
	return results
}
