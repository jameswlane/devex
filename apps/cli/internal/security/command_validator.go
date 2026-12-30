package security

import (
	"errors"
	"fmt"
	"log"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	devexpaths "github.com/jameswlane/devex/packages/plugin-sdk/paths"

	"gopkg.in/yaml.v3"
	"mvdan.cc/sh/v3/syntax"

	"github.com/jameswlane/devex/apps/cli/internal/configoverlay"
	"github.com/jameswlane/devex/apps/cli/internal/types"
)

// SecurityLevel defines how strict command validation should be
type SecurityLevel int

const (
	// SecurityLevelStrict blocks everything except explicitly safe patterns
	SecurityLevelStrict SecurityLevel = iota
	// SecurityLevelModerate allows most commands but blocks dangerous patterns
	SecurityLevelModerate
	// SecurityLevelPermissive only blocks obviously malicious patterns
	SecurityLevelPermissive
	// SecurityLevelEnterprise allows everything with warnings (enterprise admin override)
	SecurityLevelEnterprise
)

// SecurityRuleType defines the type of security rule being overridden
type SecurityRuleType string

const (
	RuleTypeDangerousCommand    SecurityRuleType = "dangerous-command"
	RuleTypeUnknownExecutable   SecurityRuleType = "unknown-executable"
	RuleTypeCommandInjection    SecurityRuleType = "command-injection"
	RuleTypePrivilegeEscalation SecurityRuleType = "privilege-escalation"
	RuleTypeNetworkAccess       SecurityRuleType = "network-access"
	RuleTypeFileSystemAccess    SecurityRuleType = "filesystem-access"
)

// SecurityOverride represents a security rule override
type SecurityOverride struct {
	RuleType SecurityRuleType `yaml:"rule_type" json:"rule_type"`
	Pattern  string           `yaml:"pattern" json:"pattern"`
	Reason   string           `yaml:"reason" json:"reason"`
	AppName  string           `yaml:"app_name,omitempty" json:"app_name,omitempty"`
	WarnUser bool             `yaml:"warn_user" json:"warn_user"`
}

// SecurityConfig holds security configuration and overrides
type SecurityConfig struct {
	Level                SecurityLevel                 `yaml:"level" json:"level"`
	GlobalOverrides      []SecurityOverride            `yaml:"global_overrides" json:"global_overrides"`
	AppSpecificOverrides map[string][]SecurityOverride `yaml:"app_overrides" json:"app_overrides"`
	EnterpriseMode       bool                          `yaml:"enterprise_mode" json:"enterprise_mode"`
	WarnOnOverrides      bool                          `yaml:"warn_on_overrides" json:"warn_on_overrides"`
}

// CommandValidator provides flexible command validation with configurable security levels
type CommandValidator struct {
	level             SecurityLevel
	dangerousPatterns []*regexp.Regexp
	customWhitelist   map[string]bool
	customBlacklist   map[string]bool
	securityConfig    *SecurityConfig
	orgPolicy         *OrgPolicy
	orgPolicyErr      error
	logger            func(string, ...interface{})
}

// NewCommandValidator creates a validator with the specified security level
// and the active organization policy, if any.
func NewCommandValidator(level SecurityLevel) *CommandValidator {
	cv := NewCommandValidatorWithConfig(level, nil)
	policy, err := LoadOrgPolicy("")
	cv.orgPolicyErr = err
	if err == nil {
		cv.WithOrgPolicy(policy)
	}
	return cv
}

// NewCommandValidatorWithConfig creates a validator with security configuration
func NewCommandValidatorWithConfig(level SecurityLevel, config *SecurityConfig) *CommandValidator {
	cv := &CommandValidator{
		level:           level,
		customWhitelist: make(map[string]bool),
		customBlacklist: make(map[string]bool),
		securityConfig:  config,
		logger:          log.Printf, // Default logger
	}

	// Override level from config if provided
	if config != nil {
		cv.level = config.Level
	}

	cv.initializePatterns()

	return cv
}

