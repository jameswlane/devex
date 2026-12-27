package commands_test

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"unicode"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"github.com/spf13/cobra"
	"github.com/spf13/pflag"

	"github.com/jameswlane/devex/apps/cli/internal/commands"
	"github.com/jameswlane/devex/apps/cli/internal/config"
)

const (
	docsRepoRoot = "../../../.."
	docsSiteDir  = "apps/docs/content/docs"
	docsHelpDir  = "apps/cli/internal/help/docs"
)

var (
	docsFence = regexp.MustCompile("^[\\s>]*(`{3,}|~{3,})(.*)$")
	// docsProgram finds devex as a program name: bare, or at the end of a path
	// such as "$WORK/devex" or .\devex.exe.
	docsProgram = regexp.MustCompile(`(^|[\s'"` + "`" + `(;|&=/\\])devex(?:\.exe)?(["']?)(?:\s+|$)`)
	// docsPathCommand matches the text before a path that is run as a program.
	docsPathCommand = regexp.MustCompile(`(^|[|;&(!:=-]|\b(sudo|exec|then|do|if|RUN))\s*["']?$`)
	docsOutputFlag  = regexp.MustCompile(`\s-[oO] $`)
	docsExecForm    = regexp.MustCompile(`\["devex",.*?\]`)
	docsPlaceholder = regexp.MustCompile(`^<[A-Za-z][^<>]*>`)
	docsTabKey      = regexp.MustCompile(`\S*<TAB>.*$`)
	docsLink        = regexp.MustCompile(`\]\(([^)\s]+)\)|href="([^"]+)"`)
	docsOtherSite   = regexp.MustCompile(`^([a-zA-Z][a-zA-Z0-9+.-]*:|//)`)
	docsInlineCode  = regexp.MustCompile("`[^`]*`")
	docsHeading     = regexp.MustCompile(`^\s*#{1,6}\s+(.+?)\s*$`)
	docsHeadingID   = regexp.MustCompile(`\s*\[#([^\]]+)\]$`)
	docsHeadingLink = regexp.MustCompile(`\[([^\]]*)\]\([^)]*\)`)
)

// docsPage is one Markdown page, split into its code block lines and the rest.
type docsPage struct {
	path string // relative to the repository root, with forward slashes
	code []docsLine
	text []docsLine
}

type docsLine struct {
	number  int
	content string
}

func readDocsPages(dir string) []docsPage {
	GinkgoHelper()
	var pages []docsPage
	root := filepath.Join(filepath.FromSlash(docsRepoRoot), filepath.FromSlash(dir))
	Expect(filepath.WalkDir(root, func(path string, entry fs.DirEntry, err error) error {
		if err != nil || !entry.Type().IsRegular() || !strings.HasPrefix(filepath.Ext(path), ".md") {
			return err
		}
		data, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		relative, err := filepath.Rel(root, path)
		if err != nil {
			return err
		}
		page := splitDocsPage(string(data))
		page.path = dir + "/" + filepath.ToSlash(relative)
		pages = append(pages, page)
		return nil
	})).To(Succeed())
	Expect(pages).NotTo(BeEmpty(), "no pages under %s", dir)
	return pages
}

func splitDocsPage(content string) docsPage {
	var page docsPage
	fence := ""
	joined := false
	quoted := 0
	for i, line := range strings.Split(content, "\n") {
		line = strings.TrimSuffix(line, "\r")
		if match := docsFence.FindStringSubmatch(line); match != nil {
			if fence == "" {
				fence, joined = match[1], false
				quoted = strings.Count(line[:strings.Index(line, fence)], ">")
				continue
			}
			if strings.HasPrefix(match[1], fence) && strings.TrimSpace(match[2]) == "" {
				fence, quoted = "", 0
				continue
			}
		}
		// A code block in a blockquote has > before each line.
		for range quoted {
			line = strings.TrimPrefix(strings.TrimLeft(line, " "), ">")
		}
		if fence == "" {
			page.text = append(page.text, docsLine{i + 1, line})
			continue
		}
		// Join a command continued with \ (or ` in PowerShell) into one line,
		// reported at the line it starts on.
		text, continued := strings.CutSuffix(line, `\`)
		if !continued {
			text, continued = strings.CutSuffix(line, " `")
		}
		if joined {
			page.code[len(page.code)-1].content += " " + strings.TrimSpace(text)
		} else {
			page.code = append(page.code, docsLine{i + 1, text})
		}
		joined = continued
	}
	return page
}

