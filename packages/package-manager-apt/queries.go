package main

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"path"
	"strings"

	sdk "github.com/jameswlane/devex/packages/plugin-sdk"
)

// splitRequest separates the version from a name=version request. A /release
// suffix only tells APT where to install from, so it is dropped.
func splitRequest(pkg string) (name, version string) {
	name, version, _ = strings.Cut(pkg, "=")
	name, _, _ = strings.Cut(name, "/")
	return name, version
}

func bareName(pkg string) string {
	name, _ := splitRequest(pkg)
	return name
}

// byName runs query for the requested package without its version or release.
func byName(query func(context.Context, string) ([]string, error)) func(context.Context, string) ([]string, error) {
	return func(ctx context.Context, pkg string) ([]string, error) {
		return query(ctx, bareName(pkg))
	}
}

// upgradable looks for the package itself in `apt list --upgradable` output,
// whose lines read "name/suite,suite version arch [upgradable from: version]".
func upgradable(output, pkg string) (found, security bool) {
	name, arch, _ := strings.Cut(pkg, ":")
	for _, line := range strings.Split(output, "\n") {
		listed, rest, ok := strings.Cut(line, "/")
		fields := strings.Fields(rest)
		if !ok || listed != name || len(fields) < 3 || (arch != "" && fields[2] != arch) {
			continue
		}
		found = true
		security = security || strings.Contains(fields[0], "security")
	}
	return found, security
}

// listUpgradable says whether APT can upgrade pkg, and whether that fixes a
// security problem. It asks APT for the name without its architecture, which
// apt list does not accept.
func listUpgradable(ctx context.Context, pkg string) (found, security bool, err error) {
	name, _, _ := strings.Cut(pkg, ":")
	output, _, err := sdk.RunQuery(ctx, "apt", "list", "--upgradable", name)
	if err != nil {
		return false, false, err
	}
	found, security = upgradable(output, pkg)
	return found, security, nil
}

// handleRepositoryStatus reports problems with where one package comes from.
// It is not an sdk package query, because those do not receive the item's
// declared sources.
func handleRepositoryStatus(ctx context.Context, _ *sdk.CommandContext, items []APTItem, settings APTSettings) ([]sdk.Result, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if len(items) != 1 {
		return nil, fmt.Errorf("%s requires one package", sdk.CommandRepositoryStatus)
	}
	name := items[0].ID
	if name == "" || strings.HasPrefix(name, "-") || strings.ContainsAny(name, "\x00\r\n") {
		return nil, fmt.Errorf("invalid package name %q", name)
	}
	declared := make([]APTSource, 0, len(items[0].Sources)+len(settings.Sources))
	declared = append(declared, items[0].Sources...)
	declared = append(declared, settings.Sources...)
	issues, err := repositoryStatus(ctx, bareName(name), declared...)
	if ctx.Err() != nil {
		return nil, ctx.Err()
	}
	return sdk.QueryResult(name, issues, err)
}

// installedSources returns the sources of the installed version, which "***"
// marks in apt-cache policy output. Another version can come from elsewhere.
// When no source lists the installed version (common for vendor repositories
// such as Chrome's, which only publish the newest version and leave an older
// installed version with only /var/lib/dpkg/status under "***"), it falls back
// to the whole policy output so apps with a pending update do not get a false
// non-official-repository warning.
func installedSources(policy string) string {
	_, installed, found := strings.Cut(policy, "\n *** ")
	if !found {
		installed, _ = strings.CutPrefix(policy, " *** ")
	}
	var sources []string
	for i, line := range strings.Split(installed, "\n") {
		if i > 0 && !strings.HasPrefix(line, "       ") {
			break // the next version
		}
		if strings.Contains(line, "://") || strings.Contains(line, " file:") {
			sources = append(sources, line)
		}
	}
	if len(sources) == 0 {
		return policy
	}
	return strings.Join(sources, "\n")
}

// repositoryStatus reports the package's source and its updates. When one of
// the two checks fails, it returns what the other found with the error.
func repositoryStatus(ctx context.Context, packageName string, declared ...APTSource) ([]string, error) {
	var issues []string
	policy, _, policyErr := sdk.RunQuery(ctx, "apt-cache", "policy", packageName)
	if issue := sourceIssue(policy, packageName, declared...); policyErr == nil && issue != "" {
		issues = append(issues, issue)
	}
	found, _, updateErr := listUpgradable(ctx, packageName)
	if found {
		issues = append(issues, fmt.Sprintf("Package %s has available updates", packageName))
	}
	return issues, errors.Join(policyErr, updateErr)
}

type repoEndpoint struct {
	scheme string
	host   string
	port   string
	path   string
}

