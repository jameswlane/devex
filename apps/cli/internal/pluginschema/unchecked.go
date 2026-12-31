package pluginschema

import "context"

// UncheckedChecker wraps NewChecker(nil) so every plugin-owned section is
// reported as unvalidated with a caller-supplied reason, without ever loading
// or running a plugin. Findings that require no plugin (such as plugin command
// flags that fail to parse) are still returned as errors.
type UncheckedChecker struct {
	base   *Checker
	reason string
}

// NewUncheckedChecker returns a checker that never runs plugins and reports
// every plugin-owned section it checks as unvalidated with reason.
func NewUncheckedChecker(reason string) *UncheckedChecker {
	return &UncheckedChecker{base: NewChecker(nil), reason: reason}
}

// ReportAllUnvalidated signals to configuration validation that every
// user-written plugin section must be reported regardless of target platform or
// whether a plugins: block sets provider fields, because this checker never
// runs any plugin.
func (*UncheckedChecker) ReportAllUnvalidated() bool {
	return true
}

// CheckSettings reports every user plugins:<name> block as unvalidated.
func (c *UncheckedChecker) CheckSettings(ctx context.Context, file string, blocks map[string]map[string]any) []Finding {
	return withUnvalidatedReason(c.base.CheckSettings(ctx, file, blocks), c.reason)
}

// CheckPluginCommand validates flag parsing without running plugins and reports
// commands carrying provider flags as unvalidated.
func (c *UncheckedChecker) CheckPluginCommand(ctx context.Context, file, app, field, command string) []Finding {
	return withUnvalidatedReason(c.base.CheckPluginCommand(ctx, file, app, field, command), c.reason)
}

// CheckProviderSection reports every non-empty provider section as unvalidated.
func (c *UncheckedChecker) CheckProviderSection(ctx context.Context, file, app, field, provider string, section map[string]any) []Finding {
	return withUnvalidatedReason(c.base.CheckProviderSection(ctx, file, app, field, provider, section), c.reason)
}

func withUnvalidatedReason(findings []Finding, reason string) []Finding {
	if reason == "" {
		return findings
	}
	for i := range findings {
		if findings[i].Unvalidated {
			findings[i].Message = reason
		}
	}
	return findings
}
