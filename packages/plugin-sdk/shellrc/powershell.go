package shellrc

import (
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"unicode"

	"github.com/jameswlane/devex/packages/plugin-sdk/powershell"
)

// Dialect selects the startup file's quoting and conflict rules.
type Dialect struct{ ps bool }

// ForPath selects PowerShell only for .ps1 startup files.
func ForPath(path string) Dialect { return Dialect{ps: strings.EqualFold(filepath.Ext(path), ".ps1")} }

var (
	psFunction = regexp.MustCompile(`(?i)^function\s+(?:(?:global|script|local|private):)?([^\s{(]+)`)
	psAlias    = regexp.MustCompile(`(?i)^(?:set-alias|new-alias|sal|nal)\s+(?:.*?-name(?:\s+|:)|(?:-(?:force|passthru|confirm|whatif)(?::\S+)?\s+|-(?:option|scope|description|value)(?:\s+|:)(?:'[^']*'|"[^"]*"|\S+)\s+)*)['"]?([^\s'";]+)`)
	psEnv      = regexp.MustCompile(`(?i)^\$env:([\w-]+)\s*\+?=`)
	psPath     = regexp.MustCompile(`(?i)\$env:path\s*\+?=`)
	psHome     = regexp.MustCompile(`(?i)^(?:~|\$home|\$\{home\}|\$env:userprofile)(?:\\|$)`)
	psName     = regexp.MustCompile(`^[a-zA-Z0-9_.:%][a-zA-Z0-9_.:@%+-]*$`)
	psNumber   = regexp.MustCompile(`(?i)^(?:0x[\da-f]+|0b[01]+|(?:\d+\.?\d*|\.\d+)(?:e[+-]?\d+)?)(?:u?[ysln]?|d|un)?(?:[kmgtp]b)?$`)
	psInert    = regexp.MustCompile(`(?ms)@'[ \t\r]*\n.*?^'@|@"[ \t\r]*\n.*?^"@|<#.*?#>`) // here-strings and block comments
	psReserved = strings.Fields(`. : begin break class clean configuration continue data define do dynamicparam else end enum exit filter for foreach from function if parallel process return sequence switch throw trap try using var while workflow`)
)

const guardPrefix = `if (($env:PATH -split ';') -notcontains (`

// A previous alias can itself be named Remove-Item, Test-Path or Get-Item.
const management = `Microsoft.PowerShell.Management\`
const removeAlias = management + "Remove-Item -LiteralPath 'Alias:"
const checkAlias = "if ((" + management + "Test-Path -LiteralPath 'Alias:"

func psAliasName(line string) string {
	if strings.HasPrefix(line, removeAlias) || strings.HasPrefix(line, checkAlias) {
		_, line, _ = strings.Cut(line, " -Force -ErrorAction Ignore; ")
	}
	for _, pattern := range []*regexp.Regexp{psFunction, psAlias} {
		if m := pattern.FindStringSubmatch(line); m != nil {
			return m[1]
		}
	}
	return ""
}

// Key preserves literal paths, and the spaces inside quotes.
func (d Dialect) Key(line string) string {
	if !d.ps {
		return Key(line)
	}
	line = strings.TrimSpace(line)
	if psAliasName(line) != "" || strings.HasPrefix(line, guardPrefix) {
		return line
	}
	return squeeze(line)
}

// squeeze joins spaces that carry no meaning, which are those outside quotes.
func squeeze(line string) string {
	var out strings.Builder
	var quote rune
	var space, escaped bool
	for _, r := range line {
		if quote == 0 && !escaped && unicode.IsSpace(r) {
			space = true
			continue
		}
		if space {
			out.WriteByte(' ')
			space = false
		}
		out.WriteRune(r)
		kind := quoteKind(r)
		switch {
		case escaped:
			escaped = false
		case r == '`' && quote != '\'':
			escaped = true
		case quote == 0:
			quote = kind
		case quote == kind:
			quote = 0
		}
	}
	return out.String()
}

