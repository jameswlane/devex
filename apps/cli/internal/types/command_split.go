package types

import (
	"errors"
	"fmt"
	"path"
	"regexp"
	"slices"
	"strings"
	"unicode"

	"mvdan.cc/sh/v3/syntax"
)

// ErrCommandSyntax reports malformed shell syntax in a command string, such as
// an unclosed quote or trailing escape.
var ErrCommandSyntax = errors.New("invalid command syntax")

// CommandSplit is the result of splitting a command string using bash syntax.
type CommandSplit struct {
	// Words holds the literal shell words when the command is a single simple
	// command without shell operators, redirections, assignments, or expansions.
	// It is nil when NeedsShell is true or when the command has no statements.
	Words []string
	// NeedsShell reports whether bash evaluation is required to match shell
	// behavior (operators, redirections, assignments, expansions, globs, tilde
	// expansion, brace expansion, multiple statements, or shell-only quoting).
	NeedsShell bool
	// ShellReason explains why NeedsShell is true, for error messages.
	ShellReason string
	// InvokesSudo reports whether any command in the parsed script invokes sudo.
	InvokesSudo bool
	// Normalized is the command with static-literal words unquoted when safe,
	// so command validation sees the words that run alongside the raw text.
	Normalized string
	// SourceWords holds the words of the first simple command even when bash has
	// to run it, such as the docker run of "docker run app:1 && echo ready". A
	// word that needs an expansion keeps its source text.
	SourceWords []string
	// FirstWordEnd is the byte offset right after the first of SourceWords, or 0
	// without them.
	FirstWordEnd int
}

// SplitCommand parses command using bash syntax and extracts its literal words
// when direct execution matches a shell identically. Syntax errors such as
// unclosed quotes or a trailing escape return an error wrapping ErrCommandSyntax.
func SplitCommand(command string) (CommandSplit, error) {
	if strings.ContainsRune(command, 0) {
		return CommandSplit{}, fmt.Errorf("%w: NUL byte in command", ErrCommandSyntax)
	}

	parser := syntax.NewParser(syntax.Variant(syntax.LangBash))
	file, err := parser.Parse(strings.NewReader(command), "")
	if err != nil {
		return CommandSplit{}, formatCommandSyntaxError(err)
	}
	if err := checkTrailingEscape(file); err != nil {
		return CommandSplit{}, err
	}
	if len(file.Stmts) == 0 {
		return CommandSplit{}, nil
	}

	result := CommandSplit{
		InvokesSudo: sudoScan{vars: map[string]bool{}}.script(file),
		Normalized:  normalizeScriptWords(command, file),
	}
	result.SourceWords, result.FirstWordEnd = sourceWords(command, file.Stmts)

	if strings.Contains(command, "\r") {
		result.NeedsShell = true
		result.ShellReason = "carriage return"
		return result, nil
	}
	if len(file.Stmts) != 1 {
		result.NeedsShell = true
		result.ShellReason = "multiple commands"
		return result, nil
	}

	stmt := file.Stmts[0]
	if reason := statementShellReason(stmt); reason != "" {
		result.NeedsShell = true
		result.ShellReason = reason
		return result, nil
	}

	call, ok := stmt.Cmd.(*syntax.CallExpr)
	if !ok {
		result.NeedsShell = true
		result.ShellReason = commandShellReason(stmt.Cmd)
		return result, nil
	}
	if len(call.Assigns) > 0 {
		result.NeedsShell = true
		result.ShellReason = "environment assignment"
		return result, nil
	}
	if len(call.Args) == 0 {
		result.NeedsShell = true
		result.ShellReason = "shell syntax"
		return result, nil
	}

	words := make([]string, 0, len(call.Args))
	for _, arg := range call.Args {
		if syntax.SplitBraces(arg) {
			result.NeedsShell = true
			result.ShellReason = "brace expansion"
			return result, nil
		}
		word, reason := evalCommandWord(arg)
		if reason != "" {
			result.NeedsShell = true
			result.ShellReason = reason
			return result, nil
		}
		words = append(words, word)
	}

	result.Words = words
	return result, nil
}

// sudoWord finds sudo in text that doesn't parse.
var sudoWord = regexp.MustCompile(`(?i)\bsudo\b`)