// WithOrgPolicy applies organization command rules and clamps lower-tier settings.
func (cv *CommandValidator) WithOrgPolicy(policy *OrgPolicy) *CommandValidator {
	cv.orgPolicy = policy
	cv.orgPolicyErr = nil
	if policy == nil {
		return cv
	}
	minimum, err := parseSecurityLevel(policy.Security.MinimumLevel)
	if policy.Security.MinimumLevel != "" && err == nil && cv.level > minimum {
		cv.logger("WARNING: organization policy %s %s clamped user security level %s to required minimum %s", policy.DisplayName(), policy.Version, securityLevelName(cv.level), securityLevelName(minimum))
		cv.level = minimum
	}
	if !policy.Security.AllowUserOverrides && cv.securityConfig != nil {
		config := *cv.securityConfig
		overridesIgnored := len(config.GlobalOverrides) > 0
		for _, overrides := range config.AppSpecificOverrides {
			overridesIgnored = overridesIgnored || len(overrides) > 0
		}
		if overridesIgnored {
			cv.logger("WARNING: organization policy %s %s ignored user global_overrides and app_overrides because allow_user_overrides is false", policy.DisplayName(), policy.Version)
		}
		config.GlobalOverrides = nil
		config.AppSpecificOverrides = nil
		cv.securityConfig = &config
	}
	return cv
}

func securityLevelName(level SecurityLevel) string {
	switch level {
	case SecurityLevelStrict:
		return "strict"
	case SecurityLevelModerate:
		return "moderate"
	case SecurityLevelPermissive:
		return "permissive"
	case SecurityLevelEnterprise:
		return "enterprise"
	default:
		return "unknown"
	}
}

// initializePatterns sets up the dangerous patterns
func (cv *CommandValidator) initializePatterns() {
	// Always block these dangerous patterns regardless of security level
	cv.dangerousPatterns = []*regexp.Regexp{
		// Destructive commands
		regexp.MustCompile(`\brm\s+(-[rfRi]*\s+)*(/|/home|/usr|/var|/etc|/boot|/sys|/proc)\s*$`),
		regexp.MustCompile(`\bdd\s+.*\bof=/dev/(sd[a-z]|hd[a-z]|nvme\d+n\d+)\b`),
		regexp.MustCompile(`\bmkfs\b.*\b/dev/`),

		// Fork bombs and resource exhaustion
		regexp.MustCompile(`:\(\)\{.*:\|:&.*\};:`),
		regexp.MustCompile(`\.\s+/dev/zero`),

		// Privilege escalation attempts
		regexp.MustCompile(`\bchmod\s+[+\-]?s`), // SUID/SGID
		regexp.MustCompile(`\bsetuid\s*\(`),

		// System file manipulation
		regexp.MustCompile(`>\s*/etc/(passwd|shadow|sudoers|hosts)\b`),
		regexp.MustCompile(`>\s*/boot/`),

		// Network attacks
		regexp.MustCompile(`\bnc\s+.*-e\s+/bin/(bash|sh)`), // Reverse shells
		regexp.MustCompile(`\bpython.*\s+-c.*socket.*connect`),

		// Code injection in specific contexts
		regexp.MustCompile(`\bcurl\s+.*\|\s*(bash|sh)\b`),
		regexp.MustCompile(`\bwget\s+.*\|\s*(bash|sh)\b`),

		// Dangerous bash -c patterns
		regexp.MustCompile(`\|\s*bash\s+-c\s+.*rm\s+-rf`),
		regexp.MustCompile(`bash\s+-c\s+.*\|\s*(bash|sh)`),
		regexp.MustCompile(`bash\s+-c\s+.*rm\s+-rf`),

		// Dangerous commands in command substitution
		regexp.MustCompile(`\$\(\s*(rm\s+-rf|dd\s+.*of=|mkfs)\b`),

		// Block command substitution with suspicious keywords
		regexp.MustCompile(`\$\([^)]*malicious[^)]*\)`), // Contains "malicious" keyword
		regexp.MustCompile(`\$\([^)]*evil[^)]*\)`),      // Contains "evil" keyword
		regexp.MustCompile(`\$\([^)]*hack[^)]*\)`),      // Contains "hack" keyword
	}
}

// ValidateCommand checks if a command is safe to execute with configurable overrides
func (cv *CommandValidator) ValidateCommand(command string) error {
	return cv.ValidateCommandForApp(command, "")
}