// quoteKind returns the plain form of a quote; PowerShell accepts curly ones too.
func quoteKind(r rune) rune {
	switch {
	case strings.ContainsRune("'‘’‚‛", r):
		return '\''
	case strings.ContainsRune("\"“”„", r):
		return '"'
	}
	return 0
}

func setting(line string) string {
	match := psEnv.FindStringSubmatch(line)
	if match == nil || strings.EqualFold(match[1], "path") || strings.EqualFold(match[1], "psmodulepath") {
		return ""
	}
	return strings.ToLower(match[1])
}

// IsAlias reports whether line defines an alias, or the function that stands in
// for one.
func (d Dialect) IsAlias(line string) bool {
	if d.ps {
		return psAliasName(strings.TrimSpace(line)) != ""
	}
	return aliasName(normalize(line)) != ""
}

// Conflicts reports existing user definitions in the selected dialect.
func (d Dialect) Conflicts(outside, entry string) bool {
	if !d.ps {
		return Conflicts(outside, entry)
	}
	entry = strings.TrimSpace(entry)
	if dir, ok := guardDir(entry); ok && d.HasPath(outside, dir) {
		return true
	}
	name, variable, key := psAliasName(entry), setting(entry), d.Key(entry)
	for _, line := range strings.Split(psInert.ReplaceAllString(outside, ""), "\n") {
		line = strings.TrimSpace(line)
		if d.Key(line) == key || (variable != "" && setting(line) == variable) || (name != "" && strings.EqualFold(psAliasName(line), name)) {
			return true
		}
	}
	return false
}

func psDir(dir string) (string, bool) {
	dir = strings.ReplaceAll(dir, "/", `\`)
	if len(dir) > 1 && !strings.HasSuffix(dir, `:\`) {
		dir = strings.TrimSuffix(dir, `\`)
	}
	if psHome.MatchString(dir) {
		return `\` + psHome.ReplaceAllString(dir, ""), true
	}
	return dir, false
}

func pathGuard(dir string) (string, error) {
	if strings.Contains(dir, ";") {
		return "", fmt.Errorf("PowerShell PATH directory cannot contain a semicolon")
	}
	literal, home := psDir(dir)
	prefix := ""
	if home {
		prefix = `$env:USERPROFILE + `
	}
	return guardPrefix + prefix + powershell.Quote(literal) + `)) { $env:PATH = ` + prefix + powershell.Quote(literal+";") + ` + $env:PATH }`, nil
}

func guardDir(line string) (string, bool) {
	rest, ok := strings.CutPrefix(line, guardPrefix)
	if !ok {
		return "", false
	}
	literal, ok := strings.CutPrefix(rest, `$env:USERPROFILE + `)
	prefix := ""
	if ok {
		prefix = "~"
	}
	part, _, ok := strings.Cut(literal, `')) { $env:PATH = `)
	return prefix + unquote(strings.TrimPrefix(part, "'")), ok
}

func unquote(text string) string {
	for _, q := range []string{"'", "‘", "’", "‚", "‛"} {
		text = strings.ReplaceAll(text, q+q, q)
	}
	return text
}

// psCode returns line without its comment, and which of its bytes are in a string.
func psCode(line string) (string, []bool) {
	quoted := make([]bool, len(line))
	var quote byte
	for i := 0; i < len(line); i++ {
		c := line[i]
		quoted[i] = quote != 0
		switch {
		case c == '`' && quote != '\'':
			if i++; i < len(line) {
				quoted[i] = true // the next character is escaped
			}
		case quote != 0:
			if c == quote {
				quote = 0
			}
		case c == '\'' || c == '"':
			quote = c
		case c == '#' && (i == 0 || strings.IndexByte(" \t;(){}|&", line[i-1]) >= 0):
			return line[:i], quoted
		}
	}
	return line, quoted
}

var homeInLine = regexp.MustCompile(`(?i)(?:\$home|\$\{home\}|\$env:userprofile|~)(?:\s*\+\s*['"])?\\`)