// CommandInvokesSudo reports whether command invokes sudo. Bash runs a few
// scripts that the parser refuses, so there any mention of sudo counts.
func CommandInvokesSudo(command string) bool {
	split, err := SplitCommand(command)
	if err != nil {
		return sudoWord.MatchString(command)
	}
	return split.InvokesSudo
}

// NormalizeCommand returns command with its literal words unquoted, so that text
// rules see the words that run: "r"m reads as rm. A command that doesn't parse
// is returned as it is.
func NormalizeCommand(command string) string {
	split, err := SplitCommand(command)
	if err != nil || split.Normalized == "" {
		return command
	}
	return split.Normalized
}

// sourceWords returns the words of the first simple command in a script, and
// where the first one ends.
func sourceWords(command string, stmts []*syntax.Stmt) ([]string, int) {
	first := stmts[0]
	for {
		list, ok := first.Cmd.(*syntax.BinaryCmd)
		if !ok {
			break
		}
		first = list.X
	}
	call, ok := first.Cmd.(*syntax.CallExpr)
	// The first word has to start the statement, without an assignment,
	// redirection or negation before it.
	if !ok || len(call.Args) == 0 || stmts[0].Pos() != call.Args[0].Pos() {
		return nil, 0
	}
	words := make([]string, 0, len(call.Args))
	for _, arg := range call.Args {
		word, static := evalStaticWord(arg)
		if !static {
			word = command[arg.Pos().Offset():arg.End().Offset()]
		}
		words = append(words, word)
	}
	return words, int(call.Args[0].End().Offset()) // #nosec G115 -- offset within in-memory command string
}

// quotedSource matches what the parser quotes in an error.
var quotedSource = regexp.MustCompile("`[^`]*`|\"(?:[^\"\\\\]|\\\\.)*\"")

// shellWords are the words a syntax error may name. Any other word comes from
// the command and can be a secret.
var shellWords = []string{
	"EOF", "Newline", "if", "then", "elif", "else", "fi", "for", "foreach", "end", "while", "until", "select",
	"do", "done", "case", "in", "esac", "function",
}

func formatCommandSyntaxError(err error) error {
	msg := quotedSource.ReplaceAllStringFunc(err.Error(), func(quoted string) string {
		word := quoted[1 : len(quoted)-1]
		isWord := strings.ContainsFunc(word, func(r rune) bool { return unicode.IsLetter(r) || unicode.IsDigit(r) })
		if isWord && !slices.Contains(shellWords, word) {
			return "`…`"
		}
		return quoted
	})
	if strings.Contains(msg, "without closing quote") {
		return fmt.Errorf("%w: unclosed quote in command (%s)", ErrCommandSyntax, msg)
	}
	if syntax.IsIncomplete(err) {
		return fmt.Errorf("%w: unterminated shell construct in command (%s)", ErrCommandSyntax, msg)
	}
	return fmt.Errorf("%w: %s", ErrCommandSyntax, msg)
}

// checkTrailingEscape rejects a trailing unescaped backslash in any unquoted
// literal, which mvdan.cc/sh/v3 parses as a literal ending with '\' at EOF.
func checkTrailingEscape(file *syntax.File) error {
	var found error
	syntax.Walk(file, func(node syntax.Node) bool {
		if found != nil {
			return false
		}
		switch n := node.(type) {
		case *syntax.SglQuoted, *syntax.DblQuoted:
			return false
		case *syntax.Redirect:
			if n.Hdoc != nil {
				return false
			}
		case *syntax.Lit:
			if hasOddTrailingBackslashes(n.Value) {
				found = fmt.Errorf("%w: unterminated escape at end of command", ErrCommandSyntax)
				return false
			}
		}
		return true
	})
	return found
}

func hasOddTrailingBackslashes(s string) bool {
	count := 0
	for i := len(s) - 1; i >= 0 && s[i] == '\\'; i-- {
		count++
	}
	return count%2 == 1
}

func statementShellReason(stmt *syntax.Stmt) string {
	switch {
	case stmt.Background:
		return "background operator"
	case stmt.Coprocess:
		return "coprocess"
	case stmt.Negated:
		return "negation"
	case len(stmt.Redirs) > 0:
		return "redirection"
	default:
		return ""
	}
}

