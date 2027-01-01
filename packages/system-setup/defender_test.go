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

const (
	defenderHome = `C:\Users\alice`
	defenderCode = "defender:\n  exclude:\n    - C:\\Code\n"
)

// fakeDefender answers the two defender scripts from a list of exclusions.
type fakeDefender struct {
	*windowsHost
	excluded []string
	managed  bool
	refuse   string   // the error for every change
	ignore   bool     // changes have no effect
	unread   string   // why the exclusions can't be read after a change
	applied  []string // folders that were added or removed
}

func newFakeDefender() *fakeDefender {
	d := &fakeDefender{windowsHost: newWindowsHost()}
	old := realFolder
	realFolder = func(folder string) (string, error) { return folder, nil }
	DeferCleanup(func() { realFolder = old })
	d.answer = func(script string, input []byte) ([]any, error) {
		if script == defenderInspectScript {
			lines := []any{map[string]any{"managed": d.managed}}
			for _, path := range d.excluded {
				if d.elevated {
					lines = append(lines, map[string]any{"path": path})
				}
			}
			return lines, nil
		}
		Expect(script).To(Equal(defenderApplyScript))
		Expect(d.elevated).To(BeTrue(), "only an administrator can change exclusions")
		return d.change(input), nil
	}
	return d
}

