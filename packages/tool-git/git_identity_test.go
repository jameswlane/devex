package main_test

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	sdk "github.com/jameswlane/devex/packages/plugin-sdk"
	"github.com/jameswlane/devex/packages/plugin-sdk/gitsettings"
	"github.com/jameswlane/devex/packages/plugin-sdk/sdktest"
	"github.com/jameswlane/devex/packages/plugin-sdk/sdktest/testhost"
	main "github.com/jameswlane/devex/packages/tool-git"
)

var _ = Describe("Global Git identity and settings", func() {
	var plugin *main.GitPlugin
	var global string
	BeforeEach(func() {
		home := GinkgoT().TempDir()
		testhost.SetHome(GinkgoT(), home)
		for _, key := range []string{"XDG_CONFIG_HOME", "XDG_DATA_HOME", "XDG_CACHE_HOME"} {
			GinkgoT().Setenv(key, home)
		}
		global = filepath.Join(home, "gitconfig")
		GinkgoT().Setenv("GIT_CONFIG_GLOBAL", global)
		plugin = main.NewGitPlugin()
	})
	write := func(contents string) { Expect(os.WriteFile(global, []byte(contents), 0600)).To(Succeed()) }
	contents := func() string {
		data, err := os.ReadFile(global)
		Expect(err).NotTo(HaveOccurred())
		return string(data)
	}
	run := func(req sdk.Request) (sdk.Response, error) {
		return sdktest.RunProvider(context.Background(), plugin, req)
	}
	identity := func(args ...string) sdk.Request {
		req, err := sdk.RequestFromArgs("identity", args)
		Expect(err).NotTo(HaveOccurred())
		return req
	}
	restore := func(key, value string, unset bool) sdk.Request {
		return sdktest.NewRequest("identity").Item(main.GitItem{ID: "set", Key: key, Value: value, Unset: unset}).Settings(main.GitSettings{Email: "ignored@example.com"}).Build()
	}
	It("distinguishes an empty value from a missing key and never writes during get", func() {
		write("[user]\n name =\n")
		output := sdktest.CaptureStdout(GinkgoT(), func() {
			resp, err := run(identity("get"))
			Expect(err).NotTo(HaveOccurred())
			Expect(resp.Results[0].Data).To(MatchJSON(`{"name":"","email":"","name_set":true,"email_set":false}`))
			resp, err = run(sdk.NewRequest("excludes-file"))
			Expect(err).NotTo(HaveOccurred())
			Expect(resp.Results[0].Data).To(MatchJSON(`{"path":""}`))
		})
		Expect(output).To(Equal("user.name: \nuser.email: (unset)\ncore.excludesfile: (unset)\n"))
		Expect(contents()).To(Equal("[user]\n name =\n"))
	})
	It("prints the global identity and excludes file while retaining structured results", func() {
		write("[user]\n name = Ada Lovelace\n[core]\n excludesfile = /tmp/my ignores\n")
		output := sdktest.CaptureStdout(GinkgoT(), func() {
			resp, err := run(identity("get"))
			Expect(err).NotTo(HaveOccurred())
			Expect(resp.Results[0].Data).To(MatchJSON(`{"name":"Ada Lovelace","email":"","name_set":true,"email_set":false}`))
			resp, err = run(sdk.NewRequest("excludes-file"))
			Expect(err).NotTo(HaveOccurred())
			Expect(resp.Results[0].Data).To(MatchJSON(`{"path":"/tmp/my ignores"}`))
		})
		Expect(output).To(Equal("user.name: Ada Lovelace\nuser.email: (unset)\ncore.excludesfile: /tmp/my ignores\n"))
	})
	It("fails closed when Git cannot read the previous state", func() {
		write("[invalid\n")
		for _, req := range []sdk.Request{identity("get"), identity("set", "--name=New"), sdk.NewRequest("excludes-file")} {
			_, err := run(req)
			Expect(err).To(MatchError(ContainSubstring("read global Git")))
		}
		Expect(contents()).To(Equal("[invalid\n"))
	})
	It("returns only actual changes and restores one key at a time, including unset", func() {
		write("[user]\n name = Old\n")
		req := identity("set", "--name=New", "--email=new@example.com")
		resp, err := run(req)
		Expect(err).NotTo(HaveOccurred())
		Expect(resp.Results).To(HaveLen(1))
		Expect(resp.Results[0].Data).To(MatchJSON(`{"changes":["Global Git user.name set","Global Git user.email set"],"undo":[{"kind":"git-config","description":"Global Git user.name","key":"user.name","value":"Old"},{"kind":"git-config","description":"Global Git user.email","key":"user.email","unset":true}]}`))
		repeated, err := run(req)
		Expect(err).NotTo(HaveOccurred())
		Expect(repeated.Results[0].Changes).To(BeEmpty())
		Expect(repeated.Results[0].Data).To(MatchJSON(`{"changes":[],"undo":[]}`))
		for _, req := range []sdk.Request{restore("user.email", "", true), restore("user.email", "", true), restore("user.name", "-c test (team)", false)} {
			_, err := run(req)
			Expect(err).NotTo(HaveOccurred())
		}
		resp, err = run(identity("get"))
		Expect(err).NotTo(HaveOccurred())
		Expect(resp.Results[0].Data).To(MatchJSON(`{"name":"-c test (team)","email":"","name_set":true,"email_set":false}`))
	})
	It("keeps successful undo records on partial failure and refuses to unset multiple values", func() {
		write("[user]\n email = one@example.org\n email = two@example.org\n")
		resp, err := run(identity("set", "--name=New", "--email=x@example.com"))
		Expect(err).To(HaveOccurred())
		Expect(resp.Results[0].Status).To(Equal(sdk.StatusFailed))
		Expect(resp.Results[0].Data).To(MatchJSON(`{"changes":["Global Git user.name set"],"undo":[{"kind":"git-config","description":"Global Git user.name","key":"user.name","unset":true}]}`))
		_, err = run(restore("user.email", "", true))
		Expect(err).To(MatchError(ContainSubstring("now has several values")))
		Expect(contents()).To(And(ContainSubstring("one@example.org"), ContainSubstring("two@example.org"), ContainSubstring("name = New")))
	})
	It("refuses unrelated keys and missing operands", func() {
		for _, req := range []sdk.Request{restore("core.editor", "sh", false), restore("user.name", "bad", true), identity("set"), identity("bad"), identity()} {
			_, err := run(req)
			Expect(err).To(HaveOccurred())
		}
		Expect(global).NotTo(BeAnExistingFile())
	})
	remove := func(key, installed string) sdk.Request {
		return sdktest.NewRequest("identity").Item(main.GitItem{ID: "set", Key: key, Unset: true, Installed: installed}).Build()
	}
	It("preserves later edits and only removes unchanged aliases on repeated undo", func() {
		write("[alias]\n st = status --short\n br = branch\n")
		for range 2 {
			resp, err := run(remove("alias.st", "status"))
			Expect(err).NotTo(HaveOccurred())
			Expect(contents()).To(ContainSubstring("st = status --short"))
			Expect(resp.Results[0].Changes).To(BeEmpty())
			Expect(resp.Results[0].Data).To(MatchJSON(`{"changes":[],"undo":[],"message":"Preserved global Git alias.st because it changed after setup"}`))
			resp, err = run(remove("alias.br", "branch"))
			Expect(err).NotTo(HaveOccurred())
			Expect(contents()).NotTo(ContainSubstring("br ="))
			Expect(string(resp.Results[0].Data)).NotTo(ContainSubstring("Preserved"))
		}
	})
	It("removes an unchanged alias whose command holds an escape character", func() {
		write("[alias]\n lg = log --format=\x1b[31m%h\n")
		_, err := run(remove("alias.lg", "log --format=\x1b[31m%h"))
		Expect(err).NotTo(HaveOccurred())
		Expect(contents()).NotTo(ContainSubstring("lg ="))
	})
	It("keeps a pull setting changed after setup and reports a missing key as a no-op", func() {
		write("[pull]\n rebase = false\n")
		resp, err := run(remove("pull.rebase", "true"))
		Expect(err).NotTo(HaveOccurred())
		Expect(contents()).To(Equal("[pull]\n rebase = false\n"))
		Expect(string(resp.Results[0].Data)).To(ContainSubstring("Preserved global Git pull.rebase"))
		resp, err = run(remove("pull.ff", "true"))
		Expect(err).NotTo(HaveOccurred())
		Expect(resp.Results[0].Data).To(MatchJSON(`{"changes":[],"undo":[]}`))
	})
	It("reports an unset failure without claiming the user edited the setting", func() {
		write("[alias]\n st = status\n")
		Expect(os.WriteFile(global+".lock", nil, 0600)).To(Succeed())
		resp, err := run(remove("alias.st", "status"))
		Expect(err).To(MatchError(ContainSubstring("update global Git alias.st")))
		Expect(resp.Results[0].Status).To(Equal(sdk.StatusFailed))
		Expect(contents()).To(ContainSubstring("st = status"))
	})
	It("rejects malformed removal records before touching Git", func() {
		for _, req := range []sdk.Request{
			remove("alias.st", ""), remove("alias.st", "a\x00b"), remove("pull.ff", "true\n"),
			remove("user.name", "Ada"),
			sdktest.NewRequest("identity").Item(main.GitItem{ID: "set", Key: "alias.st", Installed: "status", Value: "!sh"}).Build(),
			sdktest.NewRequest("identity").Item(main.GitItem{ID: "set", Key: "alias.st", Unset: true, Installed: "status", Value: "!sh"}).Build(),
		} {
			_, err := run(req)
			Expect(err).To(HaveOccurred())
		}
		Expect(global).NotTo(BeAnExistingFile())
	})
	It("only removes valid setup settings and refuses to remove multiple values", func() {
		write("[alias]\n Test-2 = status\n Test-2 = branch\n[pull]\n ff = false\n[init]\n defaultBranch = main\n")
		_, err := run(remove("alias.Test-2", "branch"))
		Expect(err).To(MatchError(ContainSubstring("now has several values")))
		_, err = run(remove("pull.ff", "false"))
		Expect(err).NotTo(HaveOccurred())
		_, err = run(remove("init.defaultBranch", "main"))
		Expect(err).NotTo(HaveOccurred())
		for _, key := range []string{"alias.", "alias.2test", "alias.a.b", "alias.bad_name", "pull", "pull.1bad", "-pull.rebase", "user.name", "user.email"} {
			_, err = run(remove(key, "status"))
			Expect(err).To(HaveOccurred(), key)
		}
		_, err = run(restore("alias.review", "!sh", false))
		Expect(err).To(HaveOccurred())
		_, err = run(restore("init.defaultBranch", "main", false))
		Expect(err).To(HaveOccurred())
		Expect(contents()).To(Equal("[alias]\n Test-2 = status\n Test-2 = branch\n"))
	})
	It("describes a user-scoped edit and respects dry run", func() {
		req := identity("set", "--name=Ada", "--dry-run")
		desc, err := sdktest.DescribeProvider(context.Background(), plugin, req)
		Expect(err).NotTo(HaveOccurred())
		Expect(desc.Actions).To(HaveLen(1))
		Expect(desc.Actions[0].Scope).To(Equal(sdk.ScopeUser))
		Expect(desc.Actions[0].Target).To(ContainSubstring("user.name"))
		resp, err := run(req)
		Expect(err).NotTo(HaveOccurred())
		Expect(resp.Results[0].Status).To(Equal(sdk.StatusPlanned))
		Expect(global).NotTo(BeAnExistingFile())
	})
	It("describes setup aliases and settings in sorted order", func() {
		req := sdk.NewRequest("setup")
		req.Settings = json.RawMessage(`{"aliases":{"st":"status","br":"branch"},"settings":{"url.git@github.com:.insteadOf":"https://github.com/","init.defaultBranch":"main"}}`)
		desc, err := sdktest.DescribeProvider(context.Background(), plugin, req)
		Expect(err).NotTo(HaveOccurred())
		targets := make([]string, len(desc.Actions))
		for i, a := range desc.Actions {
			targets[i] = a.Target
		}
		Expect(targets).To(Equal([]string{
			"git config --global alias.br",
			"git config --global alias.st",
			"git config --global init.defaultBranch",
			"git config --global url.git@github.com:.insteadOf",
		}))
	})
	It("publishes typed settings for identity, aliases and flat Git settings", func() {
		Expect(plugin.Info().Schemas).To(ConsistOf("item", "settings"))
		resp, err := run(sdk.NewRequest(sdk.CommandSchema))
		Expect(err).NotTo(HaveOccurred())
		var schema sdk.ConfigSchema
		Expect(json.Unmarshal(resp.Results[0].Data, &schema)).To(Succeed())
		props := schema.Properties.Settings["properties"].(map[string]any)
		Expect(props).To(HaveKey("name"))
		Expect(props).To(HaveKey("email"))
		Expect(props["aliases"]).To(HaveKeyWithValue("additionalProperties", HaveKeyWithValue("type", "string")))
		Expect(props["settings"]).To(And(
			HaveKeyWithValue("type", "object"),
			HaveKeyWithValue("propertyNames", HaveKeyWithValue("pattern", gitsettings.KeyPattern)),
			HaveKeyWithValue("additionalProperties", BeEmpty()),
		))
		Expect(props).NotTo(HaveKey("config"))
		Expect(props).NotTo(HaveKey("parameters"))
	})
	It("sets explicit false without overwriting existing aliases or populating omitted keys", func() {
		write("[alias]\n co = switch\n")
		req := sdktest.NewRequest("setup").Settings(map[string]any{"aliases": map[string]string{"co": "checkout", "st": "status"}, "settings": map[string]any{"pull.rebase": false}}).Build()
		resp, err := run(req)
		Expect(err).NotTo(HaveOccurred())
		Expect(contents()).To(And(ContainSubstring("co = switch"), ContainSubstring("st = status"), ContainSubstring("rebase = false"), Not(ContainSubstring("ff ="))))
		Expect(resp.Results[0].Data).To(MatchJSON(`{
			"changes":["Global Git alias.st set","Global Git pull.rebase set"],
			"undo":[
				{"kind":"git-config","description":"Global Git alias.st","key":"alias.st","unset":true,"installed":"status"},
				{"kind":"git-config","description":"Global Git pull.rebase","key":"pull.rebase","unset":true,"installed":"false"}
			]}`))
		repeated, err := run(req)
		Expect(err).NotTo(HaveOccurred())
		Expect(repeated.Results[0].Data).To(MatchJSON(`{"changes":[],"undo":[]}`))
	})
	It("treats a value from an included global file as set", func() {
		extra := filepath.Join(filepath.Dir(global), "extra")
		Expect(os.WriteFile(extra, []byte("[alias]\n sw = switch --detach\n[pull]\n rebase = true\n"), 0600)).To(Succeed())
		included := "[include]\n path = extra\n"
		write(included)
		req := sdktest.NewRequest("setup").Settings(map[string]any{"aliases": map[string]string{"sw": "switch"}, "settings": map[string]any{"pull.rebase": false}}).Build()
		resp, err := run(req)
		Expect(err).NotTo(HaveOccurred())
		Expect(contents()).To(Equal(included))
		Expect(resp.Results[0].Data).To(MatchJSON(`{"changes":[],"undo":[]}`))
	})
	It("plans missing settings without creating undo records on dry run", func() {
		req := sdktest.NewRequest("setup").Settings(main.GitSettings{Aliases: map[string]string{"st": "status"}}).DryRun(true).Build()
		resp, err := run(req)
		Expect(err).NotTo(HaveOccurred())
		Expect(resp.Results[0].Status).To(Equal(sdk.StatusPlanned))
		Expect(resp.Results[0].Data).To(MatchJSON(`{"changes":[],"undo":[]}`))
		Expect(global).NotTo(BeAnExistingFile())
	})
	It("reports earlier setup writes when a later setting fails", func() {
		recorder := sdktest.NewRecorder(GinkgoT(), "git")
		for _, key := range []string{"alias.br", "pull.ff"} {
			recorder.Script("git", []string{"config", "--global", "--includes", "--get", key}, sdktest.Response{ExitCode: 1})
		}
		recorder.Script("git", []string{"config", "--global", "pull.ff", "true"}, sdktest.Response{ExitCode: 4})
		req := sdk.NewRequest("setup")
		req.Settings = json.RawMessage(`{"aliases":{"br":"branch"},"settings":{"pull.ff":true}}`)
		resp, err := run(req)
		Expect(err).To(MatchError(ContainSubstring("configure pull.ff")))
		Expect(resp.Results).NotTo(BeEmpty())
		Expect(resp.Results[0].Status).To(Equal(sdk.StatusFailed))
		Expect(resp.Results[0].Data).To(MatchJSON(`{
			"changes":["Global Git alias.br set"],
			"undo":[{"kind":"git-config","description":"Global Git alias.br","key":"alias.br","unset":true,"installed":"branch"}]
		}`))
	})
	It("applies arbitrary flat settings including subsections and bang values and undoes unchanged ones", func() {
		write("[init]\n defaultBranch = master\n")
		req := sdk.NewRequest("setup")
		req.Settings = json.RawMessage(`{"settings":{"init.defaultBranch":"main","pull.rebase":false,"http.postBuffer":536870912,"url.git@github.com:.insteadOf":"https://github.com/","credential.helper":"!gh auth git-credential"}}`)
		resp, err := run(req)
		Expect(err).NotTo(HaveOccurred())
		Expect(resp.Results[0].Data).To(MatchJSON(`{
			"changes":[
				"Global Git credential.helper set",
				"Global Git http.postBuffer set",
				"Global Git pull.rebase set",
				"Global Git url.git@github.com:.insteadOf set"
			],
			"undo":[
				{"kind":"git-config","description":"Global Git credential.helper","key":"credential.helper","unset":true,"installed":"!gh auth git-credential"},
				{"kind":"git-config","description":"Global Git http.postBuffer","key":"http.postBuffer","unset":true,"installed":"536870912"},
				{"kind":"git-config","description":"Global Git pull.rebase","key":"pull.rebase","unset":true,"installed":"false"},
				{"kind":"git-config","description":"Global Git url.git@github.com:.insteadOf","key":"url.git@github.com:.insteadOf","unset":true,"installed":"https://github.com/"}
			]
		}`))
		Expect(contents()).To(And(
			ContainSubstring("defaultBranch = master"),
			ContainSubstring("rebase = false"),
			ContainSubstring("postBuffer = 536870912"),
			ContainSubstring(`[url "git@github.com:"]`),
			ContainSubstring("insteadOf = https://github.com/"),
			ContainSubstring("helper = !gh auth git-credential"),
		))
		repeated, err := run(req)
		Expect(err).NotTo(HaveOccurred())
		Expect(repeated.Results[0].Data).To(MatchJSON(`{"changes":[],"undo":[]}`))

		// Edit http.postBuffer after setup so undo must preserve it while removing unchanged ones.
		_, err = run(remove("http.postBuffer", "12345"))
		Expect(err).NotTo(HaveOccurred())
		Expect(contents()).To(ContainSubstring("postBuffer = 536870912"))
		_, err = run(remove("url.git@github.com:.insteadOf", "https://github.com/"))
		Expect(err).NotTo(HaveOccurred())
		_, err = run(remove("credential.helper", "!gh auth git-credential"))
		Expect(err).NotTo(HaveOccurred())
		Expect(contents()).NotTo(ContainSubstring("insteadOf ="))
		Expect(contents()).NotTo(ContainSubstring("helper ="))
	})
	DescribeTable("validates settings before writing", func(settings string) {
		req := sdk.NewRequest("setup")
		req.Settings = json.RawMessage(settings)
		_, err := run(req)
		Expect(err).To(HaveOccurred())
		Expect(global).NotTo(BeAnExistingFile())
	}, Entry("invalid alias", `{"name":"Ada","aliases":{"a":"status","bad alias":"checkout"}}`),
		Entry("shell alias", `{"aliases":{"bad":"!sh"}}`),
		Entry("old nested pull setting", `{"settings":{"pull":{"rebase":true}}}`),
		Entry("nested mapping", `{"settings":{"core":{"editor":"sh"}}}`),
		Entry("list value", `{"settings":{"credential.helper":["cache"]}}`),
		Entry("null value", `{"settings":{"pull.rebase":null}}`),
		Entry("empty value", `{"settings":{"pull.rebase":""}}`),
		Entry("control char value", `{"settings":{"core.pager":"less\n-FRX"}}`),
		Entry("malformed key", `{"settings":{"pull.1bad":"true"}}`),
		Entry("reserved user.name", `{"settings":{"user.name":"Ada"}}`),
		Entry("reserved alias.*", `{"settings":{"alias.st":"status"}}`),
		Entry("duplicate case-insensitive key", `{"settings":{"pull.rebase":true,"Pull.Rebase":false}}`),
		Entry("legacy wrapper", `{"parameters":{"git_full_name":"Ada"}}`))
})
