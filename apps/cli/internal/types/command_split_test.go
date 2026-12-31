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

	DescribeTable("leaves the command's own words out of a syntax error",
		func(command, wantMsg string) {
			_, err := types.SplitCommand(command)
			Expect(err).To(MatchError(And(ContainSubstring(wantMsg), Not(ContainSubstring("hunter2")))))
		},
		Entry("expansion operator", "tool --token=${x@hunter2}", "invalid @ expansion operator `…`"),
		Entry("test operator", "[[ a hunter2 b ]]", "not a valid test operator: `…`"),
		Entry("shell keyword", "fi", "`fi` can only be used to end an `if`"),
		Entry("operator", "echo a )", "encountered `)`"),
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
		for _, cmd := range []string{
			`sudo docker run app:1`,
			`"sudo" docker run app:1`,
			`'sudo' docker run app:1`,
			"sudo\tdocker run app:1",
			"sudo \\\n docker run app:1",
			"su\\\ndo docker run app:1",
			`echo hi | 'sudo' tee /tmp/x`,
			`Sudo.exe -v`,
			`echo hi && "C:\Program Files\sudo.exe" tee x`,
		} {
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

	It("detects sudo inside shell scripts, eval, here-docs, substitutions, and assignments", func() {
		for _, cmd := range []string{
			`bash -c 'sudo apt-get update'`,
			`sh -c 'sudo apt-get update'`,
			`dash -c 'sudo apt-get update'`,
			`zsh -c 'sudo apt-get update'`,
			`ksh -c 'sudo apt-get update'`,
			`bash -lc 'sudo apt-get update'`,
			`sh -ec 'sudo apt-get update'`,
			`bash -euo pipefail -c 'sudo apt-get update'`,
			`bash --norc -c 'sudo apt-get update'`,
			`bash -c -- 'sudo apt-get update'`,
			`/bin/bash -c 'sudo apt-get update'`,
			`/usr/bin/zsh -lc 'sudo apt-get update'`,
			`env bash -c 'sudo apt-get update'`,
			`env -i PATH=/usr/bin /bin/sh -ec 'sudo apt-get update'`,
			`timeout 30 bash -c 'sudo apt-get update'`,
			`echo a | xargs -I {} bash -c 'sudo rm "$1"' _ {}`,
			`bash -c "sudo $PKG"`,
			`eval "sudo apt-get update"`,
			`eval 'sudo' 'apt-get' 'update'`,
			`eval -- "sudo apt-get update"`,
			`builtin eval "sudo apt-get update"`,
			`command eval "sudo apt-get update"`,
			`bash -c 'sh -c "sudo apt-get update"'`,
			`eval "bash -c 'sudo apt-get update'"`,
			"bash <<EOF\nsudo apt-get update\nEOF",
			"bash <<'EOF'\nsudo apt-get update\nEOF",
			"sh <<-EOF\n\tsudo apt-get update\nEOF",
			"bash -s -- arg <<EOF\nsudo $PKG\nEOF",
			"env /bin/bash <<'EOF'\nsudo id\nEOF",
			`bash <<< 'sudo apt-get update'`,
			`zsh <<< "sudo $PKG"`,
			`echo $(sudo id)`,
			`echo "$(sudo id)"`,
			"echo `sudo id`",
			`X=$(sudo id)`,
			`echo "${FOO:-$(sudo id)}"`,
			`echo $(bash -c 'sudo id')`,
			`SUDO="sudo"; $SUDO apt-get update`,
			"if [ \"$(id -u)\" -ne 0 ]; then SUDO=\"sudo\"; fi\n$SUDO rm -f /x",
			`SUDO='sudo -E'; $SUDO make install`,
			`SUDO=/usr/bin/sudo; "$SUDO" id`,
			`export SUDO=sudo; ${SUDO} id`,
			`SUDO=(sudo -n); "${SUDO[@]}" id`,
			`run() { $SUDO "$@"; }; SUDO=sudo; run id`,
			`SUDO=sudo; env LANG=C $SUDO id`,
			`SUDO=sudo; bash -c "$SUDO id"`,
			`SUDO=sudo; eval "$SUDO id"`,
			`${SUDO:-sudo} id`,
			`eval "${SUDO:-sudo} id"`,
			"bash </dev/null <<EOF\nsudo id\nEOF",
			`env SUDO=sudo sh -c '$SUDO ls'`,
		} {
			split, err := types.SplitCommand(cmd)
			Expect(err).NotTo(HaveOccurred(), cmd)
			Expect(split.InvokesSudo).To(BeTrue(), cmd)
		}

		for _, cmd := range []string{
			`echo "sudo "`,
			`bash -c 'echo "sudo "'`,
			`bash -c 'echo "$0"' sudo`,
			`env -u sh echo sudo`,
			`bash script.sh`,
			`eval "echo 'sudo '"`,
			`eval "$(brew shellenv)"`,
			"cat <<EOF\nsudo apt-get update\nEOF",
			"bash <<'EOF'\necho 'sudo '\nEOF",
			`bash <<< 'echo sudo'`,
			"bash -c 'cat' <<EOF\nsudo x\nEOF",
			"bash script.sh <<EOF\nsudo x\nEOF",
			`echo $(echo "sudo ")`,
			`MSG="run sudo now"`,
			`MSG="sudoers"`,
			`SUDO=""`,
			`PREFIX="sudo-helper"`,
			`SUDO=/usr/bin/sudo`,
			`LABEL=sudo; printf '%s\n' "$LABEL"`,
			`LABEL=sudo; bash -c "echo $LABEL"`,
			`env LABEL=sudo printenv LABEL`,
			`env --unset=sudo printf ready`,
			`X=${LABEL:-sudo}`,
			"bash <<EOF </dev/null\nsudo id\nEOF",
		} {
			split, err := types.SplitCommand(cmd)
			Expect(err).NotTo(HaveOccurred(), cmd)
			Expect(split.InvokesSudo).To(BeFalse(), cmd)
		}

		// Past the nesting limit any mention of sudo counts.
		for script, want := range map[string]bool{"sudo id": true, "id": false} {
			for range 8 {
				script = `bash -c '` + strings.ReplaceAll(script, `'`, `'\''`) + `'`
			}
			split, err := types.SplitCommand(script)
			Expect(err).NotTo(HaveOccurred())
			Expect(split.InvokesSudo).To(Equal(want))
		}
	})

	It("counts any mention of sudo in a script that only bash accepts", func() {
		for _, cmd := range []string{"sudo apt-get update\ntrue;!", "SUDO.exe -v\ntrue;!", "bash -c 'sudo id\ntrue;!'"} {
			Expect(types.CommandInvokesSudo(cmd)).To(BeTrue(), cmd)
		}
		for _, cmd := range []string{"apt-get update\ntrue;!", "cat /etc/sudoers\ntrue;!", "bash -c 'id\ntrue;!'"} {
			Expect(types.CommandInvokesSudo(cmd)).To(BeFalse(), cmd)
		}
		_, err := types.SplitCommand("sudo apt-get update\ntrue;!")
		Expect(err).To(MatchError(types.ErrCommandSyntax))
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
