package main

import (
	"errors"
	"os"
	"os/exec"
	"strings"

	"github.com/jameswlane/devex/apps/cli/internal/testhelper"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

var _ = Describe("Rejected command classification", func() {
	DescribeTable("identifies command lines Cobra will reject",
		func(args []string, want bool) {
			Expect(rejectedCommand(args)).To(Equal(want))
		},
		Entry("uninstall positional argument", []string{"uninstall", "extra"}, true),
		Entry("rollback positional argument", []string{"rollback", "extra"}, true),
		Entry("uninstall all and app", []string{"uninstall", "--all", "--app", "git"}, true),
		Entry("uninstall app and apps", []string{"uninstall", "--app", "git", "--apps", "foo"}, true),
		Entry("uninstall category and apps", []string{"uninstall", "--category", "tools", "--apps", "foo"}, true),
		Entry("uninstall data flags", []string{"uninstall", "--remove-docker-data", "--keep-data"}, true),
		Entry("uninstall forget and backup", []string{"uninstall", "--forget", "git", "--backup"}, true),
		Entry("rollback run and app", []string{"rollback", "--run", "x", "--app", "git"}, true),
		Entry("rollback run and list", []string{"rollback", "--run", "x", "--list"}, true),
		Entry("unknown root flag", []string{"--bogus"}, true),
		Entry("unknown command", []string{"foo"}, true),
		Entry("unknown command with unknown flag", []string{"foo", "--bogus"}, true),
		Entry("unknown subcommand flag", []string{"install", "--bogus"}, true),
		Entry("missing flag value", []string{"--log-level"}, true),
		Entry("unexpected positional arg on paths", []string{"paths", "extra"}, true),
		Entry("unexpected positional arg on init", []string{"init", "--force", "extra"}, true),
		Entry("unknown flag on plugin run", []string{"plugin", "run", "--bogus", "x", "y"}, true),
		Entry("missing args on plugin run", []string{"plugin", "run"}, true),
		Entry("conflicting flags on self-update", []string{"self-update", "--rollback", "--check"}, true),
		Entry("missing required flag on template custom update", []string{"template", "custom", "update", "foo"}, true),
		Entry("unknown subcommand on config", []string{"config", "bogus"}, true),
		Entry("unknown subcommand on agent", []string{"agent", "bogus"}, true),
		Entry("unknown subcommand on agent skills", []string{"agent", "skills", "bogus"}, true),
		Entry("unknown subcommand on plugin", []string{"plugin", "bogus"}, true),
		Entry("unknown subcommand on template custom", []string{"template", "custom", "bogus"}, true),
		Entry("no args", nil, false),
		Entry("valid install", []string{"install", "git"}, false),
		Entry("help before unknown command", []string{"--help", "notacommand"}, false),
		Entry("version before unknown command", []string{"--version", "notacommand"}, false),
		Entry("help subcommand", []string{"help", "install"}, false),
		Entry("completion bash", []string{"completion", "bash"}, false),
		Entry("dynamic completion", []string{"__complete", "install", ""}, false),
		Entry("valid plugin run", []string{"plugin", "run", "tool-git", "status"}, false),
		Entry("valid plugin run with plugin flag", []string{"plugin", "run", "tool-git", "status", "--plugin-flag"}, false),
		Entry("plugin run help", []string{"plugin", "run", "--help"}, false),
		Entry("contextual help on config", []string{"config", "--help-context"}, false),
		Entry("unknown subcommand with help flag", []string{"agent", "bogus", "--help"}, false),
		Entry("detect with directory argument", []string{"detect", "."}, false),
		Entry("install with explicit help=false", []string{"install", "git", "--help=false"}, false),
		Entry("conflicting flags on self-update with help", []string{"self-update", "--rollback", "--check", "--help"}, false),
		Entry("template custom update with required version", []string{"template", "custom", "update", "foo", "--version", "1.0.1"}, false),
		Entry("single flag on self-update", []string{"self-update", "--rollback"}, false),
		Entry("init with a profile", []string{"init", "--profile", "backend"}, false),
	)
})

var _ = Describe("Rejected command startup", func() {
	It("reports Cobra errors and bare group help without creating any files under HOME", func() {
		binary := CLIBinary()

		cases := []struct {
			args    []string
			wantErr string
		}{
			{args: []string{"uninstall", "extra"}, wantErr: `unknown command "extra" for "devex uninstall"`},
			{args: []string{"rollback", "extra"}, wantErr: `unknown command "extra" for "devex rollback"`},
			{args: []string{"uninstall", "--all", "--app", "git"}, wantErr: "if any flags in the group [app apps category all] are set none of the others can be"},
			{args: []string{"uninstall", "--app", "git", "--apps", "foo"}, wantErr: "if any flags in the group [app apps category all] are set none of the others can be"},
			{args: []string{"uninstall", "--category", "tools", "--apps", "foo"}, wantErr: "if any flags in the group [app apps category all] are set none of the others can be"},
			{args: []string{"uninstall", "--remove-docker-data", "--keep-data"}, wantErr: "if any flags in the group [remove-docker-data keep-data] are set none of the others can be"},
			{args: []string{"uninstall", "--forget", "git", "--backup"}, wantErr: "if any flags in the group [forget backup] are set none of the others can be"},
			{args: []string{"rollback", "--run", "x", "--app", "git"}, wantErr: "if any flags in the group [run app] are set none of the others can be"},
			{args: []string{"rollback", "--run", "x", "--list"}, wantErr: "if any flags in the group [run list] are set none of the others can be"},
			{args: []string{"status", "--template", "x", "--app", "git"}, wantErr: "if any flags in the group [template app] are set none of the others can be"},
			{args: []string{"status", "--template", "x", "--all"}, wantErr: "if any flags in the group [template all] are set none of the others can be"},
			{args: []string{"status", "--template", "x", "--category", "c"}, wantErr: "if any flags in the group [template category] are set none of the others can be"},
			{args: []string{"status", "--template", "x", "--fix"}, wantErr: "if any flags in the group [template fix] are set none of the others can be"},
			{args: []string{"remove", "--template", "x", "--no-backup"}, wantErr: "if any flags in the group [template no-backup] are set none of the others can be"},
			{args: []string{"remove", "--template", "x", "--cascade"}, wantErr: "if any flags in the group [template cascade] are set none of the others can be"},
			{args: []string{"install", "--template", "x", "--expect-plan", "d"}, wantErr: "if any flags in the group [template expect-plan] are set none of the others can be"},
			{args: []string{"install", "--template", "x", "--categories", "c"}, wantErr: "if any flags in the group [template categories] are set none of the others can be"},
			{args: []string{"--bogus"}, wantErr: "unknown flag: --bogus"},
			{args: []string{"foo"}, wantErr: `unknown command "foo"`},
			{args: []string{"foo", "--bogus"}, wantErr: "unknown flag: --bogus"},
			{args: []string{"install", "--bogus"}, wantErr: "unknown flag: --bogus"},
			{args: []string{"--log-level"}, wantErr: "flag needs an argument"},
			{args: []string{"paths", "extra"}, wantErr: `unknown command "extra" for "devex paths"`},
			{args: []string{"init", "--force", "extra"}, wantErr: `unknown command "extra" for "devex init"`},
			{args: []string{"plugin", "run", "--bogus", "x", "y"}, wantErr: "unknown flag: --bogus"},
			{args: []string{"plugin", "run"}, wantErr: "requires at least 2 arg(s)"},
			{args: []string{"self-update", "--rollback", "--check"}, wantErr: "if any flags in the group [rollback check] are set none of the others can be"},
			{args: []string{"template", "custom", "update", "foo"}, wantErr: `required flag(s) "version" not set`},
			{args: []string{"config", "bogus"}, wantErr: `unknown command "bogus" for "devex config"`},
			{args: []string{"agent", "bogus"}, wantErr: `unknown command "bogus" for "devex agent"`},
			{args: []string{"template", "custom", "bogus"}, wantErr: `unknown command "bogus" for "devex template custom"`},
		}

		for _, tc := range cases {
			home := GinkgoT().TempDir()
			cmd := exec.CommandContext(GinkgoT().Context(), binary, tc.args...)
			cmd.Env = isolatedHomeEnv(home)
			out, runErr := cmd.CombinedOutput()
			var exitErr *exec.ExitError
			Expect(errors.As(runErr, &exitErr)).To(BeTrue(), "args=%v output=%s", tc.args, out)
			Expect(exitErr.ExitCode()).To(Equal(1), "args=%v output=%s", tc.args, out)
			Expect(string(out)).To(ContainSubstring(tc.wantErr), "args=%v", tc.args)
			entries, readErr := os.ReadDir(home)
			Expect(readErr).NotTo(HaveOccurred())
			Expect(entries).To(BeEmpty(), "args=%v created files in %s", tc.args, home)
		}

		// A command group without a subcommand prints its help instead.
		for _, group := range []string{"config", "agent"} {
			home := GinkgoT().TempDir()
			cmd := exec.CommandContext(GinkgoT().Context(), binary, group)
			cmd.Env = isolatedHomeEnv(home)
			out, runErr := cmd.CombinedOutput()
			Expect(runErr).NotTo(HaveOccurred(), "group=%s output=%s", group, out)
			Expect(string(out)).To(ContainSubstring("Usage:"), "group=%s", group)
			entries, readErr := os.ReadDir(home)
			Expect(readErr).NotTo(HaveOccurred())
			Expect(entries).To(BeEmpty(), "group=%s created files in %s", group, home)
		}
	})
})

func isolatedHomeEnv(home string) []string {
	env := make([]string, 0, len(os.Environ())+5)
	for _, entry := range os.Environ() {
		key, _, ok := strings.Cut(entry, "=")
		if !ok {
			continue
		}
		upper := strings.ToUpper(key)
		if upper == "HOME" || upper == "USERPROFILE" || upper == "APPDATA" || upper == "LOCALAPPDATA" ||
			upper == "DEVEX_DRY_RUN" || upper == "DEVEX_CONFIG" ||
			strings.HasPrefix(upper, "XDG_") ||
			(strings.HasPrefix(upper, "DEVEX_") && strings.HasSuffix(upper, "_DIR")) {
			continue
		}
		env = append(env, entry)
	}
	env = append(env, testhelper.ProfileEnv(home)...)
	env = append(env, "CI=true")
	return env
}