// ValidateCommandForApp checks if a command is safe to execute for a specific app
func (cv *CommandValidator) ValidateCommandForApp(command, appName string) error {
	if cv.orgPolicyErr != nil {
		return cv.orgPolicyErr
	}
	command = strings.TrimSpace(command)
	if command == "" {
		return fmt.Errorf("empty command")
	}
	if cv.orgPolicy != nil {
		for _, text := range []string{command, types.NormalizeCommand(command)} {
			if err := cv.orgPolicy.CheckHook(text, ""); err != nil {
				return err
			}
		}
	}

	// The policy checks each command of the script on its own, so an override
	// or a safe command never vouches for the commands around it. What the
	// overrides allow is left out of the text the patterns see. An override
	// can't be tied to a command of a script that doesn't parse.
	check, parseErr := cv.checkScript(command, appName)
	unchecked := command
	if parseErr == nil {
		unchecked = string(check.unchecked)
		if strings.TrimSpace(unchecked) == "" {
			return nil // Overrides allow every command
		}
	}
	// Quotes and escapes can hide a word from a pattern, so the patterns also
	// see the words that run.
	words := unchecked
	if parseErr == nil {
		words = types.NormalizeCommand(string(check.parseable))
	}

	// Check critical dangerous patterns first (always enforced unless overridden)
	for _, text := range []string{unchecked, words} {
		if err := cv.checkCriticalPatterns(text); err != nil {
			return err
		}
	}

	// Apply security level logic
	switch cv.level {
	case SecurityLevelEnterprise:
		return cv.validateEnterprise(words)
	case SecurityLevelStrict:
		if cv.customWhitelist[command] {
			return nil
		}
		if parseErr != nil {
			return fmt.Errorf("command cannot be parsed as a bash script (strict mode): %w", parseErr)
		}
		return check.refused
	case SecurityLevelPermissive:
		return cv.validatePermissive(unchecked)
	default:
		if cv.customBlacklist[command] {
			return fmt.Errorf("command is blacklisted")
		}
		if err := cv.checkDangerousPatterns(unchecked); err != nil {
			return err
		}
		return cv.checkDangerousPatterns(words)
	}
}

// checkCriticalPatterns checks for the most dangerous patterns that should rarely be overridden
func (cv *CommandValidator) checkCriticalPatterns(command string) error {
	criticalPatterns := []*regexp.Regexp{
		regexp.MustCompile(`\brm\s+(-[rfRi]*\s+)*(/[^a-zA-Z0-9/_-]|/$|/home[^a-zA-Z0-9/_-]|/home$|/usr[^a-zA-Z0-9/_-]|/usr$|/var[^a-zA-Z0-9/_-]|/var$|/etc[^a-zA-Z0-9/_-]|/etc$|/boot[^a-zA-Z0-9/_-]|/boot$|/sys[^a-zA-Z0-9/_-]|/sys$|/proc[^a-zA-Z0-9/_-]|/proc$)`), // rm -rf on system dirs
		regexp.MustCompile(`\bdd\s+.*\bof=/dev/(sd[a-z]|hd[a-z]|nvme\d+n\d+)\b`), // dd to disks
		regexp.MustCompile(`\bmkfs[\w\.]*\s+/dev/`),                              // format disks
		regexp.MustCompile(`:\(\)\{.*:\|:&.*\};:`),                               // fork bombs
	}

	for _, pattern := range criticalPatterns {
		if pattern.MatchString(command) {
			return fmt.Errorf("command contains critical dangerous pattern - use security override if intentional")
		}
	}
	return nil
}

// commandOverride is a security override with its pattern compiled.
type commandOverride struct {
	SecurityOverride
	pattern *regexp.Regexp
	// commands is how many commands of a pipeline the pattern can cover: one
	// more than the pipes it names. A wildcard alone never crosses a pipe.
	commands int
}

// overridesFor returns the overrides that apply to appName, its own first.
func (cv *CommandValidator) overridesFor(appName string) []commandOverride {
	if cv.securityConfig == nil {
		return nil
	}
	var configured []SecurityOverride
	if appName != "" {
		configured = append(configured, cv.securityConfig.AppSpecificOverrides[appName]...)
	}
	configured = append(configured, cv.securityConfig.GlobalOverrides...)

	overrides := make([]commandOverride, 0, len(configured))
	for _, override := range configured {
		pattern, err := regexp.Compile(override.Pattern)
		if err != nil {
			cv.logger("Invalid override pattern '%s': %v", override.Pattern, err)
			continue
		}
		pipes := strings.Count(override.Pattern, `\|`) + strings.Count(override.Pattern, `[|]`)
		overrides = append(overrides, commandOverride{SecurityOverride: override, pattern: pattern, commands: pipes + 1})
	}
	return overrides
}

