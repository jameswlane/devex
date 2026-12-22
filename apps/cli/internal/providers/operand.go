package providers

import (
	"errors"
	"fmt"
	"regexp"
	"strconv"
	"strings"
)

// maxOperandItemBytes bounds the strings an expanded item may hold, so a
// template that repeats group references cannot grow without limit.
const maxOperandItemBytes = 4096

var errOperandItemTooLarge = fmt.Errorf("expanded item exceeds %d bytes", maxOperandItemBytes)

// ErrOperandRejected wraps the message of a rule that refuses its operand.
var ErrOperandRejected = errors.New("operand rejected")

// ItemFromOperand builds a catalog item from the provider's declarative
// operand rules (#1036), for a provider whose plugin cannot run on this
// machine. The first rule whose pattern matches the whole operand wins; ok is
// false when no rule matches, and the caller keeps its plain item. A matching
// rule with reject refuses the operand: the error wraps ErrOperandRejected
// and carries the expanded message.
//
// In item strings, $n or ${n} is capture group n ($0 the whole operand),
// $name or ${name} a named group and $$ a literal $. Names are ASCII
// letters, digits and underscores; any other use of $ is an error.
func (p Provider) ItemFromOperand(operand string) (item map[string]any, ok bool, err error) {
	for _, rule := range p.OperandRules {
		var pattern *regexp.Regexp
		// Check the pattern alone first: wrapping `a)|(?:b` would make it valid.
		_, err := regexp.Compile(rule.Match)
		if err == nil {
			pattern, err = regexp.Compile(`^(?:` + rule.Match + `)$`)
		}
		if err != nil {
			return nil, false, fmt.Errorf("%s item_from_operand: invalid match %q: %w", p.Name, rule.Match, err)
		}
		indices := pattern.FindStringSubmatchIndex(operand)
		if indices == nil {
			continue
		}
		match := make([]string, len(indices)/2)
		for i := range match {
			if indices[2*i] >= 0 {
				match[i] = operand[indices[2*i]:indices[2*i+1]]
			}
		}
		if rule.Reject != "" && len(rule.Item) > 0 {
			return nil, false, fmt.Errorf("%s item_from_operand: rule %q sets both item and reject", p.Name, rule.Match)
		}
		expander := operandExpander{pattern: pattern, groups: match, indices: indices, budget: maxOperandItemBytes}
		if rule.Reject != "" {
			message, err := expander.expandString(rule.Reject)
			if err != nil {
				return nil, false, fmt.Errorf("%s item_from_operand: rule %q: %w", p.Name, rule.Match, err)
			}
			return nil, false, fmt.Errorf("%s: %w: %s", p.Name, ErrOperandRejected, message)
		}
		if len(rule.Item) == 0 {
			return nil, false, fmt.Errorf("%s item_from_operand: rule %q has no item or reject", p.Name, rule.Match)
		}
		// options holds CLI-owned uninstall commands and cleanup paths,
		// which a package operand must never set.
		if _, ok := rule.Item["options"]; ok {
			return nil, false, fmt.Errorf("%s item_from_operand: rule %q sets options, which only the CLI writes", p.Name, rule.Match)
		}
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
	groups  []string
	indices []int
	budget  int
}

// expand copies value, expanding group references in every string.
func (e *operandExpander) expand(value any) (any, error) {
	switch v := value.(type) {
	case string:
		return e.expandString(v)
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

// expandString expands one template, charging each piece to the budget
// before it is appended.
func (e *operandExpander) expandString(template string) (string, error) {
	var out strings.Builder
	write := func(piece string) error {
		if e.budget -= len(piece); e.budget < 0 {
			return errOperandItemTooLarge
		}
		out.WriteString(piece)
		return nil
	}
	for rest := template; rest != ""; {
		i := strings.IndexByte(rest, '$')
		if i < 0 {
			if err := write(rest); err != nil {
				return "", err
			}
			break
		}
		if err := write(rest[:i]); err != nil {
			return "", err
		}
		rest = rest[i+1:]
		var name string
		switch {
		case strings.HasPrefix(rest, "$"):
			if err := write("$"); err != nil {
				return "", err
			}
			rest = rest[1:]
			continue
		case strings.HasPrefix(rest, "{"):
			end := strings.IndexByte(rest, '}')
			if end < 0 {
				return "", fmt.Errorf("unclosed ${ in %q", template)
			}
			name, rest = rest[1:end], rest[end+1:]
		default:
			end := 0
			for end < len(rest) && isOperandNameByte(rest[end]) {
				end++
			}
			name, rest = rest[:end], rest[end:]
		}
		value, err := e.group(name)
		if err != nil {
			return "", fmt.Errorf("%w in %q", err, template)
		}
		if err := write(value); err != nil {
			return "", err
		}
	}
	return out.String(), nil
}

// group resolves a reference: all digits is a group number, anything else a
// group name.
func (e *operandExpander) group(name string) (string, error) {
	invalid := name == ""
	for i := 0; i < len(name); i++ {
		invalid = invalid || !isOperandNameByte(name[i])
	}
	if invalid {
		return "", errors.New("$ must be followed by $, a group number or a group name")
	}
	if strings.Trim(name, "0123456789") == "" {
		n, err := strconv.Atoi(name)
		if err != nil || n >= len(e.groups) {
			return "", fmt.Errorf("reference $%s names a group the match does not have", name)
		}
		return e.groups[n], nil
	}
	// A name can repeat across alternatives: use the one that matched.
	found := false
	for i, groupName := range e.pattern.SubexpNames() {
		if groupName != name {
			continue
		}
		found = true
		if e.indices[2*i] >= 0 {
			return e.groups[i], nil
		}
	}
	if found {
		return "", nil
	}
	return "", fmt.Errorf("reference ${%s} names a group the match does not have", name)
}

func isOperandNameByte(b byte) bool {
	return b == '_' || '0' <= b && b <= '9' || 'a' <= b && b <= 'z' || 'A' <= b && b <= 'Z'
}