func commandShellReason(cmd syntax.Command) string {
	if bin, ok := cmd.(*syntax.BinaryCmd); ok {
		if bin.Op == syntax.Pipe || bin.Op == syntax.PipeAll {
			return "pipe"
		}
		return "shell operator"
	}
	return "shell syntax"
}

// tildeExpands matches the unquoted start of a word in which bash expands a
// tilde: in front, or in an argument that looks like an assignment, after its
// first = or a later colon.
var tildeExpands = regexp.MustCompile(`^(~|[A-Za-z_][A-Za-z0-9_]*\+?=(.*:)?~)`)

// evalCommandWord evaluates a single command word when it contains only static
// literals and quotes. It returns a non-empty reason when shell expansion is
// needed.
func evalCommandWord(word *syntax.Word) (value string, reason string) {
	if len(word.Parts) > 0 {
		if lit, ok := word.Parts[0].(*syntax.Lit); ok && tildeExpands.MatchString(lit.Value) {
			return "", "tilde expansion"
		}
	}

	var b strings.Builder
	openBracket, bracketGlob := false, false
	bracketChars := 0
	for _, part := range word.Parts {
		switch p := part.(type) {
		case *syntax.Lit:
			escaped := false
			for _, r := range p.Value {
				if escaped {
					escaped = false
					if r == '\n' {
						continue // line continuation
					}
					b.WriteRune(r)
					if openBracket {
						bracketChars++
					}
					continue
				}
				if r == '\\' {
					escaped = true
					continue
				}
				switch r {
				case '*', '?':
					return "", "glob pattern"
				case '[':
					if !openBracket {
						openBracket = true
						bracketChars = 0
					} else {
						bracketChars++
					}
				case ']':
					if openBracket && bracketChars > 0 {
						bracketGlob = true
					} else if openBracket {
						bracketChars++
					}
				default:
					if openBracket {
						bracketChars++
					}
				}
				b.WriteRune(r)
			}
		case *syntax.SglQuoted:
			if p.Dollar {
				return "", "ANSI-C quoting"
			}
			b.WriteString(p.Value)
			if openBracket {
				bracketChars += len(p.Value)
			}
		case *syntax.DblQuoted:
			if p.Dollar {
				return "", "locale quoting"
			}
			text, r := evalDoubleQuoted(p)
			if r != "" {
				return "", r
			}
			b.WriteString(text)
			if openBracket {
				bracketChars += len(text)
			}
		case *syntax.ParamExp:
			return "", "variable expansion"
		case *syntax.CmdSubst:
			return "", "command substitution"
		case *syntax.ArithmExp:
			return "", "arithmetic expansion"
		case *syntax.ProcSubst:
			return "", "process substitution"
		case *syntax.ExtGlob:
			return "", "glob pattern"
		case *syntax.BraceExp:
			return "", "brace expansion"
		default:
			return "", "shell syntax"
		}
	}
	if bracketGlob {
		return "", "glob pattern"
	}
	return b.String(), ""
}

func evalDoubleQuoted(dq *syntax.DblQuoted) (string, string) {
	var b strings.Builder
	for _, part := range dq.Parts {
		switch p := part.(type) {
		case *syntax.Lit:
			b.WriteString(unescapeDoubleQuotedLit(p.Value))
		case *syntax.ParamExp:
			return "", "variable expansion"
		case *syntax.CmdSubst:
			return "", "command substitution"
		case *syntax.ArithmExp:
			return "", "arithmetic expansion"
		default:
			return "", "shell expansion"
		}
	}
	return b.String(), ""
}

// unescapeDoubleQuotedLit applies bash's double-quote escape rules: backslash
// escapes only '"', '\', '$', '`', and newline (already stripped by parser);
// all other backslashes remain literal.
func unescapeDoubleQuotedLit(s string) string {
	var b strings.Builder
	b.Grow(len(s))
	for i := 0; i < len(s); i++ {
		if s[i] == '\\' && i+1 < len(s) {
			switch s[i+1] {
			case '"', '\\', '$', '`':
				b.WriteByte(s[i+1])
				i++
				continue
			}
		}
		b.WriteByte(s[i])
	}
	return b.String()
}