// warnSecurityOverride logs a warning when a security override is used
func (cv *CommandValidator) warnSecurityOverride(command string, override *SecurityOverride) {
	if cv.securityConfig != nil && !cv.securityConfig.WarnOnOverrides {
		return
	}

	message := fmt.Sprintf("🚨 SECURITY OVERRIDE: Command '%s' bypassed %s rule", command, override.RuleType)
	if override.Reason != "" {
		message += fmt.Sprintf(" (Reason: %s)", override.Reason)
	}
	if override.AppName != "" {
		message += fmt.Sprintf(" for app '%s'", override.AppName)
	}
	cv.logger("%s", message)
}

// validateEnterprise allows everything with warnings (enterprise admin override)
func (cv *CommandValidator) validateEnterprise(command string) error {
	// In enterprise mode, we trust the admin but still warn about dangerous patterns
	for _, pattern := range cv.dangerousPatterns {
		if pattern.MatchString(command) {
			cv.logger("⚠️ ENTERPRISE MODE: Allowing potentially dangerous command: %s", command)
			break
		}
	}
	return nil
}

// checkDangerousPatterns refuses text that holds a dangerous pattern
func (cv *CommandValidator) checkDangerousPatterns(command string) error {
	for _, pattern := range cv.dangerousPatterns {
		if pattern.MatchString(command) {
			return fmt.Errorf("command contains dangerous pattern")
		}
	}
	return nil
}

// safePrograms are the programs strict mode allows with any arguments. Names
// match as a whole. checkSafeCall adds the programs it allows with limits.
var safePrograms = func() map[string]bool {
	programs := map[string]bool{}
	for _, names := range []string{
		// Package managers (cross-platform)
		"apt apt-get yum dnf pacman zypper brew snap flatpak pip pip3 npm yarn pnpm cargo go gem composer nuget choco scoop winget",
		// Common dev tools
		"git docker kubectl terraform ansible vagrant",
		// File operations that only read
		"ls cat grep which whereis file stat head tail less more",
		// Shell built-ins and safe utilities
		"echo export cd pwd date hostname whoami id uname",
	} {
		for _, name := range strings.Fields(names) {
			programs[name] = true
		}
	}
	return programs
}()

// shortFlagPrograms do more than print a version or help for -v or -h: shells
// and Python go on to run their input, the others stop the machine.
var shortFlagPrograms = regexp.MustCompile(`^((ba|da|z|k|mk|a|fi|c|tc)?sh|python[0-9.]*|shutdown|halt|poweroff|reboot)$`)

// plainProgram matches a program name the shell doesn't expand to other words.
var plainProgram = regexp.MustCompile(`^[\w./+~-]+$`)

// findActions are the find arguments that run a command, or delete or write files.
var findActions = regexp.MustCompile(`^-(exec|execdir|ok|okdir|delete|fls|fprint.*)$`)

// checkSafeCall refuses a simple command unless strict mode knows its program,
// called with these arguments, as safe.
func checkSafeCall(args []*syntax.Word) error {
	// Lit is empty for a name that quoting or an expansion makes up.
	name := args[0].Lit()
	if name == "" {
		return errors.New("command not in safe patterns or whitelist (strict mode): the program name is quoted or computed")
	}
	if safePrograms[name] {
		return nil
	}
	if len(args) == 2 && plainProgram.MatchString(name) {
		switch args[1].Lit() {
		case "--version", "--help":
			return nil
		case "-v", "-h":
			if !shortFlagPrograms.MatchString(path.Base(name)) {
				return nil
			}
		}
	}

	limited := args[1:]
	var refuses func(arg string) bool
	switch name {
	case "cp", "mv", "mkdir", "touch": // Not on root paths
		refuses = func(arg string) bool {
			return strings.HasPrefix(arg, "/") || strings.HasPrefix(arg, "-") && strings.Contains(arg, "/")
		}
	case "find":
		refuses = findActions.MatchString
	case "source": // A file, not text another command or a here-document feeds it
		refuses = func(arg string) bool {
			return strings.Contains(arg, "/dev/") || strings.Contains(arg, "/proc/")
		}
	case "printf": // Bash runs commands substituted in the variable -v names
		limited = limited[:min(1, len(limited))]
		refuses = func(arg string) bool { return strings.HasPrefix(arg, "-v") }
	default:
		return fmt.Errorf("command not in safe patterns or whitelist (strict mode): %s", name)
	}
	for _, word := range limited {
		if arg, known := literalWord(word); !known || refuses(arg) {
			return fmt.Errorf("command not in safe patterns or whitelist (strict mode): %s with these arguments", name)
		}
	}
	return nil
}

