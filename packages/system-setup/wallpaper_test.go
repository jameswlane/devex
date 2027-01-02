package main

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"time"

	sdk "github.com/jameswlane/devex/packages/plugin-sdk"
	"github.com/jameswlane/devex/packages/plugin-sdk/sdktest"
	"github.com/jameswlane/devex/packages/plugin-sdk/sdktest/testhost"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

var _ = Describe("macOS wallpaper", func() {
	var (
		plugin     *SystemSetupPlugin
		home       string
		displays   []desktopPicture
		sets       [][]desktopPicture // what macOS was asked to change
		checked    []string
		unreadable bool
		refused    []string
		ignored    bool // macOS reports success and changes nothing
		runErr     error
		beforeSet  func()
		picture    string
		old        string
		version    string
		savers     []string
		saver      string // the one in use
		saverSets  []string
	)

	write := func(path, content string) string {
		GinkgoHelper()
		Expect(os.MkdirAll(filepath.Dir(path), 0o750)).To(Succeed())
		Expect(os.WriteFile(path, []byte(content), 0o600)).To(Succeed())
		return path
	}

	BeforeEach(func() {
		testhost.SkipOnWindows(GinkgoT(), "the macOS wallpaper uses POSIX paths")
		var adapter *recordingPrivilegeAdapter
		home, adapter = useMacHome()
		DeferCleanup(func() {
			Expect(adapter.plans).To(BeEmpty(), "nothing else is run")
		})
		picture = write(filepath.Join(home, "Pictures", "new.png"), "new")
		old = write(filepath.Join(home, "Pictures", "old.png"), "old")
		displays = []desktopPicture{
			{Display: 1, Name: "Built-in Retina Display", Image: old, Scaling: 3, Clip: true},
			{Display: 2, Name: "DELL U2720Q", Image: old, Scaling: 2, Clip: false},
		}
		sets, checked, unreadable, refused, ignored, runErr = nil, nil, false, nil, false, nil
		beforeSet = func() {}
		version, savers, saver, saverSets = "26.7.3\n", []string{"Flurry", "flurry", "Tahoe Day"}, "Tahoe Day", nil
		plugin = NewSystemSetupPlugin()
		plugin.goos = "darwin"
		plugin.dockSettle = time.Millisecond
		plugin.commandOutput = func(_ context.Context, name string, args ...string) ([]byte, error) {
			if name == "/usr/bin/sw_vers" {
				Expect(args).To(Equal([]string{"-productVersion"}))
				return []byte(version), nil
			}
			Expect(name).To(Equal("/usr/bin/osascript"))
			if args[1] == screenSaverScript {
				Expect(args[0]).To(Equal("-e"))
				if runErr != nil {
					return nil, runErr
				}
				if len(args) == 4 {
					Expect(args[3]).To(Equal("set"))
					beforeSet()
					saverSets = append(saverSets, args[2])
					if !ignored {
						saver = args[2]
					}
				}
				return []byte(strconv.FormatBool(slices.Contains(savers, args[2])) + "\n" + saver + "\n"), nil
			}
			Expect(args).To(HaveLen(5))
			Expect(args[:4]).To(Equal([]string{"-l", "JavaScript", "-e", wallpaperScript}))
			if runErr != nil {
				return nil, runErr
			}
			var request wallpaperRequest
			Expect(json.Unmarshal([]byte(args[4]), &request)).To(Succeed())
			if request.Check != "" {
				checked = append(checked, request.Check)
			}
			if len(request.Set) > 0 {
				beforeSet()
				sets = append(sets, request.Set)
				for _, change := range request.Set {
					for i := range displays {
						if !ignored && displays[i].Display == change.Display {
							displays[i] = change
						}
					}
				}
			}
			return json.Marshal(wallpaperState{Unreadable: unreadable && request.Check != "", Refused: refused, Displays: displays})
		}
	})

	configure := func(content string) {
		GinkgoHelper()
		write(filepath.Join(home, ".config", "devex", "config", "system", "macos", "config.yaml"), content)
	}
	run := func(settings map[string]any) (string, sdk.Result, error) {
		GinkgoHelper()
		var response sdk.Response
		var err error
		output := sdktest.CaptureStdout(GinkgoT(), func() { response, err = runSystemCommand(plugin, "wallpaper", settings) })
		if err != nil {
			return output, sdk.Result{}, err
		}
		Expect(response.Results).To(HaveLen(1))
		return output, response.Results[0], nil
	}
	backups := func() []string {
		GinkgoHelper()
		found, err := filepath.Glob(filepath.Join(home, ".local", "share", "devex", "backups", "system", "*"))
		Expect(err).NotTo(HaveOccurred())
		return found
	}
	apply := func() string {
		GinkgoHelper()
		_, result, err := run(map[string]any{"apply": true})
		Expect(err).NotTo(HaveOccurred())
		Expect(result.Status).To(Equal(sdk.StatusInstalled))
		saved := backups()
		return saved[len(saved)-1]
	}

	It("does nothing without a wallpaper section, and doesn't ask macOS", func() {
		plugin.commandOutput = func(context.Context, string, ...string) ([]byte, error) {
			Fail("nothing is run")
			return nil, nil
		}
		for _, content := range []string{"dock: null\n", "wallpaper: null\n"} {
			configure(content)
			_, result, err := run(map[string]any{"apply": true})
			Expect(err).NotTo(HaveOccurred())
			Expect(result.Status).To(Equal(sdk.StatusSkipped))
		}
	})

	It("previews every display and changes nothing", func() {
		configure("wallpaper: {image: ~/Pictures/new.png, scaling: fit}\n")
		for _, settings := range []map[string]any{{}, {"dry_run": true}, {"apply": true, "dry_run": true}} {
			output, result, err := run(settings)
			Expect(err).NotTo(HaveOccurred())
			Expect(result.Status).To(Equal(sdk.StatusPlanned))
			Expect(output).To(ContainSubstring("Built-in Retina Display: " + old + " (fill) → " + picture + " (fit)"))
			Expect(output).To(ContainSubstring("DELL U2720Q: " + old + " (center) → " + picture + " (fit)"))
			Expect(output).To(ContainSubstring("other Spaces can keep theirs"))
		}
		Expect(sets).To(BeEmpty())
		Expect(backups()).To(BeEmpty())
		Expect(checked).To(HaveEach(picture))
	})

	It("describes the plan for devex plugin describe", func() {
		configure("wallpaper: {image: ~/Pictures/new.png}\n")
		desc, err := plugin.describeWallpaper(context.Background(), nil, SystemSettings{})
		Expect(err).NotTo(HaveOccurred())
		Expect(desc.AlreadySatisfied).To(BeFalse())
		Expect(desc.Actions).To(HaveLen(2))
		Expect(desc.Actions[0].Detail).To(Equal("Set the wallpaper of Built-in Retina Display to " + picture + " (fill)"))
		Expect(sets).To(BeEmpty())
		Expect(backups()).To(BeEmpty())
	})

	It("saves the current pictures, sets the new one, and has nothing to do the second time", func() {
		before := append([]desktopPicture(nil), displays...)
		beforeSet = func() { Expect(backups()).To(HaveLen(1), "the record is there before macOS changes anything") }
		configure("wallpaper: {image: ~/Pictures/new.png}\n")
		record := apply()
		Expect(sets).To(Equal([][]desktopPicture{{
			{Display: 1, Name: "Built-in Retina Display", Image: picture, Scaling: 3, Clip: true},
			{Display: 2, Name: "DELL U2720Q", Image: picture, Scaling: 2, Clip: false},
		}}), "without scaling, each display keeps its own")
		data, err := os.ReadFile(record)
		Expect(err).NotTo(HaveOccurred())
		var saved wallpaperRecord
		Expect(json.Unmarshal(data, &saved)).To(Succeed())
		Expect(saved).To(Equal(wallpaperRecord{Version: 1, Displays: before}))
		info, err := os.Stat(record)
		Expect(err).NotTo(HaveOccurred())
		Expect(info.Mode().Perm()).To(Equal(os.FileMode(0o600)))

		_, result, err := run(map[string]any{"apply": true})
		Expect(err).NotTo(HaveOccurred())
		Expect(result.Status).To(Equal(sdk.StatusAlreadyInstalled))
		Expect(sets).To(HaveLen(1))
		Expect(backups()).To(HaveLen(1))
	})

	It("changes only the displays that differ", func() {
		displays[0].Image = picture
		configure("wallpaper: {image: ~/Pictures/new.png}\n")
		apply()
		Expect(sets).To(HaveLen(1))
		Expect(sets[0]).To(HaveLen(1))
		Expect(sets[0][0].Name).To(Equal("DELL U2720Q"))
	})

	DescribeTable("sets the scaling", func(name string, scaling int, clip bool) {
		displays = []desktopPicture{{Display: 1, Name: "Mac", Image: picture, Scaling: 0, Clip: false}}
		configure("wallpaper: {image: ~/Pictures/new.png, scaling: " + name + "}\n")
		apply()
		Expect(displays[0].Scaling).To(Equal(scaling))
		Expect(displays[0].Clip).To(Equal(clip))
	},
		Entry(nil, "fill", 3, true),
		Entry(nil, "fit", 3, false),
		Entry(nil, "stretch", 1, true),
		Entry(nil, "center", 2, true),
	)

	DescribeTable("refuses a wrong section before changing anything", func(section, message string) {
		configure("wallpaper: " + section + "\n")
		_, _, err := run(map[string]any{"apply": true})
		Expect(err).To(MatchError(ContainSubstring(message)))
		Expect(sets).To(BeEmpty())
		Expect(backups()).To(BeEmpty())
	},
		Entry("unknown key", "{image: ~/Pictures/new.png, color: red}", "color"),
		Entry("nothing to set", "{}", "must be an absolute path"),
		Entry("unknown screen saver", "{image: ~/Pictures/new.png, screensaver: Nonsense}", `no screen saver named "Nonsense"`),
		Entry("no image", "{scaling: fit}", "must be an absolute path"),
		Entry("relative image", "{image: new.png}", "must be an absolute path"),
		Entry("missing image", "{image: ~/Pictures/none.png}", "no such file"),
		Entry("folder", "{image: ~/Pictures}", "is not a file"),
		Entry("unknown scaling", "{image: ~/Pictures/new.png, scaling: tile}", `unknown scaling "tile"`),
	)

	It("refuses a file that isn't an image, which macOS would accept", func() {
		unreadable = true
		configure("wallpaper: {image: ~/Pictures/new.png}\n")
		_, _, err := run(map[string]any{})
		Expect(err).To(MatchError(ContainSubstring("can't read " + picture + " as an image")))
	})

	It("reports a failure that macOS reports, or hides, with the record", func() {
		configure("wallpaper: {image: ~/Pictures/new.png}\n")
		refused = []string{"DELL U2720Q"}
		_, _, err := run(map[string]any{"apply": true})
		Expect(err).To(MatchError(And(ContainSubstring("refused the wallpaper for DELL U2720Q"), ContainSubstring(filepath.Join("backups", "system", "wallpaper-")))))

		refused, ignored = nil, true
		displays[0].Image, displays[1].Image = old, old
		_, _, err = run(map[string]any{"apply": true})
		Expect(err).To(MatchError(And(ContainSubstring("did not keep the wallpaper for Built-in Retina Display, DELL U2720Q"), ContainSubstring(filepath.Join("backups", "system", "wallpaper-")))))
	})

	It("says when there is no display, or macOS can't be asked", func() {
		configure("wallpaper: {image: ~/Pictures/new.png}\n")
		displays = nil
		_, _, err := run(map[string]any{"apply": true})
		Expect(err).To(MatchError(ContainSubstring("reports no display")))
		runErr = errors.New("exit status 1")
		_, _, err = run(map[string]any{"apply": true})
		Expect(err).To(MatchError(ContainSubstring("ask macOS for the wallpaper: exit status 1")))
	})

	It("warns before it replaces a wallpaper that it can't put back", func() {
		displays[0].Image = ""
		displays[1].Image = filepath.Join(home, "gone.png")
		configure("wallpaper: {image: ~/Pictures/new.png}\n")
		output, _, err := run(map[string]any{})
		Expect(err).NotTo(HaveOccurred())
		Expect(output).To(ContainSubstring("can save for Built-in Retina Display"))
		Expect(output).To(ContainSubstring("can save for DELL U2720Q"))
	})

	Describe("--restore", func() {
		var record string
		BeforeEach(func() {
			configure("wallpaper: {image: ~/Pictures/new.png, scaling: fit}\n")
			record = apply()
			sets = nil
		})

		It("puts the pictures and their scaling back, and can be undone", func() {
			_, result, err := run(map[string]any{"restore": record, "dry_run": true})
			Expect(err).NotTo(HaveOccurred())
			Expect(result.Status).To(Equal(sdk.StatusPlanned))
			Expect(sets).To(BeEmpty())

			_, result, err = run(map[string]any{"restore": record})
			Expect(err).NotTo(HaveOccurred())
			Expect(result.Status).To(Equal(sdk.StatusInstalled))
			Expect(displays).To(Equal([]desktopPicture{
				{Display: 1, Name: "Built-in Retina Display", Image: old, Scaling: 3, Clip: true},
				{Display: 2, Name: "DELL U2720Q", Image: old, Scaling: 2, Clip: false},
			}))
			Expect(backups()).To(HaveLen(2), "the restore saved what it replaced")

			_, result, err = run(map[string]any{"restore": record})
			Expect(err).NotTo(HaveOccurred())
			Expect(result.Status).To(Equal(sdk.StatusAlreadyInstalled))
		})

		It("finds a display again by name, and skips one that isn't connected", func() {
			displays = []desktopPicture{{Display: 7, Name: "DELL U2720Q", Image: picture, Scaling: 3}}
			output, result, err := run(map[string]any{"restore": record})
			Expect(err).NotTo(HaveOccurred())
			Expect(result.Status).To(Equal(sdk.StatusInstalled))
			Expect(displays).To(Equal([]desktopPicture{{Display: 7, Name: "DELL U2720Q", Image: old, Scaling: 2, Clip: false}}))
			Expect(output).To(ContainSubstring("skipping Built-in Retina Display: it is not connected"))
		})

		It("doesn't guess between displays with the same name", func() {
			displays = []desktopPicture{{Display: 7, Name: "DELL U2720Q", Image: picture}, {Display: 8, Name: "DELL U2720Q", Image: picture}}
			_, result, err := run(map[string]any{"restore": record})
			Expect(err).NotTo(HaveOccurred())
			Expect(result.Status).To(Equal(sdk.StatusSkipped))
			Expect(result.Error).To(ContainSubstring("skipping DELL U2720Q"))
			Expect(sets).To(BeEmpty())
		})

		It("doesn't give one display the pictures of two with the same name", func() {
			record := write(filepath.Join(home, "two.json"), `{"version":1,"displays":[
				{"display":2,"name":"DELL U2720Q","image":"`+old+`","scaling":3,"clip":true},
				{"display":3,"name":"DELL U2720Q","image":"`+picture+`","scaling":3,"clip":true}]}`)
			displays = []desktopPicture{{Display: 7, Name: "DELL U2720Q", Image: filepath.Join(home, "other.png")}}
			_, result, err := run(map[string]any{"restore": record})
			Expect(err).NotTo(HaveOccurred())
			Expect(result.Status).To(Equal(sdk.StatusSkipped))

			displays[0].Display = 3
			_, _, err = run(map[string]any{"restore": record})
			Expect(err).NotTo(HaveOccurred())
			Expect(sets).To(HaveLen(1))
			Expect(displays).To(HaveExactElements(HaveField("Image", picture)))
		})

		It("skips a picture that is gone", func() {
			Expect(os.Remove(old)).To(Succeed())
			_, result, err := run(map[string]any{"restore": record})
			Expect(err).NotTo(HaveOccurred())
			Expect(result.Status).To(Equal(sdk.StatusSkipped))
			Expect(result.Error).To(ContainSubstring("its previous picture can't be found: " + old))
			Expect(sets).To(BeEmpty())
		})

		It("refuses a file that isn't a record", func() {
			_, _, err := run(map[string]any{"restore": write(filepath.Join(home, "empty.json"), `{"version":1}`)})
			Expect(err).To(MatchError(ContainSubstring("has nothing to restore")))
			for _, content := range []string{"{}", "nonsense", `{"version":2,"displays":[{}]}`, `{"version":1,"displays":[],"more":1}`} {
				_, _, err := run(map[string]any{"restore": write(filepath.Join(home, "other.json"), content)})
				Expect(err).To(MatchError(ContainSubstring("is not a DevEx wallpaper record")))
			}
			Expect(sets).To(BeEmpty())
		})
	})

	Describe("screen saver", func() {
		It("previews it, sets it, leaves the wallpaper alone, and restores it", func() {
			configure("wallpaper: {screensaver: Flurry}\n")
			output, result, err := run(map[string]any{})
			Expect(err).NotTo(HaveOccurred())
			Expect(result.Status).To(Equal(sdk.StatusPlanned))
			Expect(output).To(ContainSubstring("Screen saver: Tahoe Day → Flurry"))
			Expect(output).NotTo(ContainSubstring("Space"))
			desc, err := plugin.describeWallpaper(context.Background(), nil, SystemSettings{})
			Expect(err).NotTo(HaveOccurred())
			Expect(desc.Actions).To(HaveExactElements(HaveField("Detail", "Set the screen saver to Flurry")))
			Expect(saverSets).To(BeEmpty())
			Expect(backups()).To(BeEmpty())

			beforeSet = func() { Expect(backups()).NotTo(BeEmpty(), "the record is there first") }
			record := apply()
			Expect(saver).To(Equal("Flurry"))
			_, result, err = run(map[string]any{"apply": true})
			Expect(err).NotTo(HaveOccurred())
			Expect(result.Status).To(Equal(sdk.StatusAlreadyInstalled))
			Expect(saverSets).To(Equal([]string{"Flurry"}))

			_, result, err = run(map[string]any{"restore": record})
			Expect(err).NotTo(HaveOccurred())
			Expect(result.Status).To(Equal(sdk.StatusInstalled))
			Expect(saver).To(Equal("Tahoe Day"))
			Expect(sets).To(BeEmpty())
		})

		It("is set together with the wallpaper, and recorded only when it changes", func() {
			configure("wallpaper: {image: ~/Pictures/new.png, screensaver: flurry}\n")
			saver = "Flurry"
			data, err := os.ReadFile(apply())
			Expect(err).NotTo(HaveOccurred())
			Expect(string(data)).NotTo(ContainSubstring("screensaver"))
			Expect(saverSets).To(BeEmpty())

			saver, displays[0].Image = "Tahoe Day", old
			apply()
			Expect(saver).To(Equal("flurry"))
			Expect(displays[0].Image).To(Equal(picture))
		})

		DescribeTable("needs macOS 26", func(running string) {
			version = running
			configure("wallpaper: {image: ~/Pictures/new.png, screensaver: Flurry}\n")
			_, _, err := run(map[string]any{"apply": true})
			Expect(err).To(MatchError(And(ContainSubstring("needs macOS 26 or later"), ContainSubstring("System Settings"))))
			Expect(sets).To(BeEmpty())
			Expect(saverSets).To(BeEmpty())
			Expect(backups()).To(BeEmpty())
			configure("wallpaper: {image: ~/Pictures/new.png}\n")
			apply()
		},
			Entry(nil, "13.7"), Entry(nil, "14.8.1\n"), Entry(nil, "15.7\n"),
		)

		It("reports a choice that macOS ignores", func() {
			ignored = true
			configure("wallpaper: {screensaver: Flurry}\n")
			_, _, err := run(map[string]any{"apply": true})
			Expect(err).To(MatchError(And(ContainSubstring(`did not keep the screen saver "Flurry"`), ContainSubstring("previous settings are in"))))
		})

		It("says where to allow System Events", func() {
			runErr = errors.New("exit status 1: Not authorized to send Apple events to System Events. (-1743)")
			configure("wallpaper: {screensaver: Flurry}\n")
			_, _, err := run(map[string]any{})
			Expect(err).To(MatchError(ContainSubstring("Privacy & Security > Automation")))
		})

		It("warns when the current one is unknown, and skips one that is gone", func() {
			saver = ""
			configure("wallpaper: {screensaver: Flurry}\n")
			output, _, err := run(map[string]any{})
			Expect(err).NotTo(HaveOccurred())
			Expect(output).To(ContainSubstring("--restore can't put it back"))

			saver = "Tahoe Day"
			record := apply()
			savers = []string{"Flurry"}
			_, result, err := run(map[string]any{"restore": record})
			Expect(err).NotTo(HaveOccurred())
			Expect(result.Status).To(Equal(sdk.StatusSkipped))
			Expect(result.Error).To(ContainSubstring(`no screen saver named "Tahoe Day"`))
			Expect(saverSets).To(Equal([]string{"Flurry"}))
		})
	})

	It("is refused outside macOS, and with arguments", func() {
		_, err := plugin.describeWallpaper(context.Background(), []SystemItem{{}}, SystemSettings{})
		Expect(err).To(MatchError(ContainSubstring("no positional arguments")))
		plugin.goos = "linux"
		_, _, err = run(map[string]any{"apply": true})
		Expect(err).To(MatchError(ContainSubstring("only available on macOS")))
	})
})