// HasPath matches whole directories in PATH assignments outside the managed block.
func (d Dialect) HasPath(content, dir string) bool {
	if !d.ps {
		return HasPath(content, dir)
	}
	// Preview callers can pass the bytes they read from disk directly.
	if strings.HasPrefix(content, utf16LE) || strings.HasPrefix(content, utf16BE) || strings.HasPrefix(content, utf8BOM) {
		f := rcFile{text: content, original: []byte(content)}
		if f.decode() != nil {
			return false
		}
		content = f.text
	}
	outside, _, err := split(content, nil)
	if err != nil {
		return false
	}
	home, _ := os.UserHomeDir()
	home = strings.ReplaceAll(home, "/", `\`)
	dir, relative := psDir(dir)
	if relative {
		dir = home + dir
	}
	pattern := regexp.MustCompile(`(?i)(?:^|[;'"=+]\s*)` + regexp.QuoteMeta(dir) + `\\?(?:\s*$|[;'"])`)
	for _, line := range strings.Split(psInert.ReplaceAllString(outside, ""), "\n") {
		line, quoted := psCode(strings.TrimSpace(line))
		matches := psPath.FindAllStringIndex(line, -1)
		i := slices.IndexFunc(matches, func(at []int) bool { return !quoted[at[0]] })
		if i < 0 {
			continue
		}
		// A condition before the assignment can name another directory.
		line = strings.ReplaceAll(unquote(line[matches[i][0]:]), "/", `\`)
		line = homeInLine.ReplaceAllStringFunc(line, func(string) string { return home + `\` })
		if pattern.MatchString(line) {
			return true
		}
	}
	return false
}

// PowerShellAlias defers parsing the configured command until invocation.
func PowerShellAlias(name, value string) (string, error) {
	if !psName.MatchString(name) || psNumber.MatchString(name) || slices.Contains(psReserved, strings.ToLower(name)) {
		return "", fmt.Errorf("PowerShell cannot call alias %q", name)
	}
	if strings.TrimSpace(value) == "" || strings.ContainsAny(value, "\r\n\x00") {
		return "", fmt.Errorf("alias %q needs a single-line command", name)
	}
	value = strings.TrimSpace(value)
	var setup string
	if strings.Trim(name, ".") != "" {
		setup = removeAlias + name + "' -Force -ErrorAction Ignore; "
	}
	word := value
	if end := strings.IndexAny(value, " \t;|&(){}<>"); end >= 0 {
		word = value[:end]
	}
	if strings.EqualFold(word, name) {
		// Keep the builtin's target across repeated loads, after replacing it. A
		// function, such as mkdir, is kept as its code: the name may be ours now.
		target := powershell.Quote(name)
		if setup != "" {
			variable := "DevExAlias_" + name
			ref := "${global:" + variable + "}"
			test, get := management+"Test-Path -LiteralPath ", management+"Get-Item -LiteralPath "
			setup = checkAlias + name + "') -or !(" + test + "'Variable:" + variable + "')) { " + ref + " = '" + name + "'; " +
				"if (" + test + "'Alias:" + name + "') { " + ref + " = (" + get + "'Alias:" + name + "').Definition }; " +
				"if (" + test + "\"Function:" + ref + "\") { " + ref + " = (" + get + "\"Function:" + ref + "\").ScriptBlock } }; " + setup
			target = ref
		}
		// Get-Command misses a shadowed, not-yet-imported cmdlet in both editions.
		command := "$ExecutionContext.SessionState.InvokeCommand.GetCommand(" + target + ", 'Application,Cmdlet,ExternalScript')"
		if setup != "" {
			command = "$(if (" + target + " -is [scriptblock]) { " + target + " } else { " + command + " })"
		}
		value = "& (" + command + ")" + value[len(word):]
	}
	return setup + "function " + name + " { & ([scriptblock]::Create(" + powershell.Quote(value+" @args") + ")) @args }", nil
}