// literalWord returns the text the shell makes of word, and false when only
// running the script tells. $HOME counts as known and reads as ~.
func literalWord(word *syntax.Word) (string, bool) {
	var text strings.Builder
	var add func(parts []syntax.WordPart, quoted bool) bool
	add = func(parts []syntax.WordPart, quoted bool) bool {
		for _, part := range parts {
			switch part := part.(type) {
			case *syntax.Lit:
				if before, _, brace := strings.Cut(part.Value, "{"); brace && !quoted {
					// Braces can expand to another first character or option.
					if start := text.String() + before; start == "" || strings.HasPrefix(start, "-") {
						return false
					}
				}
				text.WriteString(strings.ReplaceAll(part.Value, `\`, ""))
			case *syntax.SglQuoted:
				if part.Dollar {
					return false
				}
				text.WriteString(part.Value)
			case *syntax.DblQuoted:
				if !add(part.Parts, true) {
					return false
				}
			case *syntax.ParamExp:
				if part.Param == nil || part.Param.Value != "HOME" || !plainParameter(part) || part.Exp != nil || part.Repl != nil || part.Length {
					return false
				}
				text.WriteString("~")
			default:
				return false
			}
		}
		return true
	}
	known := add(word.Parts, false)
	return text.String(), known
}

// scriptCheck walks a parsed script and checks each command in it.
type scriptCheck struct {
	cv        *CommandValidator
	script    string
	overrides []commandOverride
	// unchecked is the script with the commands that overrides allow blanked.
	unchecked []byte
	// parseable is unchecked with a : for each blanked command.
	parseable []byte
	// refused says why strict mode refuses the script, or is nil.
	refused error
}

// checkScript parses command as the bash script it runs as, and checks every
// command in it: in lists, pipelines, compound commands and substitutions.
func (cv *CommandValidator) checkScript(command, appName string) (*scriptCheck, error) {
	file, err := syntax.NewParser(syntax.Variant(syntax.LangBash)).Parse(strings.NewReader(command), "")
	if err != nil {
		return nil, err
	}
	check := &scriptCheck{cv: cv, script: command, overrides: cv.overridesFor(appName), unchecked: []byte(command), parseable: []byte(command)}
	if len(file.Stmts) == 0 {
		check.refuse(errors.New("no command to run (strict mode)"))
	}
	check.statements(file.Stmts)
	return check, nil
}

func (c *scriptCheck) refuse(err error) {
	if c.refused == nil {
		c.refused = err
	}
}

func (c *scriptCheck) statements(statements []*syntax.Stmt) {
	for _, statement := range statements {
		c.statement(statement)
	}
}

func (c *scriptCheck) statement(s *syntax.Stmt) {
	switch command := s.Cmd.(type) {
	case *syntax.CallExpr, *syntax.DeclClause, *syntax.TestClause, *syntax.ArithmCmd, *syntax.LetClause, nil:
		c.pipeline([]*syntax.Stmt{s})
		return
	case *syntax.BinaryCmd:
		if command.Op == syntax.Pipe || command.Op == syntax.PipeAll {
			c.pipeline(pipelineStages(s))
		} else {
			c.statement(command.X)
			c.statement(command.Y)
		}
	case *syntax.Block:
		c.statements(command.Stmts)
	case *syntax.Subshell:
		c.statements(command.Stmts)
	case *syntax.IfClause:
		for clause := command; clause != nil; clause = clause.Else {
			c.statements(clause.Cond)
			c.statements(clause.Then)
		}
	case *syntax.WhileClause:
		c.statements(command.Cond)
		c.statements(command.Do)
	case *syntax.ForClause:
		if words, ok := command.Loop.(*syntax.WordIter); ok {
			for _, word := range words.Items {
				c.expansions(word, false)
			}
		} else {
			c.unsupported(command.Loop)
		}
		c.statements(command.Do)
	case *syntax.CaseClause:
		c.expansions(command.Word, false)
		for _, item := range command.Items {
			for _, pattern := range item.Patterns {
				c.expansions(pattern, false)
			}
			c.statements(item.Stmts)
		}
	case *syntax.FuncDecl:
		c.statement(command.Body)
	default:
		c.unsupported(s)
	}
	for _, redirect := range s.Redirs {
		c.expansions(redirect, false)
	}
}

// pipelineStages returns the commands of the pipeline s in order.
func pipelineStages(s *syntax.Stmt) []*syntax.Stmt {
	if pipe, ok := s.Cmd.(*syntax.BinaryCmd); ok && (pipe.Op == syntax.Pipe || pipe.Op == syntax.PipeAll) {
		return append(pipelineStages(pipe.X), pipelineStages(pipe.Y)...)
	}
	return []*syntax.Stmt{s}
}

// pipeline checks each command of a pipeline, or a command on its own.
func (c *scriptCheck) pipeline(stages []*syntax.Stmt) {
	allowed := make([]bool, len(stages))
	for i := range c.overrides {
		override := &c.overrides[i]
		for size := 1; size <= min(override.commands, len(stages)); size++ {
			for first := 0; first+size <= len(stages); first++ {
				covered := allowed[first : first+size]
				start, _ := commandSpan(stages[first])
				_, end := commandSpan(stages[first+size-1])
				if text := c.script[start:end]; slices.Contains(covered, false) && override.pattern.MatchString(text) {
					if override.WarnUser {
						c.cv.warnSecurityOverride(text, &override.SecurityOverride)
					}
					for j := range covered {
						covered[j] = true
					}
				}
			}
		}
	}

	for i, stage := range stages {
		var err error
		switch command := stage.Cmd.(type) {
		case *syntax.CallExpr:
			if len(command.Assigns) > 0 {
				err = errors.New("command not in safe patterns or whitelist (strict mode): it sets a variable")
			} else {
				err = checkSafeCall(command.Args)
			}
		case *syntax.DeclClause:
			if command.Variant.Value != "export" || len(command.Assigns) > 0 {
				err = fmt.Errorf("command not in safe patterns or whitelist (strict mode): %s", command.Variant.Value)
			}
		case *syntax.TestClause, *syntax.ArithmCmd, *syntax.LetClause, nil:
			// Tests and arithmetic can run commands held in a variable, and a
			// redirect without a command empties its file.
			err = unsupportedSyntax(stage)
		default:
			c.statement(stage)
			continue
		}
		start, end := commandSpan(stage)
		if allowed[i] {
			c.blank(start, end)
			if start < end {
				c.parseable[start] = ':'
			}
			for _, redirect := range stage.Redirs {
				if redirect.Hdoc != nil {
					c.blank(offset(redirect.Hdoc.Pos()), offset(redirect.Hdoc.End()))
				}
			}
		} else if err != nil && !c.cv.customWhitelist[c.script[start:end]] {
			c.refuse(err)
		}
		c.expansions(stage, allowed[i])
	}
}

// expansions checks what node, a command or a part of one, expands. A command
// in a substitution is checked on its own, even if an override allows the
// command around it.
func (c *scriptCheck) expansions(node syntax.Node, allowed bool) {
	substitution := func(node syntax.Node, statements []*syntax.Stmt) {
		start, end := offset(node.Pos()), offset(node.End())
		copy(c.unchecked[start:end], c.script[start:end])
		copy(c.parseable[start:end], c.script[start:end])
		c.statements(statements)
	}
	syntax.Walk(node, func(node syntax.Node) bool {
		switch node := node.(type) {
		case *syntax.CmdSubst:
			substitution(node, node.Stmts)
			return false
		case *syntax.ProcSubst:
			substitution(node, node.Stmts)
			return false
		// Bash evaluates the values of the variables these name, and runs the
		// commands substituted in them. It reads !(...) as a negated subshell.
		case *syntax.ArithmExp:
			if !allowed && !plainArithmetic.MatchString(c.script[offset(node.Left)+len("$["):offset(node.Right)]) {
				c.unsupported(node)
			}
		case *syntax.ParamExp:
			if !allowed && !plainParameter(node) {
				c.unsupported(node)
			}
		case *syntax.Assign:
			if !allowed && node.Index != nil {
				c.unsupported(node)
			}
		case *syntax.ExtGlob:
			if !allowed {
				c.unsupported(node)
			}
		case *syntax.Redirect:
			if !allowed && !safeRedirect(node) {
				c.refuse(errors.New("strict mode refuses a redirect to a root path, or to one only the shell knows"))
			}
		}
		return true
	})
}

// safeRedirect reports whether redirect reads, or writes where the file
// programs strict mode allows may write too.
func safeRedirect(redirect *syntax.Redirect) bool {
	switch redirect.Op {
	case syntax.RdrIn, syntax.DplIn, syntax.Hdoc, syntax.DashHdoc, syntax.WordHdoc:
		return true
	}
	target, known := literalWord(redirect.Word)
	switch target {
	case "/dev/null", "/dev/stdout", "/dev/stderr":
		return true
	}
	return known && !strings.HasPrefix(target, "/")
}

// plainArithmetic matches arithmetic on numbers alone.
var plainArithmetic = regexp.MustCompile(`^[\s\d()+*/%<>=!&|^~?:,-]*$`)

// plainParameter reports whether expanding node only reads the variable it
// names, without evaluating a subscript, an offset, or the variable's value.
func plainParameter(node *syntax.ParamExp) bool {
	return !node.Excl && node.Index == nil && node.Slice == nil && node.Names == 0 &&
		(node.Exp == nil || node.Exp.Op != syntax.OtherParamOps)
}

func (c *scriptCheck) unsupported(node syntax.Node) {
	c.refuse(unsupportedSyntax(node))
}

func unsupportedSyntax(node syntax.Node) error {
	return fmt.Errorf("strict mode can't check the shell syntax at line %d, column %d", node.Pos().Line(), node.Pos().Col())
}

func (c *scriptCheck) blank(start, end int) {
	for i := start; i < end; i++ {
		c.unchecked[i], c.parseable[i] = ' ', ' '
	}
}

// commandSpan returns where s starts and ends in the script, with its redirects
// but without the separator after it or the text of its here-documents.
func commandSpan(s *syntax.Stmt) (start, end int) {
	start, end = offset(s.Pos()), offset(s.Pos())
	if s.Cmd != nil {
		end = offset(s.Cmd.End())
	}
	for _, redirect := range s.Redirs {
		end = max(end, offset(redirect.Word.End()))
	}
	return start, end
}

func offset(pos syntax.Pos) int {
	return int(pos.Offset()) // #nosec G115 -- an offset within an in-memory script
}

// validatePermissive only blocks obviously malicious patterns (current behavior)
func (cv *CommandValidator) validatePermissive(command string) error {
	// This maintains the current permissive behavior
	// Only the critical patterns are checked (already done above)
	return nil
}

// AddToWhitelist adds a command to the custom whitelist
func (cv *CommandValidator) AddToWhitelist(command string) {
	cv.customWhitelist[command] = true
}

// AddToBlacklist adds a command to the custom blacklist
func (cv *CommandValidator) AddToBlacklist(command string) {
	cv.customBlacklist[command] = true
}

// SetSecurityLevel changes the security level
func (cv *CommandValidator) SetSecurityLevel(level SecurityLevel) {
	if cv.orgPolicy != nil {
		if minimum, err := parseSecurityLevel(cv.orgPolicy.Security.MinimumLevel); cv.orgPolicy.Security.MinimumLevel != "" && err == nil && level > minimum {
			cv.logger("WARNING: organization policy %s %s clamped user security level %s to required minimum %s", cv.orgPolicy.DisplayName(), cv.orgPolicy.Version, securityLevelName(level), securityLevelName(minimum))
			level = minimum
		}
	}
	cv.level = level
}

// GetSecurityLevel returns the current security level
func (cv *CommandValidator) GetSecurityLevel() SecurityLevel {
	return cv.level
}

// LoadSecurityConfig loads security configuration from YAML file
func LoadSecurityConfig(configPath string) (*SecurityConfig, error) {
	data, err := configoverlay.ReadFile(configPath)
	if err != nil {
		if os.IsNotExist(err) {
			// Return default config if file doesn't exist
			return &SecurityConfig{
				Level:                SecurityLevelModerate,
				GlobalOverrides:      []SecurityOverride{},
				AppSpecificOverrides: make(map[string][]SecurityOverride),
				EnterpriseMode:       false,
				WarnOnOverrides:      true,
			}, nil
		}
		return nil, fmt.Errorf("failed to read security config file: %w", err)
	}

	var config SecurityConfig
	if err := yaml.Unmarshal(data, &config); err != nil {
		return nil, fmt.Errorf("failed to parse security config YAML: %w", err)
	}

	// Initialize map if nil
	if config.AppSpecificOverrides == nil {
		config.AppSpecificOverrides = make(map[string][]SecurityOverride)
	}

	// Validate configuration
	if err := validateSecurityConfig(&config); err != nil {
		return nil, fmt.Errorf("invalid security configuration: %w", err)
	}

	return &config, nil
}

// UserSecurityConfigPath returns the one user file the command policy reads.
func UserSecurityConfigPath(homeDir string) string {
	return filepath.Join(devexpaths.ForHome(homeDir).Config, "security.yaml")
}

// LoadSecurityConfigFromDefaults loads security config from standard locations
func LoadSecurityConfigFromDefaults(homeDir string) (*SecurityConfig, error) {
	paths := devexpaths.ForHome(homeDir)
	// Try user override first
	userConfigPath := UserSecurityConfigPath(homeDir)
	if _, err := configoverlay.Stat(userConfigPath); err == nil {
		return LoadSecurityConfig(userConfigPath)
	}

	// Try system default
	systemConfigPath := filepath.Join(paths.Defaults(), "security.yaml")
	if _, err := configoverlay.Stat(systemConfigPath); err == nil {
		return LoadSecurityConfig(systemConfigPath)
	}

	// Return default config if no files found
	return &SecurityConfig{
		Level:                SecurityLevelModerate,
		GlobalOverrides:      []SecurityOverride{},
		AppSpecificOverrides: make(map[string][]SecurityOverride),
		EnterpriseMode:       false,
		WarnOnOverrides:      true,
	}, nil
}

// SaveSecurityConfig saves security configuration to YAML file
func SaveSecurityConfig(config *SecurityConfig, configPath string) error {
	// Ensure directory exists
	dir := filepath.Dir(configPath)
	if err := os.MkdirAll(dir, 0750); err != nil {
		return fmt.Errorf("failed to create config directory: %w", err)
	}

	data, err := yaml.Marshal(config)
	if err != nil {
		return fmt.Errorf("failed to marshal security config: %w", err)
	}

	if err := os.WriteFile(configPath, data, 0600); err != nil {
		return fmt.Errorf("failed to write security config file: %w", err)
	}

	return nil
}

// validateSecurityConfig validates the security configuration
func validateSecurityConfig(config *SecurityConfig) error {
	// Validate security level
	if config.Level < SecurityLevelStrict || config.Level > SecurityLevelEnterprise {
		return fmt.Errorf("invalid security level: %d", config.Level)
	}

	// Validate global overrides
	for i, override := range config.GlobalOverrides {
		if err := validateSecurityOverride(override); err != nil {
			return fmt.Errorf("invalid global override %d: %w", i, err)
		}
	}

	// Validate app-specific overrides
	for appName, overrides := range config.AppSpecificOverrides {
		if appName == "" {
			return fmt.Errorf("app name cannot be empty")
		}
		for i, override := range overrides {
			if err := validateSecurityOverride(override); err != nil {
				return fmt.Errorf("invalid override %d for app %s: %w", i, appName, err)
			}
		}
	}

	return nil
}

// validateSecurityOverride validates a single security override
func validateSecurityOverride(override SecurityOverride) error {
	// Validate rule type
	validRuleTypes := []SecurityRuleType{
		RuleTypeDangerousCommand,
		RuleTypeUnknownExecutable,
		RuleTypeCommandInjection,
		RuleTypePrivilegeEscalation,
		RuleTypeNetworkAccess,
		RuleTypeFileSystemAccess,
	}

	isValidRuleType := false
	for _, validType := range validRuleTypes {
		if override.RuleType == validType {
			isValidRuleType = true
			break
		}
	}
	if !isValidRuleType {
		return fmt.Errorf("invalid rule type: %s", override.RuleType)
	}

	// Validate pattern is a valid regex
	if override.Pattern == "" {
		return fmt.Errorf("pattern cannot be empty")
	}
	if _, err := regexp.Compile(override.Pattern); err != nil {
		return fmt.Errorf("invalid regex pattern '%s': %w", override.Pattern, err)
	}

	// Reason should be provided for security transparency
	if override.Reason == "" {
		return fmt.Errorf("reason must be provided for security override")
	}

	return nil
}

// NewCommandValidatorFromConfig creates a validator from a configuration file
func NewCommandValidatorFromConfig(configPath string) (*CommandValidator, error) {
	config, err := LoadSecurityConfig(configPath)
	if err != nil {
		return nil, err
	}

	return NewCommandValidatorWithConfig(config.Level, config), nil
}

// NewCommandValidatorFromDefaults creates a validator using default config locations
func NewCommandValidatorFromDefaults(homeDir string) (*CommandValidator, error) {
	config, err := LoadSecurityConfigFromDefaults(homeDir)
	if err != nil {
		return nil, err
	}

	return NewCommandValidatorWithConfig(config.Level, config), nil
}