// docsWord is one argument of a documented command line.
type docsWord struct {
	text        string
	placeholder bool // stands for a value the reader fills in, such as <name>
}

type docsInvocation struct {
	words []docsWord
	// synopsis marks a usage line, which lists optional parts in brackets or
	// uses placeholders, so it isn't one complete command.
	synopsis bool
}

func (i docsInvocation) String() string {
	text := "devex"
	for _, word := range i.words {
		text += " " + word.text
	}
	return text
}

// docsInvocations returns every devex command on a line, wherever it stands:
// after sudo, in a pipe or $(...), in a YAML run: value, or quoted in a comment.
func docsInvocations(line string) []docsInvocation {
	var found []docsInvocation
	for _, form := range docsExecForm.FindAllString(line, -1) {
		var args []string
		if json.Unmarshal([]byte(form), &args) != nil {
			continue
		}
		var invocation docsInvocation
		for _, arg := range args[1:] {
			invocation.words = append(invocation.words, docsWord{text: arg})
		}
		found = append(found, invocation)
	}
	for _, match := range docsProgram.FindAllStringSubmatchIndex(line, -1) {
		before, closing := line[match[2]:match[3]], line[match[4]:match[5]]
		prefix := line[:match[3]]
		if before == "/" || before == `\` {
			// ~/.config/devex is a program only where a command may start.
			if !docsPathCommand.MatchString(prefix[:strings.LastIndexAny(prefix, " \t")+1]) {
				continue
			}
		} else if docsOutputFlag.MatchString(prefix) || (closing != "" && !docsPathCommand.MatchString(prefix)) {
			continue // a file name as in wget -O devex, or the quoted name "devex"
		}
		rest := line[match[1]:]
		// A path or a separator after the name means devex is itself an
		// argument, as in "sudo mv devex /usr/local/bin/".
		if rest != "" && (strings.ContainsRune("/~$.\\", rune(rest[0])) || strings.HasPrefix(rest, "-- ")) {
			continue
		}
		quote := byte(0)
		if closing == "" && before != "" && strings.Contains("'\"`", before) {
			quote = before[0]
		}
		found = append(found, parseDocsArguments(rest, quote))
	}
	return found
}

// parseDocsArguments splits the text after devex into arguments, up to the end
// of the command. quote is the quotation mark that encloses the whole command.
func parseDocsArguments(text string, quote byte) docsInvocation {
	var invocation docsInvocation
	var word strings.Builder
	started, placeholder, redirect := false, false, false
	flush := func() {
		if !started {
			return
		}
		if !redirect && strings.Trim(word.String(), ".…") != "" {
			invocation.words = append(invocation.words, docsWord{word.String(), placeholder})
		}
		word.Reset()
		started, placeholder, redirect = false, false, false
	}
	if tab := docsTabKey.FindStringIndex(text); tab != nil {
		text = text[:tab[0]] // completion examples stop where the reader presses Tab
	}
	if trimmed := strings.ReplaceAll(text, "[flags]", ""); trimmed != text {
		text, invocation.synopsis = trimmed, true
	}
	depth := 0
	for i := 0; i < len(text); i++ {
		char := text[i]
		switch {
		case char == quote && quote != 0:
			flush()
			return invocation
		case char == '\'' || char == '"':
			end := strings.IndexByte(text[i+1:], char)
			if end < 0 { // closes a quotation opened before devex
				flush()
				return invocation
			}
			word.WriteString(text[i+1 : i+1+end])
			started = true
			i += end + 1
		case char == ' ' || char == '\t':
			flush()
		case char == '#' && !started, char == ';', char == '&', char == ')', char == '`':
			flush()
			return invocation
		case char == '[':
			depth++
			invocation.synopsis = true
		case char == ']':
			depth--
		case char == '|':
			alternative := started && i+1 < len(text) && text[i+1] != ' ' && text[i+1] != '|'
			switch {
			case alternative: // table|json
				word.WriteByte(char)
			case depth > 0:
				flush()
			default:
				flush()
				return invocation
			}
		case strings.HasPrefix(text[i:], "$("):
			end := strings.IndexByte(text[i:], ')')
			if end < 0 {
				end = len(text) - i - 1
			}
			word.WriteString("value")
			started = true
			i += end
		case char == '<' && docsPlaceholder.MatchString(text[i:]):
			match := docsPlaceholder.FindString(text[i:])
			word.WriteString(match)
			started, placeholder, invocation.synopsis = true, true, true
			i += len(match) - 1
		case char == '<' || char == '>':
			if strings.Trim(word.String(), "0123456789") == "" { // 2>file
				word.Reset()
				started = false
			}
			flush()
			for i+1 < len(text) && (text[i+1] == '>' || text[i+1] == '&') {
				i++
			}
			redirect = true // the next word is a file
		default:
			word.WriteByte(char)
			started = true
		}
	}
	flush()
	return invocation
}

