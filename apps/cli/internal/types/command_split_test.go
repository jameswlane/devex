package types_test

import (
	"io/fs"
	"os"
	"path/filepath"
	"strings"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"gopkg.in/yaml.v3"

	"github.com/jameswlane/devex/apps/cli/internal/types"
)

var _ = Describe("SplitCommand", func() {
	DescribeTable("splits literal quoted and escaped words like bash",
		func(command string, want []string) {
			split, err := types.SplitCommand(command)
			Expect(err).NotTo(HaveOccurred())
			Expect(split.NeedsShell).To(BeFalse())
			Expect(split.Words).To(Equal(want))
		},
		Entry("double-quoted phrase",
			`docker run -d --name web ghcr.io/corp/app:1 serve --port 80 "two words"`,
			[]string{"docker", "run", "-d", "--name", "web", "ghcr.io/corp/app:1", "serve", "--port", "80", "two words"}),
		Entry("single-quoted env assignment",
			`docker run -e 'GREETING=hi' ghcr.io/corp/app:1 serve`,
			[]string{"docker", "run", "-e", "GREETING=hi", "ghcr.io/corp/app:1", "serve"}),
		Entry("backslash-escaped space",
			`docker run ghcr.io/corp/app:1 two\ words`,
			[]string{"docker", "run", "ghcr.io/corp/app:1", "two words"}),
		Entry("adjacent mixed quotes",
			`echo foo"bar baz"'qux'`,
			[]string{"echo", "foobar bazqux"}),
		Entry("empty quoted argument",
			`echo "" ''`,
			[]string{"echo", "", ""}),
		Entry("double-quoted literal Windows backslashes",
			`deb "C:\Program Files\archive.deb"`,
			[]string{"deb", `C:\Program Files\archive.deb`}),
		Entry("double-quoted escaped specials",
			`echo "a\"b\\c\$d\`+"`"+`e"`,
			[]string{"echo", `a"b\c$d` + "`" + `e`}),
		Entry("single-quoted dollar and backtick stay literal",
			"echo '$HOME' '`date`' '$(id)'",
			[]string{"echo", "$HOME", "`date`", "$(id)"}),
		Entry("bare trailing dollar in double quotes stays literal",
			`echo "price is 5$"`,
			[]string{"echo", "price is 5$"}),
		Entry("shell operators inside quotes stay literal",
			`docker run app:1 serve "a | b" 'c && d' "e; f" "g > h"`,
			[]string{"docker", "run", "app:1", "serve", "a | b", "c && d", "e; f", "g > h"}),
		Entry("globs and tilde inside quotes stay literal",
			`echo "*.go" '~' "a[0-9]" '{a,b}'`,
			[]string{"echo", "*.go", "~", "a[0-9]", "{a,b}"}),
		Entry("Go template braces without comma or range stay literal",
			`docker inspect --format {{.State.Status}} web`,
			[]string{"docker", "inspect", "--format", "{{.State.Status}}", "web"}),
		Entry("tilde inside other words stays literal",
			`echo a~b --dir=~/x ./~ 'A=~/x'`,
			[]string{"echo", "a~b", "--dir=~/x", "./~", "A=~/x"}),
		Entry("trailing shell comment is ignored",
			`docker run -d app:1 # start container`,
			[]string{"docker", "run", "-d", "app:1"}),
		Entry("mid-word hash is not a comment",
			`echo foo#bar "#baz"`,
			[]string{"echo", "foo#bar", "#baz"}),
		Entry("backslash-newline line continuation",
			"docker run \\\n -d app:1",
			[]string{"docker", "run", "-d", "app:1"}),
		Entry("line continuation after an escaped backslash",
			"echo \\\\\\\nb",
			[]string{"echo", `\b`}),
		Entry("quoted newline stays one word",
			"echo \"line1\nline2\"",
			[]string{"echo", "line1\nline2"}),
	)

	DescribeTable("flags shell syntax that requires bash evaluation",
		func(command, reason string) {
			split, err := types.SplitCommand(command)
			Expect(err).NotTo(HaveOccurred())
			Expect(split.NeedsShell).To(BeTrue())
			Expect(split.Words).To(BeNil())
			Expect(split.ShellReason).To(ContainSubstring(reason))
		},
		Entry("unquoted variable expansion", `echo $HOME`, "variable expansion"),
		Entry("double-quoted variable expansion", `docker run app:1 serve "$GREETING"`, "variable expansion"),
		Entry("double-quoted braced variable", `echo "${USER}"`, "variable expansion"),
		Entry("unquoted command substitution", `echo $(id)`, "command substitution"),
		Entry("double-quoted command substitution", `echo "$(id)"`, "command substitution"),
		Entry("double-quoted backtick substitution", "echo \"`id`\"", "command substitution"),
		Entry("arithmetic expansion", `echo $((1+2))`, "arithmetic expansion"),
		Entry("ANSI-C quoting", `echo $'a\nb'`, "ANSI-C quoting"),
		Entry("locale quoting", `echo $"hello"`, "locale quoting"),
		Entry("star glob", `ls *.go`, "glob pattern"),
		Entry("question mark glob", `ls file?.txt`, "glob pattern"),
		Entry("bracket glob", `ls file[0-9].txt`, "glob pattern"),
		Entry("extglob", `ls +(a|b)`, "glob pattern"),
		Entry("brace expansion", `echo {a,b}`, "brace expansion"),
		Entry("tilde expansion", `ls ~/docs`, "tilde expansion"),
		Entry("tilde in an assignment argument", `docker run -e DATA=~/data app:1`, "tilde expansion"),
		Entry("tilde after a colon in an assignment argument", `env P=/bin:~/bin ls`, "tilde expansion"),
		Entry("leading env assignment", `FOO=bar env`, "environment assignment"),
		Entry("pipe operator", `echo hi | grep hi`, "pipe"),
		Entry("and list", `echo a && echo b`, "shell operator"),
		Entry("redirection", `echo hi > out.txt`, "redirection"),
		Entry("multiple lines", "echo a\necho b", "multiple commands"),
		Entry("background operator", `sleep 1 &`, "background operator"),
	)

	DescribeTable("returns a clear syntax error for malformed commands",
		func(command, wantMsg string) {
			_, err := types.SplitCommand(command)
			Expect(err).To(MatchError(types.ErrCommandSyntax))
			Expect(err.Error()).To(ContainSubstring(wantMsg))
		},
		Entry("unclosed double quote", `docker run app:1 "two words`, "unclosed quote"),
		Entry("unclosed single quote", `docker run -e 'GREETING=hi app:1`, "unclosed quote"),
		Entry("unclosed quote with pipe", `echo "unclosed | grep foo`, "unclosed quote"),
		Entry("unclosed quote after pipe", `echo hi | grep "unclosed`, "unclosed quote"),
		Entry("trailing backslash escape", `echo hello\`, "unterminated escape"),
		Entry("unclosed command substitution", `echo $(id`, "unterminated shell construct"),
		Entry("NUL byte", "echo a\x00b", "NUL byte"),
	)

	DescribeTable("refuses shell expansions in non-interactive docker install commands",
		func(command, wantMsg string) {
			_, err := types.ResolvePackageInstall("docker", command, nil, nil)
			Expect(err).To(MatchError(ContainSubstring(wantMsg)))
		},
		Entry("double-quoted variable", `docker run app:1 serve "$GREETING"`, "variable expansion"),
		Entry("double-quoted backtick", "docker run app:1 serve \"`id`\"", "command substitution"),
		Entry("unquoted glob star", `docker run app:1 ls *.txt`, "glob pattern"),
		Entry("unquoted glob brackets", `docker run app:1 ls file[0-9]`, "glob pattern"),
		Entry("unquoted tilde", `docker run -v ~/data:/data app:1`, "tilde expansion"),
		Entry("leading env assignment", `FOO=1 docker run app:1`, "environment assignment"),
		Entry("unclosed quote", `docker run app:1 "two words`, "unclosed quote"),
	)

	It("normalizes quoted words for validation while keeping metacharacter words quoted", func() {
		split, err := types.SplitCommand(`r"m" '-rf' '/'`)
		Expect(err).NotTo(HaveOccurred())
		Expect(split.Normalized).To(Equal("rm -rf /"))

		split, err = types.SplitCommand(`echo ok && r"m" -rf /`)
		Expect(err).NotTo(HaveOccurred())
		Expect(split.Normalized).To(Equal("echo ok && rm -rf /"))

		split, err = types.SplitCommand(`docker run app:1 serve --msg "hello;"`)
		Expect(err).NotTo(HaveOccurred())
		Expect(split.Normalized).To(Equal(`docker run app:1 serve --msg 'hello;'`))
	})

	It("detects sudo invocations regardless of quoting and ignores literal arguments", func() {
		for _, cmd := range []string{`sudo docker run app:1`, `"sudo" docker run app:1`, `echo hi | 'sudo' tee /tmp/x`, `Sudo.exe -v`, `echo hi && "C:\Program Files\sudo.exe" tee x`} {
			split, err := types.SplitCommand(cmd)
			Expect(err).NotTo(HaveOccurred())
			Expect(split.InvokesSudo).To(BeTrue(), cmd)
		}
		for _, cmd := range []string{`env -u X A=b sudo ls`, `timeout -k 5 10s sudo ls`, `nice -n 5 env sudo ls`, `echo x | xargs -I {} sudo rm {}`} {
			split, err := types.SplitCommand(cmd)
			Expect(err).NotTo(HaveOccurred())
			Expect(split.InvokesSudo).To(BeTrue(), cmd)
		}
		for _, cmd := range []string{`docker run app:1 echo "sudo "`, `env printf '%s\n' 'sudo'`, `timeout 5 echo sudo`} {
			split, err := types.SplitCommand(cmd)
			Expect(err).NotTo(HaveOccurred())
			Expect(split.InvokesSudo).To(BeFalse(), cmd)
		}
	})

	It("parses every install command in apps/cli/config without syntax errors", func() {
		configRoot := filepath.Join("..", "..", "config")
		checked := 0
		err := filepath.WalkDir(configRoot, func(path string, d fs.DirEntry, walkErr error) error {
			if walkErr != nil || d.IsDir() || filepath.Ext(path) != ".yaml" {
				return walkErr
			}
			rel, relErr := filepath.Rel(configRoot, path)
			Expect(relErr).NotTo(HaveOccurred())
			data, readErr := fs.ReadFile(os.DirFS(configRoot), filepath.ToSlash(rel))
			Expect(readErr).NotTo(HaveOccurred())

			var app types.CrossPlatformApp
			if yaml.Unmarshal(data, &app) == nil && len(app.Install) > 0 {
				for _, opt := range app.Install {
					cmd := strings.TrimSpace(opt.InstallCommand())
					if cmd == "" {
						continue
					}
					split, splitErr := types.SplitCommand(cmd)
					Expect(splitErr).NotTo(HaveOccurred(), "%s (%s): %q", rel, opt.Provider, cmd)
					if opt.Provider == "docker" {
						Expect(split.NeedsShell).To(BeFalse(), "%s: %q", rel, cmd)
						_, resolveErr := types.ResolvePackageInstall("docker", cmd, nil, nil)
						Expect(resolveErr).NotTo(HaveOccurred(), "%s: %q", rel, cmd)
					}
					checked++
				}
			}
			return nil
		})
		Expect(err).NotTo(HaveOccurred())
		Expect(checked).To(BeNumerically(">", 100))
	})
})