func (d *fakeDefender) has(path string) bool {
	for _, other := range d.excluded {
		if strings.EqualFold(strings.TrimRight(other, `\`), path) {
			return true
		}
	}
	return false
}

func (d *fakeDefender) change(input []byte) []any {
	var request struct {
		Paths  []string
		Remove bool
	}
	Expect(json.Unmarshal(input, &request)).To(Succeed())
	lines := make([]any, 0, len(request.Paths))
	for _, path := range request.Paths {
		before := d.has(path)
		d.applied = append(d.applied, path)
		switch {
		case d.refuse != "" || d.ignore:
		case request.Remove:
			kept := []string{}
			for _, other := range d.excluded {
				if !strings.EqualFold(strings.TrimRight(other, `\`), path) {
					kept = append(kept, other)
				}
			}
			d.excluded = kept
		case !before:
			d.excluded = append(d.excluded, path)
		}
		lines = append(lines, map[string]any{"path": path, "before": before, "after": d.unread == "" && d.has(path), "error": d.refuse, "unread": d.unread})
	}
	return lines
}

func (d *fakeDefender) added(file string) []string {
	GinkgoHelper()
	return d.record(file).Added
}

func (d *fakeDefender) record(file string) defenderRecord {
	GinkgoHelper()
	data, err := fs.ReadFile(os.DirFS(filepath.Dir(file)), filepath.Base(file))
	Expect(err).NotTo(HaveOccurred())
	var record defenderRecord
	Expect(json.Unmarshal(data, &record)).To(Succeed())
	return record
}

// before runs do just before the change of an apply or restore reaches Windows.
func (d *fakeDefender) before(do func()) {
	answer := d.answer
	d.answer = func(script string, input []byte) ([]any, error) {
		if script == defenderApplyScript {
			do()
		}
		return answer(script, input)
	}
}

func writeDefenderConfig(config string) string {
	GinkgoHelper()
	path := filepath.Join(GinkgoT().TempDir(), "config.yaml")
	Expect(os.WriteFile(path, []byte(config), 0o600)).To(Succeed())
	return path
}

var _ = Describe("Defender record", func() {
	It("only claims what an apply surely added", func() {
		record := defenderRecord{Pending: []string{"added", "unread", "blocked", "others", "unsure", "unreported"}}
		record.confirm(map[string]defenderReport{
			"added":   {After: true},
			"unread":  {Unread: "hidden"},
			"blocked": {Error: "denied"},
			"others":  {Before: true, After: true},
			"unsure":  {After: true, Error: "failed"},
		})
		Expect(record.Added).To(Equal([]string{"added"}))
		Expect(record.Pending).To(Equal([]string{"unread", "unsure", "unreported"}))
		Expect(sameFolder(`C:\Kö`, `c:\kÖ`)).To(BeTrue())
		Expect(sameFolder(`C:\K`, "C:\\\u212a")).To(BeFalse())
	})
})

var _ = Describe("Defender exclusions", func() {
	var windows *fakeDefender

	BeforeEach(func() { windows = newFakeDefender() })

	apply := func() (sdk.Response, string, error) {
		return windows.run(defenderCommand, map[string]any{"apply": true})
	}

	DescribeTable("excludes nothing by default", func(config string) {
		windows.elevated = true
		if config != "" {
			windows.writeConfig(config)
		}
		response, _, err := apply()
		Expect(err).NotTo(HaveOccurred())
		Expect(response.Results).To(HaveLen(1))
		Expect(statusOf(response, defenderCommand)).To(Equal(sdk.StatusSkipped))
		Expect(windows.plans).To(BeEmpty())
		Expect(windows.records(defenderCommand)).To(BeEmpty())
	},
		Entry("no file", ""),
		Entry("the shipped null section", "features: null\ndefender: null\n"),
		Entry("an empty section", "defender: {}\n"),
		Entry("an empty list", "defender:\n  exclude: []\n"),
	)

	It("ignores a section in the configuration that comes with DevEx", func() {
		windows.elevated = true
		shipped := filepath.Join(sdk.PathsForHome(windows.home).Defaults(), "system", "windows", "config.yaml")
		Expect(os.MkdirAll(filepath.Dir(shipped), 0o750)).To(Succeed())
		Expect(os.WriteFile(shipped, []byte(defenderCode), 0o600)).To(Succeed())
		response, _, err := apply()
		Expect(err).NotTo(HaveOccurred())
		Expect(statusOf(response, defenderCommand)).To(Equal(sdk.StatusSkipped))
		Expect(windows.excluded).To(BeEmpty())
	})

	It("is refused outside Windows and with arguments", func() {
		plugin := NewSystemSetupPlugin()
		plugin.goos = "darwin"
		_, _, err := windows.runPlugin(plugin, sdktest.NewRequest(defenderCommand).Build())
		Expect(err).To(MatchError(ContainSubstring("only available on Windows")))
		plugin.goos = "windows"
		_, _, err = windows.runPlugin(plugin, sdktest.NewRequest(defenderCommand).Item(SystemItem{ID: `C:\Code`}).Build())
		Expect(err).To(MatchError(ContainSubstring("no positional arguments")))
	})

	DescribeTable("refuses the whole configuration", func(section, problem string) {
		windows.elevated = true
		windows.writeConfig("defender:\n" + section)
		_, _, err := apply()
		Expect(err).To(MatchError(ContainSubstring(problem)))
		Expect(windows.plans).To(BeEmpty())
	},
		Entry("with an unknown key", "  exclusions: ['C:\\Code']\n", `unknown key "exclusions"`),
		Entry("with one bad folder", "  exclude: ['C:\\Code', 'D:\\']\n", `DevEx does not exclude this folder from scanning: D:\ is a whole drive`),
		Entry("with a folder listed twice", "  exclude: ['C:\\Code', 'c:/code/']\n", "is listed twice"),
		Entry("with an empty entry", "  exclude:\n    -\n", "an entry is empty"),
	)

	DescribeTable("says in the preview that scanning stops", func(elevated bool, text string) {
		windows.elevated = elevated
		windows.writeConfig(defenderCode)
		response, output, err := windows.run(defenderCommand, nil)
		Expect(err).NotTo(HaveOccurred())
		Expect(output).To(SatisfyAll(
			ContainSubstring(`C:\Code: Defender stops scanning this folder and everything in it. It no longer finds malware there`),
			ContainSubstring(text),
			ContainSubstring("Run as administrator and run: devex plugin run system-setup defender --apply"),
		))
		Expect(statusOf(response, `C:\Code`)).To(Equal(sdk.StatusPlanned))
		_, output, err = windows.run(defenderCommand, map[string]any{"apply": true, "dry_run": true})
		Expect(err).NotTo(HaveOccurred())
		Expect(output).To(ContainSubstring("Dry run: nothing was changed"))
		Expect(windows.applied).To(BeEmpty())
		Expect(windows.records(defenderCommand)).To(BeEmpty())
	},
		Entry("as an administrator", true, ""),
		Entry("in a normal terminal, which can't see the exclusions", false, "unless it already does"),
	)

	It("adds what is missing, records it, and removes only that", func() {
		windows.elevated = true
		windows.excluded = []string{`C:\MINE\`, `D:\more`}
		windows.writeConfig("defender:\n  exclude: ['c:/code', 'C:\\Mine']\n")
		response, output, err := apply()
		Expect(err).NotTo(HaveOccurred())
		Expect(windows.applied).To(Equal([]string{`C:\code`}))
		Expect(windows.excluded).To(Equal([]string{`C:\MINE\`, `D:\more`, `C:\code`}))
		Expect(statusOf(response, `C:\code`)).To(Equal(sdk.StatusInstalled))
		Expect(statusOf(response, `C:\Mine`)).To(Equal(sdk.StatusAlreadyInstalled))
		file := windows.records(defenderCommand)[0]
		Expect(windows.added(file)).To(Equal([]string{`C:\code`}))
		Expect(output).To(ContainSubstring("--restore=" + powershellQuote(file)))

		By("changing nothing the second time")
		windows.applied = nil
		response, _, err = apply()
		Expect(err).NotTo(HaveOccurred())
		Expect(statusOf(response, `C:\code`)).To(Equal(sdk.StatusAlreadyInstalled))
		Expect(windows.applied).To(BeEmpty())
		Expect(windows.records(defenderCommand)).To(HaveLen(1))

		By("previewing the restore")
		_, output, err = windows.run(defenderCommand, map[string]any{"restore": file, "dry_run": true})
		Expect(err).NotTo(HaveOccurred())
		Expect(output).To(ContainSubstring(`C:\code: DevEx removes its exclusion, and Defender scans this folder again unless another exclusion covers it`))
		Expect(windows.applied).To(BeEmpty())

		By("removing it, and not again when the user adds it later")
		response, _, err = windows.run(defenderCommand, map[string]any{"restore": file})
		Expect(err).NotTo(HaveOccurred())
		Expect(statusOf(response, `C:\code`)).To(Equal(sdk.StatusRemoved))
		Expect(windows.excluded).To(Equal([]string{`C:\MINE\`, `D:\more`}))
		Expect(windows.added(file)).To(BeEmpty())
		windows.excluded = append(windows.excluded, `C:\code`)
		_, _, err = windows.run(defenderCommand, map[string]any{"restore": file})
		Expect(err).NotTo(HaveOccurred())
		Expect(windows.has(`C:\code`)).To(BeTrue())
	})

	DescribeTable("names an exclusion that is left after it was taken out of the configuration", func(config string) {
		windows.elevated = true
		windows.writeConfig("defender:\n  exclude: ['C:\\Code', 'C:\\it''s']\n")
		_, _, err := apply()
		Expect(err).NotTo(HaveOccurred())
		windows.writeConfig(config)
		windows.applied = nil
		response, output, err := apply()
		Expect(err).NotTo(HaveOccurred())
		Expect(output).To(SatisfyAll(
			ContainSubstring(`⚠ C:\it's: DevEx excluded this folder earlier and it is no longer in the configuration, but Defender still does not scan it`),
			ContainSubstring(`run: Remove-MpPreference -ExclusionPath 'C:\it''s'`),
		))
		Expect(statusOf(response, `C:\it's`)).To(Equal(sdk.StatusSkipped))
		Expect(windows.has(`C:\it's`)).To(BeTrue(), "DevEx only tells how to remove it")
		Expect(windows.applied).To(BeEmpty())

		By("saying what a normal terminal can't see")
		windows.elevated = false
		_, output, err = windows.run(defenderCommand, nil)
		Expect(err).NotTo(HaveOccurred())
		Expect(output).To(ContainSubstring("but Defender may still not scan it"))

		By("being quiet once it is gone")
		windows.elevated, windows.excluded = true, []string{`C:\Code`}
		_, output, err = windows.run(defenderCommand, nil)
		Expect(err).NotTo(HaveOccurred())
		Expect(output).NotTo(ContainSubstring(`C:\it's`))
	},
		Entry("with others left", defenderCode),
		Entry("with the section gone", "defender: null\n"),
	)

	It("changes and writes nothing without administrator rights and says what to do", func() {
		windows.writeConfig(defenderCode)
		_, _, err := apply()
		Expect(err).To(MatchError(SatisfyAll(ContainSubstring("nothing was changed"), ContainSubstring("Run as administrator"), ContainSubstring("defender --apply"))))
		Expect(windows.applied).To(BeEmpty())
		Expect(sdk.PathsForHome(windows.home).Backups()).NotTo(BeADirectory())
	})

	It("keeps the record when restoring is refused", func() {
		windows.elevated = true
		windows.writeConfig(defenderCode)
		_, _, err := apply()
		Expect(err).NotTo(HaveOccurred())
		file := windows.records(defenderCommand)[0]
		windows.elevated = false
		_, _, err = windows.run(defenderCommand, map[string]any{"restore": file})
		Expect(err).To(MatchError(ContainSubstring("defender --restore=")))
		Expect(windows.added(file)).To(Equal([]string{`C:\Code`}))

		windows.elevated, windows.refuse = true, "Access is denied."
		response, _, err := windows.run(defenderCommand, map[string]any{"restore": file})
		Expect(err).To(HaveOccurred())
		Expect(statusOf(response, `C:\Code`)).To(Equal(sdk.StatusFailed))
		Expect(windows.added(file)).To(Equal([]string{`C:\Code`}))
	})

	It("removes the record when Windows refuses to start the change", func() {
		windows.elevated = true
		windows.writeConfig(defenderCode)
		answer := windows.answer
		windows.answer = func(script string, input []byte) ([]any, error) {
			if script == defenderApplyScript {
				return nil, sdk.NewAuthorizationRequiredError("refused", nil)
			}
			return answer(script, input)
		}
		_, _, err := apply()
		Expect(err).To(MatchError(ContainSubstring("nothing was changed")))
		Expect(windows.records(defenderCommand)).To(BeEmpty())
	})

	DescribeTable("never calls a blocked change done", func(set func(), problem string, records int) {
		windows.elevated = true
		windows.writeConfig(defenderCode)
		set()
		response, _, err := apply()
		Expect(err).To(HaveOccurred())
		result, _ := response.ResultFor(`C:\Code`)
		Expect(result.Status).To(Equal(sdk.StatusFailed))
		Expect(result.Error).To(ContainSubstring(problem))
		Expect(windows.records(defenderCommand)).To(HaveLen(records))
	},
		Entry("with an error", func() { windows.refuse = "Operation failed: 0x800106ba" }, "0x800106ba", 0),
		Entry("without one", func() { windows.ignore = true }, "stayed the same", 0),
		Entry("when the result can't be read", func() { windows.unread = "The RPC server is unavailable." }, "could not be read", 1),
	)

	It("keeps the record when the script is stopped", func() {
		windows.elevated = true
		windows.writeConfig(defenderCode)
		answer := windows.answer
		windows.answer = func(script string, input []byte) ([]any, error) {
			lines, err := answer(script, input)
			if script == defenderApplyScript {
				windows.cut, lines = true, nil
			}
			return lines, err
		}
		response, _, err := apply()
		Expect(err).To(MatchError(ContainSubstring("PowerShell stopped before the end")))
		Expect(statusOf(response, `C:\Code`)).To(Equal(sdk.StatusFailed))
		file := windows.records(defenderCommand)[0]
		Expect(windows.record(file).Added).To(BeEmpty())
		Expect(windows.record(file).Pending).To(Equal([]string{`C:\Code`}))

		By("naming it later, but not removing what someone else may have added")
		windows.cut, windows.answer, windows.applied = false, answer, nil
		for _, settings := range []map[string]any{{"restore": file}, {"config": writeDefenderConfig("defender: null\n")}} {
			response, output, err := windows.run(defenderCommand, settings)
			Expect(err).NotTo(HaveOccurred())
			Expect(output).To(SatisfyAll(ContainSubstring("DevEx can't tell who added the exclusion"), ContainSubstring(`Remove-MpPreference -ExclusionPath 'C:\Code'`)))
			Expect(statusOf(response, `C:\Code`)).To(Equal(sdk.StatusSkipped))
		}
		Expect(windows.applied).To(BeEmpty())
		Expect(windows.has(`C:\Code`)).To(BeTrue())

		By("forgetting it once it is gone")
		windows.excluded = nil
		_, _, err = windows.run(defenderCommand, map[string]any{"restore": file})
		Expect(err).NotTo(HaveOccurred())
		Expect(windows.record(file).Pending).To(BeEmpty())
	})

	It("does not remove an exclusion that someone else adds after DevEx's own is gone", func() {
		windows.elevated = true
		windows.writeConfig(defenderCode)
		_, _, err := apply()
		Expect(err).NotTo(HaveOccurred())
		first := windows.records(defenderCommand)[0]

		By("dropping it from an older record when it is added again")
		windows.excluded = nil
		_, _, err = windows.run(defenderCommand, nil)
		Expect(err).NotTo(HaveOccurred())
		Expect(windows.added(first)).To(HaveLen(1), "a preview changes nothing")
		_, _, err = apply()
		Expect(err).NotTo(HaveOccurred())
		Expect(windows.added(first)).To(BeEmpty())
		records := windows.records(defenderCommand)
		Expect(records).To(HaveLen(2))
		second := records[0]
		if second == first {
			second = records[1]
		}
		Expect(windows.added(second)).To(Equal([]string{`C:\Code`}))

		By("dropping it when a restore finds it gone")
		windows.excluded = nil
		_, _, err = windows.run(defenderCommand, map[string]any{"restore": second, "dry_run": true})
		Expect(err).NotTo(HaveOccurred())
		Expect(windows.added(second)).To(HaveLen(1))
		response, _, err := windows.run(defenderCommand, map[string]any{"restore": second})
		Expect(err).NotTo(HaveOccurred())
		Expect(statusOf(response, `C:\Code`)).To(Equal(sdk.StatusNotInstalled))
		windows.excluded = []string{`C:\Code`}
		for _, file := range records {
			_, _, err = windows.run(defenderCommand, map[string]any{"restore": file})
			Expect(err).NotTo(HaveOccurred())
		}
		Expect(windows.has(`C:\Code`)).To(BeTrue())
	})

	It("forgets what is gone in every record when it restores another one", func() {
		windows.elevated = true
		windows.writeConfig(defenderCode)
		_, _, err := apply()
		Expect(err).NotTo(HaveOccurred())
		first := windows.records(defenderCommand)[0]
		windows.writeConfig("defender:\n  exclude: ['C:\\Other']\n")
		_, _, err = apply()
		Expect(err).NotTo(HaveOccurred())
		second := slices.DeleteFunc(windows.records(defenderCommand), func(file string) bool { return file == first })[0]
		windows.excluded = []string{`C:\Other`}
		_, _, err = windows.run(defenderCommand, map[string]any{"restore": second})
		Expect(err).NotTo(HaveOccurred())
		Expect(windows.excluded).To(BeEmpty())
		Expect(windows.added(first)).To(BeEmpty())
		Expect(windows.added(second)).To(BeEmpty())
	})

	It("keeps what another run changed in a record at the same time", func() {
		windows.elevated = true
		windows.writeConfig("defender:\n  exclude: ['C:\\Code', 'C:\\Other']\n")
		_, _, err := apply()
		Expect(err).NotTo(HaveOccurred())
		first := windows.records(defenderCommand)[0]
		windows.writeConfig("defender:\n  exclude: ['C:\\Third']\n")
		_, _, err = apply()
		Expect(err).NotTo(HaveOccurred())
		second := slices.DeleteFunc(windows.records(defenderCommand), func(file string) bool { return file == first })[0]
		windows.excluded = []string{`C:\Code`, `C:\Third`}
		windows.before(func() {
			record := windows.record(first)
			Expect(record.drop([]string{`C:\Code`})).To(BeTrue())
			Expect(saveWindowsRecord(first, defenderCommand, record)).To(Succeed())
		})
		_, _, err = windows.run(defenderCommand, map[string]any{"restore": second})
		Expect(err).NotTo(HaveOccurred())
		Expect(windows.added(first)).To(BeEmpty())
	})

	It("does not claim an exclusion that someone else adds at the same moment", func() {
		windows.elevated = true
		windows.writeConfig(defenderCode)
		windows.before(func() { windows.excluded = []string{`C:\Code`} })
		response, output, err := apply()
		Expect(err).NotTo(HaveOccurred())
		Expect(statusOf(response, `C:\Code`)).To(Equal(sdk.StatusAlreadyInstalled))
		Expect(output).NotTo(ContainSubstring("To undo"))
		Expect(windows.records(defenderCommand)).To(BeEmpty())
	})

	It("adds nothing when a folder becomes a link after the plan", func() {
		windows.elevated = true
		windows.writeConfig(defenderCode)
		answer := windows.answer
		windows.answer = func(script string, input []byte) ([]any, error) {
			realFolder = func(string) (string, error) { return `C:\Windows`, nil }
			return answer(script, input)
		}
		_, _, err := apply()
		Expect(err).To(MatchError(SatisfyAll(ContainSubstring("nothing was changed"), ContainSubstring(`leads to C:\Windows`))))
		Expect(windows.applied).To(BeEmpty())
		Expect(windows.records(defenderCommand)).To(BeEmpty())
	})

	It("prints the record when it can't be saved", func() {
		windows.elevated = true
		windows.writeConfig(defenderCode)
		windows.before(func() {
			Expect(os.RemoveAll(filepath.Join(sdk.PathsForHome(windows.home).Backups(), "system"))).To(Succeed())
		})
		_, output, err := apply()
		Expect(err).To(MatchError(ContainSubstring("write the defender record")))
		Expect(output).To(ContainSubstring(`pass it to --restore: {"version":1,"command":"defender","added":["C:\\Code"]}`))
	})

	It("adds nothing where an organization manages the exclusions", func() {
		windows.elevated, windows.managed = true, true
		windows.writeConfig(defenderCode)
		_, output, err := windows.run(defenderCommand, nil)
		Expect(err).NotTo(HaveOccurred())
		Expect(output).To(ContainSubstring("Your organization manages the exclusions"))
		_, _, err = apply()
		Expect(err).To(MatchError(ContainSubstring("nothing was changed: your organization manages")))
		Expect(windows.applied).To(BeEmpty())
	})

	It("reports a folder that doesn't exist and still adds the others", func() {
		windows.elevated = true
		realFolder = func(folder string) (string, error) {
			if folder == `C:\Gone` {
				return "", errNoFolder
			}
			return folder, nil
		}
		windows.writeConfig("defender:\n  exclude: ['C:\\Gone', 'C:\\Code']\n")
		response, _, err := apply()
		Expect(err).To(HaveOccurred())
		Expect(statusOf(response, `C:\Gone`)).To(Equal(sdk.StatusFailed))
		Expect(statusOf(response, `C:\Code`)).To(Equal(sdk.StatusInstalled))
		Expect(windows.applied).To(Equal([]string{`C:\Code`}))
	})

	It("refuses a link to another folder", func() {
		windows.elevated = true
		realFolder = func(string) (string, error) { return `C:\Windows`, nil }
		windows.writeConfig(defenderCode)
		_, _, err := apply()
		Expect(err).To(MatchError(ContainSubstring(`C:\Code leads to C:\Windows`)))
		Expect(windows.plans).To(BeEmpty())
	})

	DescribeTable("refuses a file that is not a defender record", func(content string) {
		windows.elevated = true
		windows.excluded = []string{`C:\Code`}
		path := filepath.Join(GinkgoT().TempDir(), "record.json")
		Expect(os.WriteFile(path, []byte(content), 0o600)).To(Succeed())
		_, _, err := windows.run(defenderCommand, map[string]any{"restore": path})
		Expect(err).To(MatchError(ContainSubstring("is not a DevEx defender record")))
		Expect(windows.plans).To(BeEmpty())
	},
		Entry("another command's record", `{"version":1,"command":"features","items":[]}`),
		Entry("a wildcard", `{"version":1,"command":"defender","added":["C:\\*"]}`),
		Entry("another spelling", `{"version":1,"command":"defender","added":["C:/Code/"]}`),
		Entry("a pending wildcard", `{"version":1,"command":"defender","added":[],"pending":["C:\\Code\\*"]}`),
	)

	It("describes the same plan", func() {
		windows.elevated = true
		plugin := NewSystemSetupPlugin()
		plugin.goos = "windows"
		describe := func() (sdk.Description, error) {
			return sdktest.DescribeProvider(GinkgoT().Context(), plugin, sdktest.NewRequest("describe").TargetCommand(defenderCommand).Build())
		}
		description, err := describe()
		Expect(err).NotTo(HaveOccurred())
		Expect(description.AlreadySatisfied).To(BeTrue())
		windows.writeConfig(defenderCode)
		description, err = describe()
		Expect(err).NotTo(HaveOccurred())
		Expect(description.Actions).To(HaveLen(1))
		Expect(description.Actions[0].Target).To(Equal(`C:\Code`))
		Expect(description.Actions[0].Scope).To(Equal(sdk.ScopeSystem))
		Expect(description.Actions[0].Detail).To(ContainSubstring("Defender stops scanning this folder"))
		_, _, err = apply()
		Expect(err).NotTo(HaveOccurred())
		windows.writeConfig("defender: null\n")
		description, err = describe()
		Expect(err).NotTo(HaveOccurred())
		Expect(description.Notes).To(ContainElement(ContainSubstring("Remove-MpPreference")))
		realFolder = func(string) (string, error) { return "", errNoFolder }
		windows.writeConfig(defenderCode)
		_, err = describe()
		Expect(err).To(MatchError(ContainSubstring("the folder doesn't exist")))
	})
})

