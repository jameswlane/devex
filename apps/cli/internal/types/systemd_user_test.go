package types_test

import (
	"encoding/json"
	"strings"

	"gopkg.in/yaml.v3"

	"github.com/jameswlane/devex/apps/cli/internal/types"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

var _ = Describe("systemd_user action (#848)", func() {
	parse := func(text string) (types.InstallCommand, error) {
		var command types.InstallCommand
		err := yaml.Unmarshal([]byte(text), &command)
		return command, err
	}

	It("enables and starts a unit unless the configuration says otherwise", func() {
		command, err := parse("systemd_user: {unit: syncthing.service}\n")
		Expect(err).NotTo(HaveOccurred())
		Expect(command.Validate()).To(Succeed())
		Expect(command.SystemdUser.Enabled()).To(BeTrue())
		Expect(command.SystemdUser.Started()).To(BeTrue())
		command, err = parse("systemd_user:\n  unit: syncthing.service\n  source: files/syncthing.service\n  enable: false\n  now: false\n")
		Expect(err).NotTo(HaveOccurred())
		Expect(command.Validate()).To(Succeed())
		Expect(command.SystemdUser.Enabled()).To(BeFalse())
		Expect(command.SystemdUser.Started()).To(BeFalse())
	})

	It("survives the saved definition, which is JSON", func() {
		off := false
		hook := types.InstallCommand{SystemdUser: &types.SystemdUserUnit{Unit: "a.service", Source: "a", Enable: &off}}
		data, err := json.Marshal(hook)
		Expect(err).NotTo(HaveOccurred())
		var back types.InstallCommand
		Expect(json.Unmarshal(data, &back)).To(Succeed())
		Expect(back).To(Equal(hook))
		data, err = json.Marshal(types.InstallCommand{Shell: "true"})
		Expect(err).NotTo(HaveOccurred())
		Expect(string(data)).NotTo(ContainSubstring("SystemdUser"), "other hooks keep their digest")
	})

	DescribeTable("refuses what isn't a mapping with known keys", func(text, message string) {
		_, err := parse(text)
		Expect(err).To(MatchError(ContainSubstring(message)))
	},
		Entry("unknown key", "systemd_user: {unit: a.service, start: true}", `unknown field "start" in systemd_user hook (line 1`),
		Entry("string", "systemd_user: a.service", "must be a YAML mapping"),
		Entry("list", "systemd_user: [a.service]", "must be a YAML mapping"),
		Entry("wrong type", "systemd_user: {unit: a.service, now: maybe}", "cannot unmarshal"),
	)

	DescribeTable("accepts names of units", func(unit string) {
		Expect(types.SystemdUserUnit{Unit: unit}.Validate()).To(Succeed())
	}, Entry("service", "syncthing.service"), Entry("timer", "backup.timer"), Entry("instance", "sync@home-1.service"),
		Entry("escaped", `app-org.example\x2dtool.service`), Entry("socket", "a.socket"), Entry("path", "a.path"), Entry("target", "a.target"))

	DescribeTable("refuses names that aren't one unit", func(unit string) {
		Expect(types.SystemdUserUnit{Unit: unit}.Validate()).To(MatchError(ContainSubstring("systemd_user")))
	}, Entry("empty", ""), Entry("no suffix", "syncthing"), Entry("option", "--now.service"), Entry("path", "../a.service"),
		Entry("slash", "a/b.service"), Entry("pattern", "*.service"), Entry("space", "a b.service"), Entry("newline", "a\nb.service"),
		Entry("template without an instance", "sync@.service"), Entry("mount", "a.mount"), Entry("hidden", ".a.service"), Entry("long", strings.Repeat("a", 260)+".service"))

	It("refuses an action without an effect and a source that can't work", func() {
		off := false
		Expect(types.SystemdUserUnit{Unit: "a.service", Enable: &off, Now: &off}.Validate()).To(MatchError(ContainSubstring("does nothing")))
		Expect(types.SystemdUserUnit{Unit: "a@b.service", Source: "a"}.Validate()).To(MatchError(ContainSubstring("instance of a template")))
		Expect(types.SystemdUserUnit{Unit: "a.service", Source: "a\nb"}.Validate()).To(MatchError(ContainSubstring("single line")))
		Expect(types.SystemdUserUnit{Unit: "a.service", Source: "https://example.com/a.service"}.Validate()).To(MatchError(ContainSubstring("local file")))
		Expect(types.InstallCommand{SystemdUser: &types.SystemdUserUnit{Unit: "a"}}.Validate()).To(MatchError(ContainSubstring("invalid systemd_user unit")))
	})
})
