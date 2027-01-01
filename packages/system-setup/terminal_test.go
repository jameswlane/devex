package main

import (
	"encoding/json"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"

	sdk "github.com/jameswlane/devex/packages/plugin-sdk"
	"github.com/jameswlane/devex/packages/plugin-sdk/sdktest"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

const storeSettings = `// my settings
{
    "$schema": "https://aka.ms/terminal-profiles-schema",
    "copyOnSelect": true, // I like this
    "profiles":
    {
        "defaults":
        {
            // the font from work
            "font": { "face": "Consolas", "weight": "bold" },
            "opacity": 90
        },
        "list":
        [
            {
                "guid": "{61c54bbd-c2c6-5271-96e7-009a87ff44bf}",
                "name": "Windows PowerShell", /* keep */
                "hidden": false
            },
            {
                "guid": "{574e775e-4f2a-5b96-ac1e-a2962a402336}",
                "hidden": false,
                "name": "PowerShell",
                "source": "Windows.Terminal.PowershellCore"
            }
            // more profiles go here
        ]
    },
    "schemes":
    [
        { "name": "Mine", "background": "#000000", "foreground": "#FFFFFF" }
    ],
    "actions": [],
}
`

const terminalSection = `terminal:
  defaults:
    opacity: 80
    font:
      face: Cascadia Code
  profiles:
    - name: PowerShell
      startingDirectory: 'C:\Code'
    - name: Dev
      commandline: cmd.exe /k dev.cmd
  schemes:
    - name: Mine
      background: "#101010"
    - name: Night
      black: "#000001"
      red: "#000002"
      green: "#000003"
      yellow: "#000004"
      blue: "#000005"
      purple: "#000006"
      cyan: "#000007"
      white: "#000008"
      brightBlack: "#000009"
      brightRed: "#00000A"
      brightGreen: "#00000B"
      brightYellow: "#00000C"
      brightBlue: "#00000D"
      brightPurple: "#00000E"
      brightCyan: "#00000F"
      brightWhite: "#000010"
`

var _ = Describe("Windows Terminal settings", func() {
	var host *windowsHost
	var store, preview, unpackaged string

	BeforeEach(func() {
		host = newWindowsHost()
		files := terminalFiles(host.home)
		store, preview, unpackaged = files[0].path, files[1].path, files[2].path
	})

	write := func(path, content string) {
		GinkgoHelper()
		Expect(os.MkdirAll(filepath.Dir(path), 0o750)).To(Succeed())
		Expect(os.WriteFile(path, []byte(content), 0o600)).To(Succeed())
	}
	read := func(path string) string {
		GinkgoHelper()
		content, err := fs.ReadFile(os.DirFS(filepath.Dir(path)), filepath.Base(path))
		Expect(err).NotTo(HaveOccurred())
		return string(content)
	}
	backups := func(path string) []string {
		matches, err := filepath.Glob(path + ".devex-backup-*")
		Expect(err).NotTo(HaveOccurred())
		return matches
	}
	apply := func() (sdk.Response, string, error) {
		return host.run(terminalCommand, map[string]any{"apply": true})
	}
	restore := func() (sdk.Response, string, error) {
		GinkgoHelper()
		records := host.records(terminalCommand)
		Expect(records).NotTo(BeEmpty())
		return host.run(terminalCommand, map[string]any{"restore": records[0]})
	}

	DescribeTable("does nothing without settings to merge", func(config string) {
		write(store, storeSettings)
		if config != "" {
			host.writeConfig(config)
		}
		response, _, err := apply()
		Expect(err).NotTo(HaveOccurred())
		Expect(response.Results).To(HaveLen(1))
		Expect(response.Results[0].Status).To(BeElementOf(sdk.StatusSkipped, sdk.StatusAlreadyInstalled))
		Expect(read(store)).To(Equal(storeSettings))
		Expect(backups(store)).To(BeEmpty())
		Expect(host.records(terminalCommand)).To(BeEmpty())
	},
		Entry("no file", ""),
		Entry("the shipped null section", "features: null\nterminal: null\n"),
		Entry("an empty section", "terminal: {}\n"),
	)

	It("is refused outside Windows and with arguments", func() {
		plugin := NewSystemSetupPlugin()
		plugin.goos = "linux"
		_, _, err := host.runPlugin(plugin, sdktest.NewRequest(terminalCommand).Build())
		Expect(err).To(MatchError(ContainSubstring("only available on Windows")))
		plugin.goos = "windows"
		_, _, err = host.runPlugin(plugin, sdktest.NewRequest(terminalCommand).Item(SystemItem{ID: "x"}).Build())
		Expect(err).To(MatchError(ContainSubstring("no positional arguments")))
	})

	DescribeTable("refuses an unclear configuration", func(section, problem string) {
		write(store, storeSettings)
		host.writeConfig("terminal:\n" + section)
		_, _, err := apply()
		Expect(err).To(MatchError(ContainSubstring(problem)))
		Expect(read(store)).To(Equal(storeSettings))
	},
		Entry("an unknown key", "  default: {}\n", `unknown key "default"`),
		Entry("an unknown profile key", "  defaults: {opacty: 80}\n", `unknown key "opacty"`),
		Entry("an unknown font key", "  defaults: {font: {name: x}}\n", `defaults: font has the unknown key "name"`),
		Entry("a font that is not a list of keys", "  defaults: {font: Consolas}\n", "font must be keys or null"),
		Entry("a color lost to a YAML comment", "  defaults:\n    background: #101010\n", "background has no value"),
		Entry("a name for every profile", "  defaults: {name: x}\n", "defaults can't set name"),
		Entry("a profile without a name", "  profiles: [{opacity: 80}]\n", "needs a name or a guid"),
		Entry("a name that is not a text", "  profiles: [{name: 5}]\n", "name must be text"),
		Entry("a number in quotes", "  defaults: {opacity: '80'}\n", "opacity must be number"),
		Entry("a null where Windows Terminal has no use for it", "  defaults: {opacity: null}\n", "opacity must be number"),
		Entry("a number that JSON doesn't have", "  defaults: {opacity: .nan}\n", "not a number"),
		Entry("an environment variable that is a number", "  defaults: {environment: {PORT: 8080}}\n", "defaults: environment: PORT must be text"),
		Entry("a font axis that is a text", "  defaults: {font: {axes: {wght: bold}}}\n", "axes: wght must be number"),
		Entry("a font feature with a fraction", "  defaults: {font: {features: {liga: 0.5}}}\n", "features: liga must be whole number"),
		Entry("a bell style that is no text", "  defaults: {bellStyle: [window, 5]}\n", "bellStyle: entry 2 must be text"),
		Entry("a bell sound that is no text", "  profiles: [{name: a, bellSound: [true]}]\n", "bellSound: entry 1 must be text"),
		Entry("a guid without braces", "  profiles: [{guid: 61c54bbd}]\n", "guid must look like"),
		Entry("a profile listed twice", "  profiles: [{name: a}, {name: a}]\n", "a is listed twice"),
		Entry("a profile listed with and without its source", "  profiles: [{name: a, source: x}, {name: a}]\n", "a is listed twice"),
		Entry("a profile listed twice with its source", "  profiles: [{name: a, source: x}, {name: a, source: x}]\n", "a is listed twice"),
		Entry("a source that is taken away", "  profiles: [{name: a, source: null}]\n", "source must be text"),
		Entry("an empty source", "  profiles: [{name: a, source: ''}]\n", "source must not be empty"),
		Entry("two entries about one profile", "  profiles: [{name: PowerShell}, {guid: '{574E775E-4f2a-5b96-ac1e-a2962a402336}'}]\n", "two entries of the configuration are about its profile"),
		Entry("two entries about one new profile", "  profiles: [{guid: '{00000000-0000-0000-0000-000000000001}', name: New}, {name: New}]\n", "two entries of the configuration are about its profile New"),
		Entry("a scheme listed twice", "  schemes: [{name: a}, {name: a}]\n", "a is listed twice"),
		Entry("a scheme without a name", "  schemes: [{red: '#FF0000'}]\n", "needs a name"),
		Entry("a color that isn't one", "  schemes: [{name: a, red: red}]\n", "red must be a color"),
		Entry("a new scheme with colors missing", "  schemes: [{name: New, red: '#FF0000'}]\n", "the new color scheme New has no black"),
		Entry("a guid that no profile has", "  profiles: [{guid: '{00000000-0000-0000-0000-000000000000}', opacity: 80}]\n", "add a name to create one"),
	)

	It("previews every change and makes none", func() {
		write(store, storeSettings)
		host.writeConfig(terminalSection)
		response, output, err := host.run(terminalCommand, nil)
		Expect(err).NotTo(HaveOccurred())
		Expect(output).To(SatisfyAll(
			ContainSubstring("Windows Terminal: "+store),
			ContainSubstring("defaults › opacity: 90 → 80"),
			ContainSubstring(`defaults › font › face: "Consolas" → "Cascadia Code"`),
			ContainSubstring(`profiles › PowerShell › startingDirectory: (not set) → "C:\\Code"`),
			ContainSubstring(`profiles › Dev: add {"guid":"`+newProfileGUID("Dev", "")+`","name":"Dev"`),
			ContainSubstring(`schemes › Mine › background: "#000000" → "#101010"`),
			ContainSubstring("schemes › Night: add"),
			ContainSubstring("run: devex plugin run system-setup terminal --apply"),
		))
		Expect(statusOf(response, "Windows Terminal")).To(Equal(sdk.StatusPlanned))
		_, output, err = host.run(terminalCommand, map[string]any{"apply": true, "dry_run": true})
		Expect(err).NotTo(HaveOccurred())
		Expect(output).To(ContainSubstring("Dry run: nothing was changed"))
		Expect(read(store)).To(Equal(storeSettings))
		Expect(backups(store)).To(BeEmpty())
		Expect(host.records(terminalCommand)).To(BeEmpty())
	})

	DescribeTable("changes only what is configured, and restores the file byte for byte", func(convert func(string) string) {
		original := convert(storeSettings)
		write(store, original)
		host.writeConfig(terminalSection)
		response, output, err := apply()
		Expect(err).NotTo(HaveOccurred())
		Expect(statusOf(response, "Windows Terminal")).To(Equal(sdk.StatusInstalled))
		guid := newProfileGUID("Dev", "")
		want := strings.NewReplacer(
			`"Consolas"`, `"Cascadia Code"`, `"opacity": 90`, `"opacity": 80`, `"#000000"`, `"#101010"`,
			`"Windows.Terminal.PowershellCore"`, `"Windows.Terminal.PowershellCore",
                "startingDirectory": "C:\\Code"`,
			`            }
            // more profiles go here`, `            },
            // more profiles go here
            {
                "guid": "`+guid+`",
                "name": "Dev",
                "commandline": "cmd.exe /k dev.cmd"
            }`,
		).Replace(storeSettings)
		before, _, _ := strings.Cut(convert(want), `"schemes":`)
		Expect(read(store)).To(HavePrefix(before))
		Expect(read(store)).To(ContainSubstring(`"brightWhite": "#000010"`))
		Expect(backups(store)).To(HaveLen(1))
		Expect(read(backups(store)[0])).To(Equal(original))
		Expect(output).To(ContainSubstring("--restore=" + powershellQuote(host.records(terminalCommand)[0])))

		By("changing nothing the second time")
		changed := read(store)
		response, _, err = apply()
		Expect(err).NotTo(HaveOccurred())
		Expect(statusOf(response, "Windows Terminal")).To(Equal(sdk.StatusAlreadyInstalled))
		Expect(read(store)).To(Equal(changed))
		Expect(backups(store)).To(HaveLen(1))
		Expect(host.records(terminalCommand)).To(HaveLen(1))

		By("undoing it")
		_, output, err = host.run(terminalCommand, map[string]any{"restore": host.records(terminalCommand)[0], "dry_run": true})
		Expect(err).NotTo(HaveOccurred())
		Expect(output).To(ContainSubstring("defaults › opacity: 80 → 90"))
		Expect(read(store)).To(Equal(changed))
		response, _, err = restore()
		Expect(err).NotTo(HaveOccurred())
		Expect(statusOf(response, "Windows Terminal")).To(Equal(sdk.StatusInstalled))
		Expect(read(store)).To(Equal(original))

		By("finding nothing left to undo")
		response, _, err = restore()
		Expect(err).NotTo(HaveOccurred())
		Expect(statusOf(response, "Windows Terminal")).To(Equal(sdk.StatusAlreadyInstalled))
	},
		Entry("with LF", func(s string) string { return s }),
		Entry("with CRLF and a byte order mark", func(s string) string { return "\ufeff" + strings.ReplaceAll(s, "\n", "\r\n") }),
	)

	DescribeTable("restores other layouts byte for byte", func(original string) {
		write(store, original)
		host.writeConfig("terminal:\n  defaults: {opacity: 80, font: {size: 11}}\n  profiles: [{name: Dev}]\n")
		_, _, err := apply()
		Expect(err).NotTo(HaveOccurred())
		Expect(read(store)).NotTo(Equal(original))
		_, _, err = restore()
		Expect(err).NotTo(HaveOccurred())
		Expect(read(store)).To(Equal(original))
	},
		Entry("empty defaults and list", "{\n  \"profiles\": {\n    \"defaults\": {},\n    \"list\": []\n  }\n}\n"),
		Entry("only comments in them", "{\n\t\"profiles\": {\n\t\t\"defaults\": {\n\t\t\t// none\n\t\t},\n\t\t\"list\": [\n\t\t\t/* none */\n\t\t]\n\t}\n}"),
		Entry("one line", `{"profiles": {"defaults": {"opacity": 90}, "list": [{"name": "A"}]}}`),
		Entry("nothing at all", "{}"),
		Entry("no profiles yet", "{\n  \"theme\": \"dark\" // mine\n}"),
		Entry("trailing commas", "{\n  \"profiles\": {\n    \"defaults\": {\n      \"opacity\": 90,\n    },\n    \"list\": [\n      {\n        \"name\": \"A\", // mine\n      },\n    ],\n  },\n}\n"),
	)

	edit := func(old, changed string) {
		GinkgoHelper()
		content := read(store)
		Expect(strings.Count(content, old)).To(Equal(1), old)
		write(store, strings.Replace(content, old, changed, 1))
	}

	It("does not let a comment swallow the next setting when it restores", func() {
		write(store, `{"profiles": {"defaults": {}}}`)
		host.writeConfig("terminal:\n  defaults: {opacity: 80}\n")
		_, _, err := apply()
		Expect(err).NotTo(HaveOccurred())
		write(store, "{\"profiles\": {\"defaults\": {\n  // keep\n  \"opacity\": 80, \"padding\": \"8\"}}}")
		_, _, err = restore()
		Expect(err).NotTo(HaveOccurred())
		Expect(read(store)).To(Equal("{\"profiles\": {\"defaults\": {\n  // keep\n \"padding\": \"8\"}}}"))
	})

	It("restores the profile it changed when another one has the same name", func() {
		original := `{"profiles": {"list": [{"name": "Work", "opacity": 80}, {"name": "Work", "source": "WSL", "opacity": 90}]}}`
		write(store, original)
		host.writeConfig("terminal:\n  profiles: [{name: Work, source: WSL, opacity: 80}]\n")
		_, _, err := apply()
		Expect(err).NotTo(HaveOccurred())
		changed := read(store)
		edit(`{"name": "Work", "opacity": 80}`, `{"name": "Work", "source": "WSL", "opacity": 80}`)
		_, output, err := restore()
		Expect(err).NotTo(HaveOccurred())
		Expect(output).To(ContainSubstring("there are 2 with this name now"))
		write(store, changed)
		_, _, err = restore()
		Expect(err).NotTo(HaveOccurred())
		Expect(read(store)).To(Equal(original))
	})

	It("tells profiles with one name apart by their source", func() {
		original := `{"profiles": {"list": [{"name": "Work", "source": "A"}, {"name": "Work", "source": "B"}]}}`
		write(store, original)
		host.writeConfig("terminal:\n  profiles:\n" +
			"    - {name: Work, source: A, opacity: 70}\n    - {name: Work, source: B, opacity: 80}\n" +
			"    - {name: New, source: A}\n    - {name: New, source: B}\n")
		_, _, err := apply()
		Expect(err).NotTo(HaveOccurred())
		Expect(read(store)).To(MatchJSON(`{"profiles": {"list": [
			{"name": "Work", "source": "A", "opacity": 70}, {"name": "Work", "source": "B", "opacity": 80},
			{"name": "New", "source": "A", "guid": "` + newProfileGUID("New", "A") + `"},
			{"name": "New", "source": "B", "guid": "` + newProfileGUID("New", "B") + `"}]}}`))
		Expect(newProfileGUID("New", "A")).NotTo(Equal(newProfileGUID("New", "B")))
		_, output, err := apply()
		Expect(err).NotTo(HaveOccurred())
		Expect(output).To(ContainSubstring("Nothing to change"))
		_, _, err = restore()
		Expect(err).NotTo(HaveOccurred())
		Expect(read(store)).To(Equal(original))
	})

	It("finds a profile it added after the user renamed it", func() {
		write(store, `{"profiles": {"list": []}}`)
		host.writeConfig("terminal:\n  profiles: [{name: Dev, commandline: cmd.exe}]\n")
		_, _, err := apply()
		Expect(err).NotTo(HaveOccurred())
		first := host.records(terminalCommand)
		edit(`"Dev"`, `"Mine"`)
		renamed := read(store)
		_, output, err := apply()
		Expect(err).NotTo(HaveOccurred())
		Expect(output).To(ContainSubstring(`name: "Mine" → "Dev"`))
		Expect(read(store)).To(MatchJSON(`{"profiles": {"list": [{"name": "Dev", "guid": "` + newProfileGUID("Dev", "") + `", "commandline": "cmd.exe"}]}}`))
		records := slices.DeleteFunc(host.records(terminalCommand), func(path string) bool { return slices.Contains(first, path) })
		Expect(records).To(HaveLen(1))
		_, _, err = host.run(terminalCommand, map[string]any{"restore": records[0]})
		Expect(err).NotTo(HaveOccurred())
		Expect(read(store)).To(Equal(renamed))
	})

	DescribeTable("keeps a comment beside the colon when it restores", func(comment string) {
		write(store, `{"profiles": {"defaults": {}}}`)
		host.writeConfig("terminal:\n  defaults: {opacity: 80}\n")
		_, _, err := apply()
		Expect(err).NotTo(HaveOccurred())
		edit(`"opacity": 80`, comment)
		edited := read(store)
		_, output, err := restore()
		Expect(err).NotTo(HaveOccurred())
		Expect(output).To(ContainSubstring("it has a comment now, so it stays"))
		Expect(read(store)).To(Equal(edited))
	},
		Entry("before it", `"opacity" /* mine */: 80`),
		Entry("after it", `"opacity": /* mine */ 80`),
	)

	It("does not print the values of environment variables", func() {
		write(store, `{"profiles": {"list": [{"name": "Old", "environment": {"TOKEN": "secret-1"}}, {"name": "Odd", "environment": "secret-2"}]}}`)
		host.writeConfig("terminal:\n  defaults: {environment: {TOKEN: secret-3}}\n  profiles:\n" +
			"    - {name: Old, environment: {TOKEN: secret-4, MORE: secret-5}}\n" +
			"    - {name: Odd, environment: {TOKEN: secret-6}}\n" +
			"    - {name: New, environment: {TOKEN: secret-7}}\n")
		_, preview, err := host.run(terminalCommand, nil)
		Expect(err).NotTo(HaveOccurred())
		Expect(preview).To(ContainSubstring(`profiles › Old › environment › TOKEN: "(hidden)" → "(hidden)"`))
		Expect(preview).To(ContainSubstring(`"environment":{"TOKEN":"(hidden)"}`))
		_, applied, err := apply()
		Expect(err).NotTo(HaveOccurred())
		for _, secret := range []string{"secret-3", "secret-4", "secret-5", "secret-6", "secret-7"} {
			Expect(read(store)).To(ContainSubstring(secret))
		}
		_, restored, err := restore()
		Expect(err).NotTo(HaveOccurred())
		Expect(read(store)).To(ContainSubstring("secret-1"))
		Expect(preview + applied + restored).NotTo(ContainSubstring("secret-"))
	})

	DescribeTable("keeps an added profile that was edited since", func(old, changed string) {
		write(store, storeSettings)
		host.writeConfig("terminal:\n  profiles: [{name: Dev, commandline: cmd.exe}]\n")
		_, _, err := apply()
		Expect(err).NotTo(HaveOccurred())
		edit(old, changed)
		edited := read(store)
		response, _, err := restore()
		Expect(err).NotTo(HaveOccurred())
		Expect(statusOf(response, "Windows Terminal")).To(Equal(sdk.StatusSkipped))
		Expect(read(store)).To(Equal(edited))
	},
		Entry("hidden", `"name": "Dev",`, `"name": "Dev", "hidden": true,`),
		Entry("with a comment", `"name": "Dev",`, `"name": "Dev", // mine`),
		Entry("with another value", `"cmd.exe"`, `"pwsh.exe"`),
	)

	It("stops when a change would lose a comment", func() {
		content := "{\"profiles\": {\"defaults\": {\"colorScheme\": {\"dark\": \"A\", /* for the beamer */ \"light\": \"B\"}}}}"
		write(store, content)
		host.writeConfig("terminal:\n  defaults: {colorScheme: Campbell}\n")
		_, _, err := apply()
		Expect(err).To(MatchError(ContainSubstring("defaults › colorScheme has comments inside that would be lost")))
		Expect(read(store)).To(Equal(content))
	})

	It("writes null where Windows Terminal takes it", func() {
		write(store, `{"profiles": {"defaults": {"tabColor": "#000000"}}}`)
		host.writeConfig("terminal:\n  defaults: {tabColor: null, closeOnExit: false}\n")
		_, _, err := apply()
		Expect(err).NotTo(HaveOccurred())
		Expect(read(store)).To(MatchJSON(`{"profiles": {"defaults": {"tabColor": null, "closeOnExit": false}}}`))
	})

	It("sets purple in a scheme that calls it magenta", func() {
		original := `{"schemes": [{"name": "Mine", "magenta": "#000000", "purple": "#000000", "brightMagenta": "#000000"}]}`
		write(store, original)
		host.writeConfig("terminal:\n  schemes: [{name: Mine, purple: '#111111', brightPurple: '#222222'}]\n")
		_, _, err := apply()
		Expect(err).NotTo(HaveOccurred())
		Expect(read(store)).To(MatchJSON(`{"schemes": [{"name": "Mine", "magenta": "#111111", "purple": "#111111", "brightMagenta": "#222222"}]}`))
		response, _, err := apply()
		Expect(err).NotTo(HaveOccurred())
		Expect(statusOf(response, "Windows Terminal")).To(Equal(sdk.StatusAlreadyInstalled))
		_, _, err = restore()
		Expect(err).NotTo(HaveOccurred())
		Expect(read(store)).To(Equal(original))
	})

	It("accepts two versions that share one file", func() {
		write(store, storeSettings)
		Expect(os.MkdirAll(filepath.Dir(preview), 0o750)).To(Succeed())
		if err := os.Symlink(store, preview); err != nil {
			Skip("this user can't make symbolic links")
		}
		host.writeConfig(terminalSection)
		response, _, err := apply()
		Expect(err).NotTo(HaveOccurred())
		Expect(statusOf(response, "Windows Terminal")).To(Equal(sdk.StatusInstalled))
		Expect(statusOf(response, "Windows Terminal Preview")).To(Equal(sdk.StatusAlreadyInstalled))
		_, _, err = restore()
		Expect(err).NotTo(HaveOccurred())
		Expect(read(store)).To(Equal(storeSettings))
	})

	It("fills in the sections that a new settings file doesn't have", func() {
		write(unpackaged, "{}")
		host.writeConfig("terminal:\n  defaults: {opacity: 80}\n  profiles: [{name: Dev}]\n")
		_, _, err := apply()
		Expect(err).NotTo(HaveOccurred())
		Expect(read(unpackaged)).To(MatchJSON(`{"profiles":{"defaults":{"opacity":80},"list":[{"name":"Dev","guid":"` + newProfileGUID("Dev", "") + `"}]}}`))
	})

	It("changes every installed version, and none when one can't be read", func() {
		for _, path := range []string{store, preview, unpackaged} {
			write(path, storeSettings)
		}
		write(preview, `{ "profiles": `)
		host.writeConfig(terminalSection)
		_, _, err := apply()
		Expect(err).To(MatchError(SatisfyAll(ContainSubstring("Windows Terminal Preview was not changed"), ContainSubstring("not valid JSON"))))
		Expect(read(store)).To(Equal(storeSettings))
		Expect(backups(store)).To(BeEmpty())
		Expect(host.records(terminalCommand)).To(BeEmpty())

		write(preview, storeSettings)
		response, _, err := apply()
		Expect(err).NotTo(HaveOccurred())
		Expect(response.Results).To(HaveLen(3))
		Expect(read(preview)).To(Equal(read(store)))
		Expect(read(unpackaged)).To(Equal(read(store)))
		_, _, err = restore()
		Expect(err).NotTo(HaveOccurred())
		Expect(read(preview)).To(Equal(storeSettings))
	})

	DescribeTable("stops at a file it doesn't understand", func(content, problem string) {
		write(store, content)
		host.writeConfig(terminalSection)
		_, _, err := apply()
		Expect(err).To(MatchError(ContainSubstring(problem)))
		Expect(read(store)).To(Equal(content))
		Expect(backups(store)).To(BeEmpty())
	},
		Entry("empty", "", "not valid JSON"),
		Entry("a list", "[]", "does not hold a JSON object"),
		Entry("the old list of profiles", `{"profiles": []}`, "profiles has an unexpected format"),
		Entry("schemes that are no list", `{"schemes": {}}`, "schemes is not a list"),
		Entry("two schemes with the name", `{"profiles": {"list": [{"name": "PowerShell"}]}, "schemes": [{"name": "Mine"}, {"name": "Mine"}]}`, "2 color schemes called Mine"),
		Entry("two profiles with the name", `{"profiles": {"list": [{"name": "PowerShell"}, {"name": "PowerShell"}]}}`, "2 profiles called PowerShell; add the guid"),
	)

	It("leaves a file alone that it may not write", func() {
		write(store, storeSettings)
		Expect(os.Chmod(store, 0o400)).To(Succeed())
		DeferCleanup(os.Chmod, store, fs.FileMode(0o600))
		if file, err := os.OpenFile(store, os.O_RDWR, 0); err == nil {
			_ = file.Close()
			Skip("this user can write read-only files")
		}
		write(preview, storeSettings)
		host.writeConfig(terminalSection)
		response, output, err := apply()
		Expect(err).To(HaveOccurred(), "a failed file fails the command")
		Expect(output).To(ContainSubstring("Windows Terminal was not changed"))
		Expect(statusOf(response, "Windows Terminal")).To(Equal(sdk.StatusFailed))
		Expect(statusOf(response, "Windows Terminal Preview")).To(Equal(sdk.StatusInstalled))
		Expect(read(store)).To(Equal(storeSettings))
		Expect(backups(store)).To(BeEmpty())
		var record terminalRecord
		Expect(json.Unmarshal([]byte(read(host.records(terminalCommand)[0])), &record)).To(Succeed())
		Expect(record.Files).To(HaveLen(1))
		Expect(record.Files[0].Path).To(Equal(preview))
		Expect(record.Files[0].Backup).To(Equal(backups(preview)[0]))
	})

	It("does not overwrite a file that another program just saved", func() {
		write(store, storeSettings)
		file := terminalFile{path: store, old: []byte("{}"), edited: []byte(`{"a":1}`)}
		_, err := file.save()
		Expect(err).To(MatchError(ContainSubstring("another program changed the file")))
		Expect(read(store)).To(Equal(storeSettings))
	})

	It("keeps what was changed after DevEx when it restores", func() {
		write(store, storeSettings)
		host.writeConfig(terminalSection)
		_, _, err := apply()
		Expect(err).NotTo(HaveOccurred())
		write(store, strings.NewReplacer(`"opacity": 80`, `"opacity": 50`, `"name": "Dev",`, `"name": "Dev", "tabTitle": "mine",`, `"copyOnSelect": true`, `"copyOnSelect": false`).Replace(read(store)))
		response, output, err := restore()
		Expect(err).NotTo(HaveOccurred())
		Expect(statusOf(response, "Windows Terminal")).To(Equal(sdk.StatusInstalled))
		Expect(output).To(SatisfyAll(
			ContainSubstring("defaults › opacity: it was changed since DevEx set it, so it stays"),
			ContainSubstring("profiles › Dev: it was changed since DevEx added it, so it stays"),
		))
		Expect(read(store)).To(SatisfyAll(
			ContainSubstring(`"opacity": 50`), ContainSubstring(`"tabTitle": "mine"`), ContainSubstring(`"copyOnSelect": false`),
			ContainSubstring(`"Consolas"`), Not(ContainSubstring("Night")), Not(ContainSubstring("startingDirectory")),
		))
		response, _, err = restore()
		Expect(err).NotTo(HaveOccurred())
		Expect(statusOf(response, "Windows Terminal")).To(Equal(sdk.StatusSkipped))
	})

	It("says so when Windows Terminal has no settings file yet", func() {
		host.writeConfig(terminalSection)
		response, output, err := apply()
		Expect(err).NotTo(HaveOccurred())
		Expect(output).To(ContainSubstring("open it once"))
		Expect(statusOf(response, terminalCommand)).To(Equal(sdk.StatusSkipped))
	})

	DescribeTable("refuses a file that is not a terminal record", func(content, problem string) {
		write(store, storeSettings)
		path := filepath.Join(GinkgoT().TempDir(), "record.json")
		write(path, strings.ReplaceAll(content, "STORE", strings.ReplaceAll(store, `\`, `\\`)))
		_, _, err := host.run(terminalCommand, map[string]any{"restore": path})
		Expect(err).To(MatchError(ContainSubstring(problem)))
		Expect(read(store)).To(Equal(storeSettings))
	},
		Entry("another command's record", `{"version":1,"command":"features","items":[]}`, "is not a DevEx terminal record"),
		Entry("another file", `{"version":1,"command":"terminal","files":[{"path":"C:\\Windows\\win.ini","changes":[]}]}`, "is not a settings file of Windows Terminal"),
		Entry("a broken value", `{"version":1,"command":"terminal","files":[{"path":"STORE","changes":[{"section":"defaults","key":["a"],"new":"{"}]}]}`, "bad change"),
		Entry("a broken earlier value", `{"version":1,"command":"terminal","files":[{"path":"STORE","changes":[{"section":"defaults","key":["a"],"old":"{","new":"1"}]}]}`, "bad change"),
		Entry("a part of the file that DevEx never adds", `{"version":1,"command":"terminal","files":[{"path":"STORE","changes":[{"section":"settings","key":["actions"],"new":"[]"}]}]}`, "bad change"),
		Entry("an unknown section", `{"version":1,"command":"terminal","files":[{"path":"STORE","changes":[{"section":"actions","name":"a","new":"1"}]}]}`, "bad change"),
	)

	It("describes the same plan", func() {
		plugin := NewSystemSetupPlugin()
		plugin.goos = "windows"
		describe := func() sdk.Description {
			GinkgoHelper()
			description, err := sdktest.DescribeProvider(GinkgoT().Context(), plugin, sdktest.NewRequest("describe").TargetCommand(terminalCommand).Build())
			Expect(err).NotTo(HaveOccurred())
			return description
		}
		Expect(describe().Notes).To(ContainElement(ContainSubstring("No Windows Terminal settings are configured")))
		host.writeConfig("terminal:\n  defaults: {opacity: 80}\n")
		Expect(describe().Notes).To(ContainElement("No Windows Terminal settings file found"))
		write(store, storeSettings)
		Expect(describe().Actions).To(Equal([]sdk.PlannedAction{{Kind: sdk.ActionFile, Target: store, Scope: sdk.ScopeUser, Detail: "Change defaults › opacity"}}))
		_, _, err := apply()
		Expect(err).NotTo(HaveOccurred())
		Expect(describe().AlreadySatisfied).To(BeTrue())
	})
})
