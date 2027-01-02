package shellrc_test

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"syscall"
	"testing"

	rc "github.com/jameswlane/devex/packages/plugin-sdk/shellrc"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

func TestShellRC(t *testing.T) { RegisterFailHandler(Fail); RunSpecs(t, "Managed shell rc") }

var _ = Describe("Managed shell rc", func() {
	var path string
	BeforeEach(func() { path = filepath.Join(GinkgoT().TempDir(), ".bashrc") })
	read := func() string { data, err := os.ReadFile(path); Expect(err).NotTo(HaveOccurred()); return string(data) }
	It("reports whether a file holds only a well-formed managed block", func() {
		_, err := rc.Apply(path, []string{"export A=1"})
		Expect(err).NotTo(HaveOccurred())
		Expect(rc.OnlyBlock(path)).To(BeTrue())
		Expect(os.WriteFile(path, []byte(read()+"export MINE=1\n"), 0600)).To(Succeed())
		Expect(rc.OnlyBlock(path)).To(BeFalse())
		Expect(os.WriteFile(path, []byte(rc.Start+"\nexport MINE=important\n"), 0600)).To(Succeed())
		_, err = rc.OnlyBlock(path)
		Expect(err).To(MatchError(ContainSubstring("unterminated DevEx block")))
	})
	It("reads the managed entries so a snapshot can be restored with Apply", func() {
		exists, entries, err := rc.Read(path)
		Expect(err).NotTo(HaveOccurred())
		Expect(exists).To(BeFalse())
		Expect(entries).To(BeEmpty())

		Expect(os.WriteFile(path, []byte("export EDITOR=vim\n"), 0600)).To(Succeed())
		_, err = rc.Apply(path, []string{"export CLICOLOR=1", "alias ll='ls -l'"})
		Expect(err).NotTo(HaveOccurred())
		exists, entries, err = rc.Read(path)
		Expect(err).NotTo(HaveOccurred())
		Expect(exists).To(BeTrue())
		Expect(entries).To(Equal([]string{"export CLICOLOR=1", "alias ll='ls -l'"}))

		_, err = rc.Merge(path, []string{"export PAGER=less"})
		Expect(err).NotTo(HaveOccurred())
		_, err = rc.Apply(path, entries)
		Expect(err).NotTo(HaveOccurred())
		_, restored, err := rc.Read(path)
		Expect(err).NotTo(HaveOccurred())
		Expect(restored).To(Equal(entries))
		Expect(read()).To(HavePrefix("export EDITOR=vim\n"))
	})
	It("keeps aliases apart whose values differ only in spacing, and other lines together", func() {
		Expect(rc.Key(" alias x='a  b' ")).To(Equal("alias x='a  b'"))
		Expect(rc.Key(`abbr -a -g -- x 'cat "~/a"'`)).NotTo(Equal(rc.Key(`abbr -a -g -- x 'cat "$HOME/a"'`)))
		Expect(rc.Key("export  A=~/b")).To(Equal(rc.Key("export A=${HOME}/b")))

		_, err := rc.Merge(path, []string{"alias x='a  b'", "alias x='a b'"})
		Expect(err).NotTo(HaveOccurred())
		Expect(rc.RemoveEntries(path, []string{"alias x='a  b'"}, nil, false)).To(Equal([]string{"alias x='a  b'"}))
		Expect(read()).To(ContainSubstring("\nalias x='a b'\n"))
	})
	It("keeps quoted spacing through merging, conflicts and removal of earlier blocks", func() {
		const before = `source   "a  b"`
		const next = `source "a b"`
		Expect(os.WriteFile(path, []byte(rc.Start+"\n"+rc.Comment+"\n"+before+"\n"+rc.End+"\n"), 0o600)).To(Succeed())
		Expect(rc.Conflicts(before, next)).To(BeFalse())
		Expect(rc.Merge(path, []string{next})).To(BeTrue())
		Expect(rc.RemoveEntries(path, []string{`source "a  b"`}, []string{next}, false)).To(Equal([]string{before}))
		Expect(read()).To(ContainSubstring(next))
	})
	It("respects quoted spacing, escapes and comments in each dialect", func() {
		for file, line := range map[string]string{
			".bashrc":     `echo 'end\'   "a  b"`,
			".zshrc":      `echo $'it\'s  here'   done`,
			"config.fish": `echo 'it\'s  here'   done`,
		} {
			key := rc.ForPath(file).Key
			Expect(key(line)).To(Equal(strings.Replace(line, "   ", " ", 1)), file)
			Expect(key(line)).NotTo(Equal(key(strings.ReplaceAll(line, "  ", " "))), file)
		}
		for _, line := range []string{
			`echo   'a "  b'`, `echo   "it's  fine"`, `echo   "a\"  b"`, `echo   a\  b`,
			`echo   "#  in quotes" # don't open a quote`, "echo   'a\t b'",
		} {
			want := strings.Replace(line, "   ", " ", 1)
			Expect(rc.Key(line)).To(Equal(want))
			Expect(rc.Key(line)).NotTo(Equal(rc.Key(strings.Join(strings.Fields(want), " "))))
		}
	})
	It("compares uncertain quoted spacing exactly", func() {
		for _, line := range []string{`echo   'unfinished`, `echo   "unfinished`, `echo   trailing\`, `echo   "$(echo "a  b")"`,
			`export   A="${B:-"a  b"}"`, `export   A=${B:-a  b}`, `export   A="${B:-${C:-a  b}}"`} {
			Expect(rc.Key(line)).To(Equal(line))
		}
		subexpression := `Write-Host   "$("a  b")"`
		Expect(rc.ForPath("profile.ps1").Key(subexpression)).To(Equal(subexpression))
	})
	DescribeTable("ignores spacing outside quotes that it can follow", func(file, line string) {
		key := rc.ForPath(file).Key
		Expect(key(line)).To(Equal(strings.Replace(line, "   ", " ", 1)))
	},
		Entry("plain variables", ".bashrc", `export   A="${A}/a  b"`),
		Entry("# after an escaped space", ".bashrc", `echo a\ #b   c`),
		Entry("# after an escaped delimiter", ".bashrc", `echo a\;#b   c`),
		Entry("the process ID before a quote", ".bashrc", `echo $$'end\'   "a  b"`),
		Entry("a backtick in fish", "config.fish", "echo \"`\"   done"),
		Entry("a PowerShell comment with an apostrophe", "profile.ps1", `Write-Host   'ok' # don't`),
		Entry("a PowerShell comment after a block", "profile.ps1", `if ($a) {   b }# don't`),
		Entry("a simple PowerShell subexpression", "profile.ps1", `Write-Host   "$(Join-Path C:\a b)"`),
	)

	It("lets the user's own alias or abbreviation win by its name", func() {
		for own, entry := range map[string]string{
			"alias ..='cd ..'":      "alias ..='cd .. && ls'",
			"alias -- ..='cd ..'":   "alias ..='cd .. && ls'",
			"alias '..'='cd ..'":    "alias ..='cd .. && ls'",
			"abbr --add .. cd ..":   "abbr -a -g -- .. 'cd .. && ls'",
			"abbr -ag -- .. 'cd x'": "abbr -a -g -- .. 'cd .. && ls'",
			"alias .. 'cd ..'":      "abbr -a -g -- .. 'cd .. && ls'",
		} {
			Expect(rc.Conflicts(own+"\n", entry)).To(BeTrue(), own)
		}
		Expect(rc.Conflicts("alias -- -='cd -'\nalias ll='ls'\nabbr -e ..\n", "alias -- ..='cd ..'")).To(BeFalse())
	})
	It("is byte identical on repeat, replaces entries, preserves mode and backs up only once", func() {
		original := "# user content\nexport EDITOR=vim\n"
		Expect(os.WriteFile(path, []byte(original), 0600)).To(Succeed())
		// Windows may resolve a path-based Stat's file ID lazily, after replacement.
		originalFile, err := os.Open(path)
		Expect(err).NotTo(HaveOccurred())
		info, err := originalFile.Stat()
		Expect(originalFile.Close()).To(Succeed())
		Expect(err).NotTo(HaveOccurred())
		changed, err := rc.Apply(path, []string{"export CLICOLOR=1"})
		Expect(err).NotTo(HaveOccurred())
		Expect(changed).To(BeTrue())
		first := read()
		changed, err = rc.Apply(path, []string{"export CLICOLOR=1"})
		Expect(err).NotTo(HaveOccurred())
		Expect(changed).To(BeFalse())
		Expect(read()).To(Equal(first))
		Expect(strings.Count(first, rc.Start)).To(Equal(1))
		after, err := os.Stat(path)
		Expect(err).NotTo(HaveOccurred())
		Expect(after.Mode().Perm()).To(Equal(info.Mode().Perm()))
		Expect(os.SameFile(info, after)).To(BeFalse(), "atomic writes replace the inode")
		_, err = rc.Apply(path, []string{"export CLICOLOR=2"})
		Expect(err).NotTo(HaveOccurred())
		Expect(read()).NotTo(ContainSubstring("CLICOLOR=1"))
		backups, err := filepath.Glob(path + ".devex-bak-*")
		Expect(err).NotTo(HaveOccurred())
		Expect(backups).To(HaveLen(1))
		data, err := os.ReadFile(backups[0])
		Expect(err).NotTo(HaveOccurred())
		Expect(string(data)).To(Equal(original))
		changed, err = rc.Apply(path, nil)
		Expect(err).NotTo(HaveOccurred())
		Expect(changed).To(BeTrue())
		Expect(read()).To(Equal(original))
	})
	It("skips equivalent whitespace and home syntax and preserves user definitions", func() {
		original := "  source   ~/tools/init.sh\nHISTCONTROL=ignoredups\nexport HISTSIZE=42\nalias ll='my-list'\n"
		Expect(os.WriteFile(path, []byte(original), 0640)).To(Succeed())
		changed, err := rc.Apply(path, []string{"source $HOME/tools/init.sh", "export HISTCONTROL=ignoreboth", "export HISTSIZE=10000", "alias ll='ls -la'"})
		Expect(err).NotTo(HaveOccurred())
		Expect(changed).To(BeFalse())
		Expect(read()).To(Equal(original))
	})
	It("merges components and collapses duplicate managed blocks", func() {
		block := rc.Start + "\n" + rc.Comment + "\nexport ONE=1\n" + rc.End + "\n"
		Expect(os.WriteFile(path, []byte(block+block), 0600)).To(Succeed())
		_, err := rc.Merge(path, []string{"export TWO=2"})
		Expect(err).NotTo(HaveOccurred())
		Expect(strings.Count(read(), rc.Start)).To(Equal(1))
		Expect(strings.Count(read(), "export ONE=1")).To(Equal(1))
		Expect(read()).To(ContainSubstring("export TWO=2"))
	})
	It("migrates only known legacy lines while keeping later user content", func() {
		known := []string{"# History", "export HISTSIZE=10000", "alias ll='ls -la'"}
		original := "HISTSIZE=50\n# DevEx Shell Configuration\n" + strings.Join(known, "\n") + "\n# my own settings\nexport KEEP=yes\n"
		Expect(os.WriteFile(path, []byte(original), 0600)).To(Succeed())
		_, err := rc.MergeLegacy(path, known, known)
		Expect(err).NotTo(HaveOccurred())
		Expect(read()).NotTo(ContainSubstring("# DevEx Shell Configuration"))
		Expect(read()).NotTo(ContainSubstring("HISTSIZE=10000"))
		Expect(read()).To(ContainSubstring("# my own settings\nexport KEEP=yes"))
		first := read()
		changed, err := rc.MergeLegacy(path, known, known)
		Expect(err).NotTo(HaveOccurred())
		Expect(changed).To(BeFalse())
		Expect(read()).To(Equal(first))
	})
	Describe("removing single entries", func() {
		const block = rc.Start + "\n" + rc.Comment + "\nexport A=1\nsource  ~/a\n" + rc.End + "\n"
		It("drops only the block's matching entries, in place, and keeps identical user lines", func() {
			content := "# top\nexport A=1\n" + block + "\nexport LATER=1"
			Expect(os.WriteFile(path, []byte(content), 0640)).To(Succeed())
			removed, err := rc.RemoveEntries(path, []string{"export A=1", "export ABSENT=1"}, nil, true)
			Expect(err).NotTo(HaveOccurred())
			Expect(removed).To(Equal([]string{"export A=1"}))
			Expect(read()).To(Equal(content), "a dry run changes nothing")

			_, err = rc.RemoveEntries(path, []string{"export A=1", "export ABSENT=1"}, nil, false)
			Expect(err).NotTo(HaveOccurred())
			Expect(read()).To(Equal("# top\nexport A=1\n" + rc.Start + "\n" + rc.Comment + "\nsource  ~/a\n" + rc.End + "\n\nexport LATER=1"))
			if runtime.GOOS != "windows" {
				info, err := os.Stat(path)
				Expect(err).NotTo(HaveOccurred())
				Expect(info.Mode().Perm()).To(Equal(os.FileMode(0640)))
			}

			_, err = rc.RemoveEntries(path, []string{"source $HOME/a"}, nil, false)
			Expect(err).NotTo(HaveOccurred())
			Expect(read()).To(Equal("# top\nexport A=1\n\nexport LATER=1"), "an empty block goes too")
		})
		It("leaves entries in keep, edited entries and a missing file alone", func() {
			Expect(rc.RemoveEntries(path, []string{"export A=1"}, nil, false)).To(BeEmpty())
			Expect(path).NotTo(BeAnExistingFile())
			Expect(os.WriteFile(path, []byte(block), 0600)).To(Succeed())
			Expect(rc.RemoveEntries(path, []string{"export A=2", "source ~/a"}, []string{"source ${HOME}/a"}, false)).To(BeEmpty())
			Expect(read()).To(Equal(block))
		})
		It("refuses a damaged block that holds an entry", func() {
			damaged := rc.Start + "\nexport A=1\nexport MINE=1\n"
			Expect(os.WriteFile(path, []byte(damaged), 0600)).To(Succeed())
			_, err := rc.RemoveEntries(path, []string{"export A=1"}, nil, false)
			Expect(err).To(MatchError(ContainSubstring("unterminated DevEx block")))
			Expect(read()).To(Equal(damaged))
			Expect(rc.RemoveEntries(path, []string{"export B=1"}, nil, false)).To(BeEmpty())
		})
	})
	It("refuses malformed blocks without modifying the file", func() {
		original := rc.Start + "\nexport KEEP=1\n"
		Expect(os.WriteFile(path, []byte(original), 0600)).To(Succeed())
		_, err := rc.Apply(path, []string{"export NEW=1"})
		Expect(err).To(HaveOccurred())
		Expect(read()).To(Equal(original))
	})
	It("keeps symlinks to dotfiles", func() {
		target := filepath.Join(filepath.Dir(path), "actual")
		Expect(os.WriteFile(target, []byte("# original\n"), 0600)).To(Succeed())
		err := os.Symlink(target, path)
		if runtime.GOOS == "windows" && errors.Is(err, syscall.Errno(1314)) {
			Skip("Windows account lacks permission to create symlinks")
		}
		Expect(err).NotTo(HaveOccurred())
		_, err = rc.Apply(path, []string{"export NEW=1"})
		Expect(err).NotTo(HaveOccurred())
		info, err := os.Lstat(path)
		Expect(err).NotTo(HaveOccurred())
		Expect(info.Mode() & os.ModeSymlink).NotTo(BeZero())
		Expect(read()).To(ContainSubstring(rc.Start))
	})
	It("guards PATH even when sourced twice or inherited by a nested shell", func() {
		if runtime.GOOS == "windows" {
			Skip("sources bash with a POSIX PATH and nested shell")
		}
		dir := "/opt/devex test/bin"
		entry, err := rc.PathEntry("bash", dir)
		Expect(err).NotTo(HaveOccurred())
		Expect(entry).To(ContainSubstring(`case ":$PATH:" in`))
		_, err = rc.Apply(path, []string{entry, entry})
		Expect(err).NotTo(HaveOccurred())
		Expect(strings.Count(read(), "export PATH=")).To(Equal(1))
		cmd := exec.CommandContext(context.Background(), "bash", "--noprofile", "--norc", "-c", `. "$1"; . "$1"; bash --noprofile --norc -c '. "$1"; printf "%s" "$PATH"' _ "$1"`, "_", path)
		cmd.Env = append(os.Environ(), "PATH=/usr/bin:/bin")
		output, err := cmd.CombinedOutput()
		Expect(err).NotTo(HaveOccurred(), string(output))
		Expect(strings.Count(string(output), dir)).To(Equal(1))
	})
	It("recognizes equivalent existing PATH entries", func() {
		Expect(rc.HasPath("export PATH=\"$PATH:$HOME/.local/bin\"\n", "~/.local/bin")).To(BeTrue())
		Expect(rc.HasPath("export PATH=\"$PATH:/opt/nvim-other/bin\"\n", "/opt/nvim/bin")).To(BeFalse())
		Expect(rc.HasPath("export PATH=\"$PATH:/opt/with spaces/bin\"\n", "/opt/with spaces/bin")).To(BeTrue())
		Expect(os.WriteFile(path, []byte("export PATH=\"$PATH:$HOME/.local/bin\"\n"), 0600)).To(Succeed())
		entry, err := rc.PathEntry("bash", "~/.local/bin")
		Expect(err).NotTo(HaveOccurred())
		changed, err := rc.Apply(path, []string{entry})
		Expect(err).NotTo(HaveOccurred())
		Expect(changed).To(BeFalse())
	})
})