// check looks the command up in a fresh command tree and validates its flags
// and arguments the way Cobra does before it runs a command. Nothing runs.
func (i docsInvocation) check() error {
	root := commands.NewRootCmd("test", nil, config.CrossPlatformSettings{})
	root.InitDefaultHelpCmd()
	args := make([]string, 0, len(i.words))
	placeholders := map[string]bool{}
	for _, word := range i.words {
		args = append(args, word.text)
		if word.placeholder {
			placeholders[word.text] = true
		}
	}
	cmd, rest, err := root.Find(args)
	if err != nil {
		return err
	}
	// Report an unknown command rather than its flags, also with --help, where
	// Cobra prints the help of the command it did find and exits 0.
	if cmd.HasSubCommands() && len(rest) > 0 && !strings.HasPrefix(rest[0], "-") && !placeholders[rest[0]] {
		if err := cmd.ValidateArgs(rest[:1]); err != nil {
			return err
		}
	}
	cmd.InitDefaultHelpFlag()
	cmd.InitDefaultVersionFlag()
	if err := cmd.ParseFlags(rest); err != nil && !errors.Is(err, pflag.ErrHelp) {
		return err
	}
	if help, _ := cmd.Flags().GetBool("help"); help {
		return nil
	}
	positional := cmd.Flags().Args()
	if cmd.DisableFlagParsing {
		positional = rest
	}
	if cmd.HasSubCommands() && len(positional) > 0 && placeholders[positional[0]] {
		return nil // devex config <subcommand>
	}
	for n, arg := range positional {
		if placeholders[arg] && len(cmd.ValidArgs) > 0 {
			positional[n], _, _ = strings.Cut(cmd.ValidArgs[0], "\t") // devex completion <shell>
		}
	}
	if err := cmd.ValidateArgs(positional); err != nil && !errors.Is(err, pflag.ErrHelp) {
		return err
	}
	if err := checkDocsUsage(cmd, positional); err != nil {
		return err
	}
	if i.synopsis {
		return nil
	}
	if err := cmd.ValidateRequiredFlags(); err != nil {
		return err
	}
	return cmd.ValidateFlagGroups()
}

// checkDocsUsage rejects arguments that a command without an argument validator
// ignores, such as "devex status docker". Its usage line says how many it takes.
func checkDocsUsage(cmd *cobra.Command, positional []string) error {
	if cmd.Args != nil || cmd.HasSubCommands() || strings.Contains(cmd.Use, "...") {
		return nil
	}
	if cmd.Name() == "help" { // devex help config show
		if _, rest, err := cmd.Root().Find(positional); err == nil && len(rest) == 0 {
			return nil
		}
	}
	if accepted := len(strings.Fields(cmd.Use)) - 1; len(positional) > accepted {
		return fmt.Errorf("%q takes %d argument(s), not %q", cmd.CommandPath(), accepted, positional)
	}
	if len(positional) > 0 && len(cmd.ValidArgs) > 0 && !slices.Contains(cmd.ValidArgs, positional[0]) {
		return fmt.Errorf("%q takes one of %q, not %q", cmd.CommandPath(), cmd.ValidArgs, positional[0])
	}
	return nil
}