func parseRepoEndpoint(raw string) (repoEndpoint, bool) {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || u.Scheme == "" || u.Hostname() == "" {
		return repoEndpoint{}, false
	}
	scheme := strings.ToLower(u.Scheme)
	port := u.Port()
	if (scheme == "http" && port == "80") || (scheme == "https" && port == "443") {
		port = ""
	}
	if scheme == "https" {
		scheme = "http"
	}
	cleaned := path.Clean("/" + u.Path)
	if cleaned == "/" {
		cleaned = ""
	}
	return repoEndpoint{
		scheme: scheme,
		host:   strings.ToLower(u.Hostname()),
		port:   port,
		path:   cleaned,
	}, true
}

func extractSourceEndpoints(sources string) []repoEndpoint {
	var endpoints []repoEndpoint
	for _, field := range strings.Fields(sources) {
		if !strings.Contains(field, "://") {
			continue
		}
		if ep, ok := parseRepoEndpoint(field); ok {
			endpoints = append(endpoints, ep)
		}
	}
	return endpoints
}

func isOfficialDistro(ep repoEndpoint) bool {
	return ep.host == "ubuntu.com" || strings.HasSuffix(ep.host, ".ubuntu.com") ||
		ep.host == "debian.org" || strings.HasSuffix(ep.host, ".debian.org")
}

func isPPAHost(host string) bool {
	return host == "ppa.launchpad.net" || host == "ppa.launchpadcontent.net"
}

func canonicalRepoHost(host string) string {
	if host == "ppa.launchpadcontent.net" {
		return "ppa.launchpad.net"
	}
	return host
}

func matchesDeclaredSource(ep repoEndpoint, declared []APTSource) bool {
	for _, src := range declared {
		want, ok := parseRepoEndpoint(src.URI)
		if !ok {
			continue
		}
		if ep.scheme == want.scheme &&
			ep.port == want.port &&
			canonicalRepoHost(ep.host) == canonicalRepoHost(want.host) &&
			ep.path == want.path {
			return true
		}
	}
	return false
}

// sourceIssue says when the installed version, if there is one, comes from
// somewhere other than the distribution or a repository the application declared.
func sourceIssue(policy, packageName string, declared ...APTSource) string {
	if !strings.Contains(policy, "*** ") {
		return ""
	}
	sources := installedSources(policy)
	endpoints := extractSourceEndpoints(sources)
	hasPPA := false
	for _, ep := range endpoints {
		if isOfficialDistro(ep) || matchesDeclaredSource(ep, declared) {
			return ""
		}
		if isPPAHost(ep.host) {
			hasPPA = true
		}
	}
	if len(endpoints) == 0 {
		for _, field := range strings.Fields(sources) {
			if isPPAHost(strings.ToLower(field)) {
				hasPPA = true
				break
			}
		}
	}
	if hasPPA {
		return fmt.Sprintf("Package %s installed from PPA (third-party repository)", packageName)
	}
	return fmt.Sprintf("Package %s may be from non-official repository", packageName)
}

func securityUpdates(ctx context.Context, packageName string) ([]string, error) {
	found, security, err := listUpgradable(ctx, packageName)
	if err != nil {
		return nil, err
	}
	var issues []string
	if security {
		issues = append(issues, fmt.Sprintf("Security update available for %s", packageName))
	}
	if found {
		issues = append(issues, fmt.Sprintf("Updates available for %s (check if security-related)", packageName))
	}
	return issues, nil
}

func packageInfo(ctx context.Context, name string) ([]string, error) {
	info, _, err := sdk.RunQuery(ctx, "dpkg", "-l", name)
	if err != nil {
		return nil, err
	}
	return []string{info}, nil
}

func getAptDependents(ctx context.Context, packageName string) ([]string, error) {
	output, _, err := sdk.RunQuery(ctx, "apt-cache", "rdepends", "--installed", "--no-recommends", "--no-suggests", "--no-breaks", "--no-conflicts", "--no-replaces", "--no-enhances", packageName)
	if err != nil {
		return nil, err
	}

	var dependents []string
	lines := strings.Split(output, "\n")
	for _, line := range lines {
		line = strings.TrimSpace(line)
		line = strings.TrimSpace(strings.TrimPrefix(line, "|"))
		if line != "" && line != packageName && line != "Reverse Depends:" {
			dependents = append(dependents, line)
		}
	}

	return dependents, nil
}

func handleAutoremove(ctx context.Context, cc *sdk.CommandContext, items []APTItem, _ APTSettings) ([]sdk.Result, error) {
	if len(items) > 0 {
		return nil, fmt.Errorf("autoremove accepts no packages")
	}
	if cc.Options.DryRun {
		return []sdk.Result{{Item: sdk.CommandAutoremove, Status: sdk.StatusPlanned}}, nil
	}
	args := []string{"autoremove", "-y"}
	if err := sdk.ExecOperationWithContext(ctx, sdk.OperationPrivilege{Scope: sdk.ScopeSystem}, "apt", args...); err != nil {
		return nil, err
	}
	return []sdk.Result{{Item: sdk.CommandAutoremove, Status: sdk.StatusRemoved}}, nil
}
