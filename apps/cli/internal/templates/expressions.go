package templates

import (
	"fmt"
	"maps"
	"os/exec"
	"reflect"
	"regexp"
	"strings"

	"github.com/jameswlane/devex/apps/cli/internal/presence"
)

type EvaluationContext struct {
	Inputs           map[string]any
	Resources        map[string]ResourceDeclaration
	System           map[string]string
	LookPath         func(file string) (string, error)
	SystemBinaryDirs []string
	OnCommandProbe   func(name string, exists bool)
}

// DefaultLookPath resolves file on PATH and, on non-Windows hosts, falls back
// to the standard system binary directories (/usr/local/sbin, /usr/sbin, /sbin)
// for bare command names.
func DefaultLookPath(file string) (string, error) {
	return presence.DefaultLookPath(file)
}

// ReplayLookPath returns a LookPath function that replays recorded
// command_exists results and delegates unrecorded names to fallback (or
// DefaultLookPath when fallback is nil).
func ReplayLookPath(recorded map[string]bool, fallback func(string) (string, error)) func(string) (string, error) {
	if fallback == nil {
		fallback = DefaultLookPath
	}
	if len(recorded) == 0 {
		return fallback
	}
	snapshot := maps.Clone(recorded)
	return func(file string) (string, error) {
		if exists, ok := snapshot[file]; ok {
			if exists {
				return file, nil
			}
			return "", exec.ErrNotFound
		}
		return fallback(file)
	}
}

func lookupCommand(name string, lookPath func(string) (string, error), fallbackDirs []string, systemOS string) (string, error) {
	return presence.LookupCommand(name, lookPath, fallbackDirs, systemOS)
}

func EvaluateCondition(expr string, ctx EvaluationContext) (bool, error) {
	expr = strings.TrimSpace(expr)
	if expr == "" {
		return true, nil
	}
	parser := conditionParser{tokens: tokenizeCondition(expr), ctx: ctx}
	value, err := parser.parseOr()
	if err != nil {
		return false, err
	}
	if parser.pos != len(parser.tokens) {
		return false, fmt.Errorf("unexpected token %q", parser.peek())
	}
	return value, nil
}

type conditionParser struct {
	tokens []string
	pos    int
	ctx    EvaluationContext
}

func (p *conditionParser) parseOr() (bool, error) {
	left, err := p.parseAnd()
	if err != nil {
		return false, err
	}
	for p.match("||") {
		right, err := p.parseAnd()
		if err != nil {
			return false, err
		}
		left = left || right
	}
	return left, nil
}

func (p *conditionParser) parseAnd() (bool, error) {
	left, err := p.parseUnary()
	if err != nil {
		return false, err
	}
	for p.match("&&") {
		right, err := p.parseUnary()
		if err != nil {
			return false, err
		}
		left = left && right
	}
	return left, nil
}

func (p *conditionParser) parseUnary() (bool, error) {
	if p.match("!") {
		value, err := p.parseUnary()
		return !value, err
	}
	return p.parsePrimary()
}

func (p *conditionParser) parsePrimary() (bool, error) {
	if p.match("(") {
		value, err := p.parseOr()
		if err != nil {
			return false, err
		}
		if !p.match(")") {
			return false, fmt.Errorf("missing closing parenthesis")
		}
		return value, nil
	}
	return p.parseFunction()
}

func (p *conditionParser) parseFunction() (bool, error) {
	name := p.next()
	if name == "" {
		return false, fmt.Errorf("expected condition function")
	}
	if !p.match("(") {
		return false, fmt.Errorf("expected '(' after %s", name)
	}

	args := make([]any, 0, 2)
	for !p.match(")") {
		if p.peek() == "" {
			return false, fmt.Errorf("missing closing parenthesis for %s", name)
		}
		if name == "command_exists" && !strings.HasPrefix(p.peek(), "\"") {
			// Probe results are saved with the run, so only a literal command
			// name may be probed: never an input value, which may be sensitive.
			return false, fmt.Errorf("command_exists takes a quoted command name, such as command_exists(\"dockerd\")")
		}
		arg, err := p.parseValue()
		if err != nil {
			return false, err
		}
		args = append(args, arg)
		if p.match(")") {
			break
		}
		if !p.match(",") {
			return false, fmt.Errorf("expected ',' in %s arguments", name)
		}
	}

	return evalFunction(name, args, p.ctx)
}