// evalStaticWord resolves a word to its literal string if all parts are static
// literals or quotes (regardless of glob/tilde characters), for validation and
// sudo detection.
func evalStaticWord(word *syntax.Word) (string, bool) {
	var b strings.Builder
	for _, part := range word.Parts {
		switch p := part.(type) {
		case *syntax.Lit:
			escaped := false
			for _, r := range p.Value {
				if escaped {
					escaped = false
					if r == '\n' {
						continue // line continuation
					}
					b.WriteRune(r)
					continue
				}
				if r == '\\' {
					escaped = true
					continue
				}
				b.WriteRune(r)
			}
		case *syntax.SglQuoted:
			if p.Dollar {
				return "", false
			}
			b.WriteString(p.Value)
		case *syntax.DblQuoted:
			if p.Dollar {
				return "", false
			}
			text, reason := evalDoubleQuoted(p)
			if reason != "" {
				return "", false
			}
			b.WriteString(text)
		default:
			return "", false
		}
	}
	return b.String(), true
}

const maxSudoParseDepth = 5

// sudoScan looks for a command that runs sudo. vars are the variables that hold
// it, as in SUDO="sudo"; only using one as a command counts.
type sudoScan struct {
	vars  map[string]bool
	depth int
}

func (s sudoScan) script(file *syntax.File) bool {
	// A function can use a variable that is set further down.
	syntax.Walk(file, func(node syntax.Node) bool {
		if assign, ok := node.(*syntax.Assign); ok && assign.Name != nil && assignsSudo(assign) {
			s.vars[assign.Name.Value] = true
		}
		return true
	})
	found := false
	syntax.Walk(file, func(node syntax.Node) bool {
		if stmt, ok := node.(*syntax.Stmt); ok && !found {
			call, ok := stmt.Cmd.(*syntax.CallExpr)
			found = ok && s.call(call, stmt.Redirs)
		}
		return !found
	})
	return found
}

// commandRunners run the command that their own arguments name.
var commandRunners = []string{"command", "env", "exec", "ionice", "nice", "nohup", "setsid", "stdbuf", "time", "timeout", "xargs"}

// shellInterpreters accept inline scripts via -c, here-documents, or here-strings.
var shellInterpreters = []string{"sh", "bash", "dash", "zsh", "ksh"}

// runnerSetting matches a runner's own argument that isn't the command: a
// variable of env or a time limit.
var runnerSetting = regexp.MustCompile(`^([A-Za-z_][A-Za-z0-9_]*=|[0-9])`)