// docsAnchors returns the heading ids the docs site generates for a page
// (fumadocs uses github-slugger).
func docsAnchors(page docsPage) map[string]bool {
	anchors := map[string]bool{}
	for _, line := range page.text {
		match := docsHeading.FindStringSubmatch(line.content)
		if match == nil {
			continue
		}
		if id := docsHeadingID.FindStringSubmatch(match[1]); id != nil {
			anchors[id[1]] = true // ## Heading [#id]
			continue
		}
		text := docsHeadingLink.ReplaceAllString(match[1], "$1")
		slug := strings.Map(func(r rune) rune {
			switch {
			case unicode.IsLetter(r), unicode.IsNumber(r), unicode.IsMark(r), r == '-', r == '_':
				return unicode.ToLower(r)
			case r == ' ':
				return '-'
			}
			return -1
		}, text)
		id := slug
		for n := 1; anchors[id]; n++ {
			id = fmt.Sprintf("%s-%d", slug, n)
		}
		anchors[id] = true
	}
	return anchors
}

var _ = Describe("Documentation", func() {
	It("shows only devex commands and flags that exist", func() {
		// Parsing sets flags that viper reads; bind it to unset ones again.
		DeferCleanup(func() { commands.NewRootCmd("test", nil, config.CrossPlatformSettings{}) })

		var misses []string
		for _, dir := range []string{docsSiteDir, docsHelpDir} {
			checked := 0
			for _, page := range readDocsPages(dir) {
				for _, line := range page.code {
					for _, invocation := range docsInvocations(line.content) {
						checked++
						if err := invocation.check(); err != nil {
							reason, _, _ := strings.Cut(err.Error(), "\n")
							misses = append(misses, fmt.Sprintf("%s:%d: %s: %s", page.path, line.number, invocation, reason))
						}
					}
				}
			}
			Expect(checked).To(BeNumerically(">", 100), "found too few devex commands under %s", dir)
		}
		if len(misses) > 0 {
			Fail(fmt.Sprintf("%d documented devex commands don't exist:\n%s", len(misses), strings.Join(misses, "\n")))
		}
	})

	It("links only to pages and headings that exist", func() {
		// A page is named by its path without the extension or /index.
		name := func(page string) string {
			return strings.TrimSuffix(strings.TrimSuffix(page, path.Ext(page)), "/index")
		}
		pages := slices.Concat(readDocsPages(docsSiteDir), readDocsPages(docsHelpDir))
		anchors := map[string]map[string]bool{}
		for _, page := range pages {
			anchors[name(page.path)] = docsAnchors(page)
		}

		var misses []string
		checked := 0
		for _, page := range pages {
			for _, line := range page.text {
				for _, match := range docsLink.FindAllStringSubmatch(docsInlineCode.ReplaceAllString(line.content, "code"), -1) {
					link := match[1] + match[2]
					if docsOtherSite.MatchString(link) {
						continue // another site
					}
					checked++
					target, heading, _ := strings.Cut(link, "#")
					switch {
					case target == "":
						target = name(page.path)
					case strings.HasPrefix(target, "/"):
						// The site is served from /; /docs/* redirects there.
						target = path.Join(docsSiteDir, strings.TrimPrefix(target, "/docs"))
					default:
						target = name(path.Join(path.Dir(page.path), target))
					}
					headings, ok := anchors[target]
					switch {
					case !ok:
						misses = append(misses, fmt.Sprintf("%s:%d: %s: no such page", page.path, line.number, link))
					case heading != "" && !headings[heading]:
						misses = append(misses, fmt.Sprintf("%s:%d: %s: no such heading", page.path, line.number, link))
					}
				}
			}
		}
		Expect(checked).To(BeNumerically(">", 50), "found too few links")
		if len(misses) > 0 {
			Fail(fmt.Sprintf("%d documentation links are broken:\n%s", len(misses), strings.Join(misses, "\n")))
		}
	})

	DescribeTable("finds the devex commands on a line",
		func(line string, expected ...string) {
			invocations := docsInvocations(line)
			found := make([]string, 0, len(invocations))
			for _, invocation := range invocations {
				found = append(found, invocation.String())
			}
			if len(expected) == 0 {
				Expect(found).To(BeEmpty())
				return
			}
			Expect(found).To(Equal(expected))
		},
		Entry("plain, with a comment", `devex install docker  # not --this`, "devex install docker"),
		Entry("environment, sudo and a chain", `X=1 sudo devex update && devex status; true`, "devex update", "devex status"),
		Entry("pipes and redirects", `devex status --format json 2>/dev/null | jq . > out`, "devex status --format json"),
		Entry("command substitution", `x="$(devex paths)"`, "devex paths"),
		Entry("a quoted argument", `devex install --categories "Development Tools"`, "devex install --categories Development Tools"),
		Entry("inside a quoted script", `sh 'devex install --categories "Databases" --offline'`, "devex install --categories Databases --offline"),
		Entry("quoted in a message", `# Run 'devex recovery check' to diagnose`, "devex recovery check"),
		Entry("a redirect to a quoted file", `devex inventory > "inventory-$(date +%F).json" --check`, "devex inventory --check"),
		Entry("a YAML step", `- run: devex install git`, "devex install git"),
		Entry("exec form", `CMD ["devex", "upgrade", "--non-interactive"]`, "devex upgrade --non-interactive"),
		Entry("a path", `"$WORK/devex" plugin list`, "devex plugin list"),
		Entry("a quoted name", `"devex" plugin list`, "devex plugin list"),
		Entry("a Windows path", `.\devex.exe plugin list`, "devex plugin list"),
		Entry("a synopsis", `devex profile list [--format table|json] [flags]`, "devex profile list --format table|json"),
		Entry("a placeholder", `devex remote install <apps...> --host [user@]host`, "devex remote install <apps...> --host user@host"),
		Entry("Tab completion", `devex config edit app<TAB>`, "devex config edit"),
		Entry("devex as a file name", `sudo mv devex /usr/local/bin/`),
		Entry("devex as an output file", `wget -O ~/.local/bin/devex https://example.com && wget -O devex https://example.com`),
		Entry("devex in a volume", `docker run -v $HOME/.config/devex:/root/.config/devex -v x image`),
		Entry("devex as a directory", `chmod 755 ~/.config/devex ~/.cache/devex-old`),
		Entry("devex as a server name", `claude mcp add devex -- devex mcp serve`, "devex mcp serve"),
	)

	It("reads code blocks inside blockquotes", func() {
		page := splitDocsPage("> ```bash\n> \"devex\" config show \\\n>   --bogus\n> ```\ntext > more")
		Expect(page.code).To(HaveLen(1))
		Expect(page.text).To(Equal([]docsLine{{5, "text > more"}}))
		Expect(docsInvocations(page.code[0].content)[0].check()).To(MatchError(ContainSubstring("unknown flag: --bogus")))
	})

	It("accepts help for a nested command", func() {
		Expect(docsInvocations("devex help config show")[0].check()).To(Succeed())
		Expect(docsInvocations("devex help config bogus")[0].check()).NotTo(Succeed())
	})

	It("uses the id a heading sets itself", func() {
		Expect(docsAnchors(splitDocsPage("## Commands [#cli-commands]"))).To(HaveKey("cli-commands"))
	})

	DescribeTable("rejects a command that doesn't exist",
		func(line, reason string) {
			invocations := docsInvocations(line)
			Expect(invocations).To(HaveLen(1))
			Expect(invocations[0].check()).To(MatchError(ContainSubstring(reason)))
		},
		Entry("unknown command", `devex bogus`, `unknown command "bogus" for "devex"`),
		Entry("unknown subcommand", `devex config bogus`, `unknown command "bogus" for "devex config"`),
		Entry("unknown subcommand with --help", `devex config bogus --help`, `unknown command "bogus" for "devex config"`),
		Entry("unknown flag", `devex install --bogus`, "unknown flag: --bogus"),
		Entry("unknown shorthand", `devex install -Z`, "unknown shorthand flag"),
		Entry("unknown flag in a synopsis", `devex install <app> [--bogus]`, "unknown flag: --bogus"),
		Entry("unexpected argument", `devex uninstall docker`, `unknown command "docker" for "devex uninstall"`),
		Entry("ignored argument", `devex status docker`, `"devex status" takes 0 argument(s)`),
		Entry("missing required flag", `devex template custom update my-stack`, `required flag(s) "version"`),
	)
})