func (p *conditionParser) parseValue() (any, error) {
	token := p.next()
	if token == "" {
		return nil, fmt.Errorf("expected value")
	}
	if strings.HasPrefix(token, "\"") && strings.HasSuffix(token, "\"") {
		return strings.Trim(token, "\""), nil
	}
	if token == "true" {
		return true, nil
	}
	if token == "false" {
		return false, nil
	}
	return resolvePath(token, p.ctx), nil
}

func (p *conditionParser) match(token string) bool {
	if p.peek() != token {
		return false
	}
	p.pos++
	return true
}

func (p *conditionParser) next() string {
	if p.pos >= len(p.tokens) {
		return ""
	}
	token := p.tokens[p.pos]
	p.pos++
	return token
}

func (p *conditionParser) peek() string {
	if p.pos >= len(p.tokens) {
		return ""
	}
	return p.tokens[p.pos]
}

func tokenizeCondition(expr string) []string {
	tokens := make([]string, 0)
	for i := 0; i < len(expr); {
		ch := expr[i]
		if ch == ' ' || ch == '\t' || ch == '\n' {
			i++
			continue
		}
		if i+1 < len(expr) && (expr[i:i+2] == "&&" || expr[i:i+2] == "||") {
			tokens = append(tokens, expr[i:i+2])
			i += 2
			continue
		}
		if strings.ContainsRune("(),!", rune(ch)) {
			tokens = append(tokens, string(ch))
			i++
			continue
		}
		if ch == '"' {
			j := i + 1
			for j < len(expr) && expr[j] != '"' {
				j++
			}
			if j < len(expr) {
				j++
			}
			tokens = append(tokens, expr[i:j])
			i = j
			continue
		}
		j := i
		for j < len(expr) && !strings.ContainsRune(" \t\n(),!", rune(expr[j])) {
			if j+1 < len(expr) && (expr[j:j+2] == "&&" || expr[j:j+2] == "||") {
				break
			}
			j++
		}
		tokens = append(tokens, expr[i:j])
		i = j
	}
	return tokens
}

func evalFunction(name string, args []any, ctx EvaluationContext) (bool, error) {
	switch name {
	case "equals":
		if len(args) != 2 {
			return false, fmt.Errorf("equals requires 2 arguments")
		}
		return fmt.Sprint(args[0]) == fmt.Sprint(args[1]), nil
	case "contains":
		if len(args) != 2 {
			return false, fmt.Errorf("contains requires 2 arguments")
		}
		return containsValue(args[0], args[1]), nil
	case "exists":
		if len(args) != 1 {
			return false, fmt.Errorf("exists requires 1 argument")
		}
		return !isEmptyInputValue(args[0]), nil
	case "platform":
		if len(args) != 1 {
			return false, fmt.Errorf("platform requires 1 argument")
		}
		return ctx.System["os"] == fmt.Sprint(args[0]), nil
	case "has_resource":
		if len(args) != 1 {
			return false, fmt.Errorf("has_resource requires 1 argument")
		}
		_, ok := ctx.Resources[fmt.Sprint(args[0])]
		return ok, nil
	case "command_exists":
		if len(args) != 1 {
			return false, fmt.Errorf("command_exists requires 1 argument")
		}
		if args[0] == nil {
			return false, nil
		}
		name := strings.TrimSpace(fmt.Sprint(args[0]))
		if name == "" {
			return false, nil
		}
		_, err := lookupCommand(name, ctx.LookPath, ctx.SystemBinaryDirs, ctx.System["os"])
		found := err == nil
		if ctx.OnCommandProbe != nil {
			ctx.OnCommandProbe(name, found)
		}
		return found, nil
	default:
		return false, fmt.Errorf("unsupported condition function '%s'", name)
	}
}

func containsValue(list any, needle any) bool {
	switch typed := list.(type) {
	case []string:
		for _, item := range typed {
			if item == fmt.Sprint(needle) {
				return true
			}
		}
	case []any:
		for _, item := range typed {
			if fmt.Sprint(item) == fmt.Sprint(needle) {
				return true
			}
		}
	case string:
		return typed == fmt.Sprint(needle)
	}
	return false
}

// Other tools use braces too. Expand only paths DevEx resolves.
var interpolationPattern = regexp.MustCompile(`\{\{\s*((?:inputs|system|resource)\.[^{}\s]+)\s*\}\}`)

