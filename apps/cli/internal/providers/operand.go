package providers

import (
	"fmt"
	"regexp"
	"strconv"
)

// maxOperandItemBytes bounds the strings an expanded item may hold, so a
// template that repeats group references cannot grow without limit.
const maxOperandItemBytes = 4096

// operandReference finds $name and ${name} references; $$ is a literal $.
var operandReference = regexp.MustCompile(`\$(?:\$|\{([A-Za-z0-9_]*)\}|([A-Za-z0-9_]+))`)

// ItemFromOperand builds a catalog item from the provider's declarative
// operand rules (#1036), for a provider whose plugin cannot run on this
// machine. The first rule whose pattern matches the whole operand wins; ok is
// false when no rule matches, and the caller keeps its plain item.
func (p Provider) ItemFromOperand(operand string) (item map[string]any, ok bool, err error) {
	for _, rule := range p.OperandRules {
		pattern, err := regexp.Compile(`^(?:` + rule.Match + `)$`)
		if err != nil {
			return nil, false, fmt.Errorf("%s item_from_operand: invalid match %q: %w", p.Name, rule.Match, err)
		}
		match := pattern.FindStringSubmatchIndex(operand)
		if match == nil {
			continue
		}
		if len(rule.Item) == 0 {
			return nil, false, fmt.Errorf("%s item_from_operand: rule %q has no item", p.Name, rule.Match)
		}
		// options holds CLI-owned uninstall commands and cleanup paths,
		// which a package operand must never set.
		if _, ok := rule.Item["options"]; ok {
			return nil, false, fmt.Errorf("%s item_from_operand: rule %q sets options, which only the CLI writes", p.Name, rule.Match)
		}
		expander := operandExpander{pattern: pattern, operand: operand, match: match, budget: maxOperandItemBytes}
		expanded, err := expander.expand(rule.Item)
		if err != nil {
			return nil, false, fmt.Errorf("%s item_from_operand: rule %q: %w", p.Name, rule.Match, err)
		}
		item, _ := expanded.(map[string]any) // expand returns a map for a map
		return item, true, nil
	}
	return nil, false, nil
}

type operandExpander struct {
	pattern *regexp.Regexp
	operand string
	match   []int
	budget  int
}

// expand copies value, expanding group references in every string.
func (e *operandExpander) expand(value any) (any, error) {
	switch v := value.(type) {
	case string:
		if err := e.checkReferences(v); err != nil {
			return nil, err
		}
		expanded := e.pattern.ExpandString(nil, v, e.operand, e.match)
		if e.budget -= len(expanded); e.budget < 0 {
			return nil, fmt.Errorf("expanded item exceeds %d bytes", maxOperandItemBytes)
		}
		return string(expanded), nil
	case map[string]any:
		out := make(map[string]any, len(v))
		for key, inner := range v {
			expanded, err := e.expand(inner)
			if err != nil {
				return nil, err
			}
			out[key] = expanded
		}
		return out, nil
	case []any:
		out := make([]any, len(v))
		for i, inner := range v {
			expanded, err := e.expand(inner)
			if err != nil {
				return nil, err
			}
			out[i] = expanded
		}
		return out, nil
	default:
		return v, nil
	}
}

// checkReferences rejects a reference to a group the pattern does not have,
// which Expand would silently replace with an empty string.
func (e *operandExpander) checkReferences(template string) error {
	for _, ref := range operandReference.FindAllStringSubmatch(template, -1) {
		name := ref[1] + ref[2]
		if ref[0] == "$$" {
			continue
		}
		if name == "" {
			return fmt.Errorf("empty group reference in %q", template)
		}
		if n, err := strconv.Atoi(name); err == nil {
			if n > e.pattern.NumSubexp() {
				return fmt.Errorf("reference $%s in %q names a group the match does not have", name, template)
			}
			continue
		}
		if e.pattern.SubexpIndex(name) < 0 {
			return fmt.Errorf("reference %s in %q names a group the match does not have", ref[0], template)
		}
	}
	return nil
}