// commandName extracts the lowercase base executable name without a .exe suffix,
// handling both POSIX and Windows path separators.
func commandName(word string) string {
	return strings.TrimSuffix(path.Base(strings.ReplaceAll(strings.ToLower(word), `\`, "/")), ".exe")
}

func startsWithSudo(value string) bool {
	fields := strings.Fields(value)
	return len(fields) > 0 && commandName(fields[0]) == "sudo"
}

func assignsSudo(assign *syntax.Assign) bool {
	value := assign.Value
	if assign.Array != nil && len(assign.Array.Elems) > 0 {
		value = assign.Array.Elems[0].Value
	}
	return value != nil && startsWithSudo(evalScriptWord(value))
}

// expandsToSudo reports whether word starts with a variable that holds sudo.
func (s sudoScan) expandsToSudo(word *syntax.Word) bool {
	parts := word.Parts
	if quoted, ok := parts[0].(*syntax.DblQuoted); ok {
		parts = quoted.Parts
	}
	if len(parts) == 0 {
		return false
	}
	exp, ok := parts[0].(*syntax.ParamExp)
	return ok && (exp.Param != nil && s.vars[exp.Param.Value] || expansionText(exp) == "sudo")
}

func (s sudoScan) call(call *syntax.CallExpr, redirs []*syntax.Redirect) bool {
	afterOption := false
	for i, arg := range call.Args {
		word, _ := evalStaticWord(arg)
		if i > 0 && (strings.HasPrefix(word, "-") || runnerSetting.MatchString(word)) {
			if name, value, ok := strings.Cut(word, "="); ok && startsWithSudo(value) {
				s.vars[name] = true
			}
			afterOption = strings.HasPrefix(word, "-") && word != "--"
			continue
		}
		// Windows names it sudo.exe, in any case, and its paths use backslashes.
		name := commandName(word)
		if name == "sudo" || s.expandsToSudo(arg) {
			return true
		}
		if slices.Contains(shellInterpreters, name) {
			if s.shell(call.Args[i+1:], redirs) {
				return true
			}
			if !afterOption {
				return false
			}
			afterOption = false
			continue
		}
		if name == "eval" {
			if s.eval(call.Args[i+1:]) {
				return true
			}
			if !afterOption {
				return false
			}
			afterOption = false
			continue
		}
		// A word after an option can be its value, so the command can follow it.
		if !slices.Contains(commandRunners, name) && name != "builtin" && !afterOption {
			return false
		}
		afterOption = false
	}
	return false
}

func (s sudoScan) shell(args []*syntax.Word, redirs []*syntax.Redirect) bool {
	hasC := false
	hasS := false
	hasScriptFile := false
	skipNext := false
	endOpts := false
	for _, arg := range args {
		if skipNext {
			skipNext = false
			continue
		}
		if !endOpts {
			word, static := evalStaticWord(arg)
			if static && (word == "--" || word == "-") {
				endOpts = true
				continue
			}
			if static && strings.HasPrefix(word, "--") {
				if word == "--rcfile" || word == "--init-file" {
					skipNext = true
				}
				continue
			}
			if static && (strings.HasPrefix(word, "-") || strings.HasPrefix(word, "+")) && len(word) > 1 {
				flags := word[1:]
				if word[0] == '-' {
					if strings.ContainsRune(flags, 'c') {
						hasC = true
					}
					if strings.ContainsRune(flags, 's') {
						hasS = true
					}
				}
				if strings.HasSuffix(flags, "o") || strings.HasSuffix(flags, "O") {
					skipNext = true
				}
				continue
			}
		}
		if hasC {
			return s.nested(evalScriptWord(arg))
		}
		hasScriptFile = true
		break
	}
	if hasC || (hasScriptFile && !hasS) {
		return false
	}
	script := ""
	for _, redir := range redirs {
		if redir.N != nil && redir.N.Value != "0" {
			continue
		}
		// The last redirect of standard input is the one the shell reads.
		switch redir.Op {
		case syntax.Hdoc, syntax.DashHdoc:
			script = evalHdocWord(redir)
		case syntax.WordHdoc:
			script = evalScriptWord(redir.Word)
		case syntax.RdrIn, syntax.RdrInOut, syntax.DplIn:
			script = ""
		}
	}
	return s.nested(script)
}

func (s sudoScan) eval(args []*syntax.Word) bool {
	if len(args) == 0 {
		return false
	}
	if word, static := evalStaticWord(args[0]); static && word == "--" {
		args = args[1:]
	}
	if len(args) == 0 {
		return false
	}
	parts := make([]string, 0, len(args))
	for _, arg := range args {
		parts = append(parts, evalScriptWord(arg))
	}
	return s.nested(strings.Join(parts, " "))
}

func (s sudoScan) nested(script string) bool {
	if strings.TrimSpace(script) == "" || strings.ContainsRune(script, 0) {
		return false
	}
	if s.depth >= maxSudoParseDepth {
		return sudoWord.MatchString(script)
	}
	parser := syntax.NewParser(syntax.Variant(syntax.LangBash))
	file, err := parser.Parse(strings.NewReader(script), "")
	if err != nil {
		return sudoWord.MatchString(script)
	}
	return sudoScan{vars: s.vars, depth: s.depth + 1}.script(file)
}

// evalScriptWord converts a shell word into script text for nested sudo
// inspection. It keeps literal parts and variable names, and puts a placeholder
// for other expansions so that the script still parses.
func evalScriptWord(word *syntax.Word) string {
	var b strings.Builder
	for _, part := range word.Parts {
		switch p := part.(type) {
		case *syntax.Lit:
			writeUnescapedLit(&b, p.Value)
		case *syntax.SglQuoted:
			if !p.Dollar {
				b.WriteString(p.Value)
			}
		case *syntax.DblQuoted:
			if p.Dollar {
				continue
			}
			for _, dqPart := range p.Parts {
				switch dp := dqPart.(type) {
				case *syntax.Lit:
					b.WriteString(unescapeDoubleQuotedLit(dp.Value))
				default:
					b.WriteString(expansionText(dp))
				}
			}
		default:
			b.WriteString(expansionText(p))
		}
	}
	return b.String()
}

func expansionText(part syntax.WordPart) string {
	exp, ok := part.(*syntax.ParamExp)
	switch {
	case !ok || exp.Param == nil || exp.Excl || exp.Length:
		return "DEVEX_EXPANSION"
	case exp.Exp != nil && exp.Exp.Word != nil && startsWithSudo(evalScriptWord(exp.Exp.Word)):
		return "sudo" // the default in ${SUDO:-sudo}
	}
	return "${" + exp.Param.Value + "}"
}

func writeUnescapedLit(b *strings.Builder, s string) {
	escaped := false
	for _, r := range s {
		if escaped {
			escaped = false
			if r == '\n' {
				continue
			}
			b.WriteRune(r)
			continue
		}
		if r == '\\' {
			escaped = true
			continue
		}
		b.WriteRune(r)
	}
}

func isQuotedHdoc(delim *syntax.Word) bool {
	if delim == nil {
		return false
	}
	for _, part := range delim.Parts {
		switch p := part.(type) {
		case *syntax.SglQuoted, *syntax.DblQuoted:
			return true
		case *syntax.Lit:
			if strings.ContainsRune(p.Value, '\\') {
				return true
			}
		}
	}
	return false
}

func evalHdocWord(redir *syntax.Redirect) string {
	if redir.Hdoc == nil {
		return ""
	}
	quoted := isQuotedHdoc(redir.Word)
	var b strings.Builder
	for _, part := range redir.Hdoc.Parts {
		switch p := part.(type) {
		case *syntax.Lit:
			if quoted {
				b.WriteString(p.Value)
			} else {
				b.WriteString(unescapeHdocLit(p.Value))
			}
		default:
			b.WriteString(expansionText(p))
		}
	}
	return b.String()
}

func unescapeHdocLit(s string) string {
	var b strings.Builder
	b.Grow(len(s))
	for i := 0; i < len(s); i++ {
		if s[i] == '\\' && i+1 < len(s) {
			switch s[i+1] {
			case '\\', '$', '`':
				b.WriteByte(s[i+1])
				i++
				continue
			case '\n':
				i++
				continue
			}
		}
		b.WriteByte(s[i])
	}
	return b.String()
}