var _ = Describe("Defender folder rules", func() {
	BeforeEach(func() {
		for name, value := range map[string]string{
			"SystemRoot": `C:\Windows`, "SystemDrive": "C:", "ProgramFiles": `D:\Apps`, "ProgramFiles(x86)": "", "ProgramW6432": "", "ProgramData": `C:\ProgramData`,
			"TEMP": `E:\scratch`, "TMP": "",
		} {
			GinkgoT().Setenv(name, value)
		}
		oldFolder, oldAccounts := realFolder, otherAccounts
		DeferCleanup(func() { realFolder, otherAccounts = oldFolder, oldAccounts })
		realFolder = func(folder string) (string, error) {
			if folder == defenderHome+`\Downloads` {
				return `F:\Incoming`, nil
			}
			return "", errNoFolder
		}
		otherAccounts = func() []windowsAccount {
			return []windowsAccount{
				{home: `G:\People\carol`, downloads: []string{`H:\Inbox\New`, `%userprofile%\Saved`}, temp: []string{`H:\Work\Scrap`, `%LocalAppData%\Scratch`}},
				{home: `%systemdrive%\People\dave`, downloads: []string{`%USERPROFILE%\Saved`}, temp: []string{`%SystemDrive%\Scrap`}},
			}
		}
	})

	check := func(raw string) (string, error) {
		folder, err := cleanWindowsFolder(raw, defenderHome)
		if err != nil {
			return "", err
		}
		return folder, refuseFolder(folder, defenderHome)
	}

	DescribeTable("accepts a development folder", func(raw, folder string) {
		Expect(check(raw)).To(Equal(folder))
	},
		Entry("on a drive", `C:\Code`, `C:\Code`),
		Entry("with other slashes and a small drive letter", `d:/src//app/`, `D:\src\app`),
		Entry("in the home folder", `~\source\repos`, `C:\Users\alice\source\repos`),
		Entry("with a name that looks like a system folder", `C:\WindowsApp`, `C:\WindowsApp`),
		Entry("with a name that looks like a temp folder", `C:\templates`, `C:\templates`),
	)

	DescribeTable("refuses a folder that must be scanned", func(raw, problem string) {
		_, err := check(raw)
		Expect(err).To(MatchError(ContainSubstring(problem)))
	},
		Entry("a drive", `C:\`, "whole drive"),
		Entry("a drive with dots", `C:\.`, "not a valid path"),
		Entry("the home folder", `~`, "is your home folder"),
		Entry("the home folder in other letters", `c:\users\ALICE\`, "is your home folder"),
		Entry("all home folders", `C:\Users`, "contains your home folder"),
		Entry("the home folder of someone else", `C:\Users\bob`, "is a home folder"),
		Entry("the shared folder", `C:\Users\Public\code`, "all users share"),
		Entry("Windows", `C:\WINDOWS`, "is a system folder"),
		Entry("a folder in Windows", `C:\Windows\System32\drivers`, "is in a system folder"),
		Entry("programs on another drive", `D:\Apps\Tool`, "is in a system folder"),
		Entry("the usual place of programs", `C:\Program Files (x86)\Tool`, "is in a system folder"),
		Entry("program data", `C:\ProgramData`, "is a system folder"),
		Entry("the downloads folder", `~\Downloads\repo`, "is in the downloads folder"),
		Entry("a downloads folder on another drive", `D:\downloads`, "is a downloads or temp folder"),
		Entry("the temp folder", `~\AppData\Local\Temp`, "is the temp folder"),
		Entry("a folder around the temp folder", `~\AppData\Local`, "contains the temp folder"),
		Entry("the temp folder that is set", `E:\scratch\x`, "is in the temp folder"),
		Entry("a temp folder on the drive", `C:\tmp\build`, "is a downloads or temp folder"),
		Entry("where the downloads folder leads to", `F:\Incoming\x`, "is in the downloads folder"),
		Entry("a home folder in another place", `G:\People\Carol`, "is a home folder"),
		Entry("a folder around another account's downloads", `H:\Inbox`, "contains the downloads folder"),
		Entry("another account's downloads in its home folder", `G:\People\carol\Saved`, "is the downloads folder"),
		Entry("another account's temp folder in its home folder", `G:\People\carol\AppData\Local\Scratch`, "is the temp folder"),
		Entry("a home folder written with a variable", `C:\People\dave`, "is a home folder"),
		Entry("downloads in a home folder written with a variable", `C:\People\dave\Saved\x`, "is in the downloads folder"),
		Entry("a temp folder written with a variable", `C:\Scrap\x`, "is in the temp folder"),
		Entry("another account's temp folder", `H:\Work\Scrap\x`, "is in the temp folder"),
		Entry("a wildcard", `C:\Code\*`, "has a wildcard"),
		Entry("a single wildcard", `C:\Cod?`, "has a wildcard"),
		Entry("a variable", `%USERPROFILE%\Code`, "has a variable"),
		Entry("a PowerShell variable", `$env:USERPROFILE\Code`, "has a variable"),
		Entry("a way up", `C:\Code\..\Windows`, "not a valid path"),
		Entry("a name that Windows shortens", `C:\Windows.\x`, "not a valid path"),
		Entry("a stream", `C:\Code:x`, "not a valid path"),
		Entry("a network folder", `\\server\share`, "not a full path on a local drive"),
		Entry("a device path", `\\?\C:\Code`, "has a wildcard"),
		Entry("a folder on the current drive", `\Code`, "not a full path on a local drive"),
		Entry("a folder on the current path", `C:Code`, "not a full path on a local drive"),
		Entry("a relative folder", `Code`, "not a full path on a local drive"),
		Entry("nothing", "", "is empty"),
	)
})