func checkStepExpressions(step TemplateStepSpec, inputs map[string]TemplateInput, system map[string]string) error {
	if step.App != nil && step.App.legacy {
		return nil
	}
	check := func(path string) error {
		kind, name, _ := strings.Cut(path, ".")
		switch kind {
		case "inputs":
			if _, known := inputs[name]; !known {
				return fmt.Errorf("unknown input %q", name)
			}
		case "system":
			if _, known := system[name]; !known {
				return fmt.Errorf("unknown system fact %q", name)
			}
		}
		return nil
	}
	// Conditions use bare paths. Quoted strings keep their quotes in the tokens.
	for _, token := range tokenizeCondition(step.If) {
		if err := check(token); err != nil {
			return err
		}
	}
	// DevEx shows a description as written.
	step.Description = ""
	var err error
	mapTemplateStrings(reflect.ValueOf(step), func(text string) string {
		for _, match := range interpolationPattern.FindAllStringSubmatch(text, -1) {
			if err == nil {
				err = check(match[1])
			}
		}
		return text
	})
	if err != nil || step.App == nil {
		return err
	}
	if step.App.App != nil {
		if err := checkDefinition(step.App.App, inputs); err != nil {
			return err
		}
	} else if step.App.Ref == "" && step.App.Installer == "script" {
		if err := checkShellText(strings.Join(step.App.Args, " ")); err != nil {
			return fmt.Errorf("args: %w", err)
		}
	}
	return checkPublicText(reflect.ValueOf([]string{step.App.Name, step.App.Category}), inputs)
}

func interpolateString(value string, ctx EvaluationContext) string {
	if value == "" {
		return value
	}
	return interpolationPattern.ReplaceAllStringFunc(value, func(match string) string {
		parts := interpolationPattern.FindStringSubmatch(match)
		if len(parts) != 2 {
			return match
		}
		resolved := resolvePath(strings.TrimSpace(parts[1]), ctx)
		switch list := resolved.(type) {
		case []string:
			return strings.Join(list, ",")
		case []any: // a list from YAML or from the state store
			items := make([]string, len(list))
			for index, item := range list {
				items[index] = fmt.Sprint(item)
			}
			return strings.Join(items, ",")
		}
		return fmt.Sprint(resolved)
	})
}

func interpolateStringSlice(values []string, ctx EvaluationContext) []string {
	result := make([]string, 0, len(values))
	for _, value := range values {
		result = append(result, interpolateString(value, ctx))
	}
	return result
}

func interpolateStringMap(values map[string]string, ctx EvaluationContext) map[string]string {
	if len(values) == 0 {
		return nil
	}
	result := make(map[string]string, len(values))
	for key, value := range values {
		result[interpolateString(key, ctx)] = interpolateString(value, ctx)
	}
	return result
}

func interpolateResources(values []TemplateResource, ctx EvaluationContext) []ResourceDeclaration {
	result := make([]ResourceDeclaration, 0, len(values))
	for _, value := range values {
		result = append(result, ResourceDeclaration{
			Type:       interpolateString(value.Type, ctx),
			Name:       interpolateString(value.Name, ctx),
			ExternalID: interpolateString(value.ExternalID, ctx),
			Metadata:   interpolateAnyMap(value.Metadata, ctx),
		})
	}
	return result
}

func interpolateAnyMap(values map[string]any, ctx EvaluationContext) map[string]any {
	if len(values) == 0 {
		return nil
	}
	result := make(map[string]any, len(values))
	for key, value := range values {
		result[interpolateString(key, ctx)] = interpolateAnyValue(value, ctx)
	}
	return result
}

func interpolateAnyValue(value any, ctx EvaluationContext) any {
	switch typed := value.(type) {
	case string:
		return interpolateString(typed, ctx)
	case []string:
		return interpolateStringSlice(typed, ctx)
	case []any:
		result := make([]any, len(typed))
		for index, item := range typed {
			result[index] = interpolateAnyValue(item, ctx)
		}
		return result
	case map[string]any:
		return interpolateAnyMap(typed, ctx)
	default:
		return value
	}
}

func resolvePath(path string, ctx EvaluationContext) any {
	parts := strings.Split(path, ".")
	if len(parts) == 0 {
		return nil
	}
	switch parts[0] {
	case "inputs":
		if len(parts) == 2 {
			return ctx.Inputs[parts[1]]
		}
	case "system":
		if len(parts) == 2 {
			return ctx.System[parts[1]]
		}
	case "resource":
		if len(parts) >= 3 {
			resource, ok := ctx.Resources[parts[1]]
			if !ok {
				return nil
			}
			switch parts[2] {
			case "type":
				return resource.Type
			case "name":
				return resource.Name
			case "external_id":
				return resource.ExternalID
			case "metadata":
				if len(parts) == 4 {
					return resource.Metadata[parts[3]]
				}
				return resource.Metadata
			}
		}
	default:
		return nil
	}
	return nil
}