type wordReplacement struct {
	start, end int
	text       string
}

// normalizeScriptWords returns command with every static-literal word replaced
// by its canonical validation representation (bare when safe, single-quoted
// when it contains whitespace or shell metacharacters).
func normalizeScriptWords(command string, file *syntax.File) string {
	var replacements []wordReplacement
	syntax.Walk(file, func(node syntax.Node) bool {
		switch n := node.(type) {
		case *syntax.ParamExp, *syntax.ArithmExp:
			return false
		case *syntax.Word:
			val, ok := evalStaticWord(n)
			if !ok {
				return true
			}
			start := int(n.Pos().Offset()) // #nosec G115 -- offset within in-memory command string
			end := int(n.End().Offset())   // #nosec G115 -- offset within in-memory command string
			if start < 0 || end < start || end > len(command) {
				return false
			}
			formatted := formatWordForValidation(val)
			if formatted != command[start:end] {
				replacements = append(replacements, wordReplacement{start: start, end: end, text: formatted})
			}
			return false
		}
		return true
	})
	if len(replacements) == 0 {
		return command
	}
	var b strings.Builder
	cursor := 0
	for _, r := range replacements {
		if r.start < cursor {
			continue
		}
		b.WriteString(command[cursor:r.start])
		b.WriteString(r.text)
		cursor = r.end
	}
	b.WriteString(command[cursor:])
	return b.String()
}

func formatWordForValidation(word string) string {
	if word == "" || !isBareValidationWord(word) {
		return "'" + strings.ReplaceAll(word, "'", `'\''`) + "'"
	}
	return word
}

func isBareValidationWord(word string) bool {
	for _, r := range word {
		if unicode.IsSpace(r) || strings.ContainsRune(";|&<>()`$'\"\\*?[]{}#~", r) {
			return false
		}
	}
	return true
}
