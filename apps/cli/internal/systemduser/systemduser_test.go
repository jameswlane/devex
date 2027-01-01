package systemduser_test

import (
	"bytes"
	"context"
	"encoding/json"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/jameswlane/devex/apps/cli/internal/execinputs"
	units "github.com/jameswlane/devex/apps/cli/internal/systemduser"
	"github.com/jameswlane/devex/apps/cli/internal/testhelper"
	sdk "github.com/jameswlane/devex/packages/plugin-sdk"
)

const (
	unit    = "demo.service"
	service = "[Service]\nExecStart=/bin/sleep 1\n[Install]\nWantedBy=default.target\n"
	other   = "[Service]\nExecStart=/bin/sleep 2\n[Install]\nWantedBy=default.target\n"
)

var _ = Describe("systemd user units (#848)", func() {
	var (
		home, source, installed string
		fake                    testhelper.Systemctl
		want                    units.Wanted
	)
	write := func(path, content string) {
		GinkgoHelper()
		Expect(os.MkdirAll(filepath.Dir(path), 0o700)).To(Succeed())
		Expect(os.WriteFile(path, []byte(content), 0o600)).To(Succeed())
	}
	content := func(path string) string {
		GinkgoHelper()
		rel, err := filepath.Rel(home, path)
		Expect(err).NotTo(HaveOccurred())
		data, err := fs.ReadFile(os.DirFS(home), rel)
		Expect(err).NotTo(HaveOccurred())
		return string(data)
	}
	lines := func(steps []units.Step) []string {
		text := make([]string, 0, len(steps))
		for _, step := range steps {
			text = append(text, step.Line(false))
		}
		return text
	}
	apply := func(app string, want units.Wanted) []string {
		GinkgoHelper()
		preview, err := units.Apply(context.Background(), app, want, units.Options{Dry: true})
		Expect(err).NotTo(HaveOccurred())
		Expect(fake.Calls()).To(BeEmpty(), "a dry run changes nothing")
		steps, err := units.Apply(context.Background(), app, want, units.Options{})
		Expect(err).NotTo(HaveOccurred())
		Expect(preview).To(Equal(steps), "the dry run shows what happens")
		return lines(steps)
	}
	retire := func(app string, retire units.RetireOptions) []string {
		GinkgoHelper()
		preview, err := units.Retire(context.Background(), app, retire, units.Options{Dry: true})
		Expect(err).NotTo(HaveOccurred())
		Expect(fake.Calls()).To(BeEmpty(), "a dry run changes nothing")
		steps, err := units.Retire(context.Background(), app, retire, units.Options{})
		Expect(err).NotTo(HaveOccurred())
		Expect(preview).To(Equal(steps), "the dry run shows what happens")
		return lines(steps)
	}
	recorded := func(app string) []string {
		GinkgoHelper()
		names, err := units.Recorded(app)
		Expect(err).NotTo(HaveOccurred())
		return names
	}

	BeforeEach(func() {
		original := sdk.NewPrivilegeResolver
		DeferCleanup(func() { sdk.NewPrivilegeResolver = original })
		sdk.NewPrivilegeResolver = func() sdk.PrivilegeResolver { return sdk.PrivilegeResolver{} }
		home = GinkgoT().TempDir()
		testhelper.SetProfileEnv(GinkgoT(), home)
		fake = testhelper.FakeSystemctl(GinkgoT())
		source = filepath.Join(home, "files", unit)
		installed = filepath.Join(home, ".config", "systemd", "user", unit)
		write(source, service)
		want = units.Wanted{Unit: unit, Source: source, Enable: true, Now: true}
	})

	It("installs, enables and starts a unit once, and takes all of it back", func() {
		Expect(apply("demo", want)).To(Equal([]string{
			"  Install " + installed + " from " + source,
			"  Reload the unit files of the user's systemd",
			"  Enable demo.service",
			"  Start demo.service",
		}))
		Expect(fake.Calls()).To(Equal([]string{"daemon-reload", "enable demo.service", "start demo.service"}))
		Expect(content(installed)).To(Equal(service))
		info, err := os.Stat(filepath.Dir(installed))
		Expect(err).NotTo(HaveOccurred())
		Expect(info.Mode().Perm()).To(Equal(fs.FileMode(0o700)))
		Expect(fake.State(unit)).To(Equal("enabled active"))

		Expect(apply("demo", want)).To(BeEmpty())
		Expect(fake.Calls()).To(BeEmpty(), "a second run changes nothing")

		Expect(retire("demo", units.RetireOptions{})).To(Equal([]string{
			"  Stop demo.service",
			"  Disable demo.service",
			"  Remove " + installed,
			"  Reload the unit files of the user's systemd",
		}))
		Expect(installed).NotTo(BeAnExistingFile())
		Expect(fake.State(unit)).To(BeEmpty())
		Expect(recorded("demo")).To(BeEmpty())
		fake.Calls()
		Expect(retire("demo", units.RetireOptions{})).To(BeEmpty())
	})

	It("leaves a unit alone that the user stopped and disabled later", func() {
		apply("demo", want)
		Expect(os.Remove(fake.Path("active/" + unit))).To(Succeed())
		Expect(os.Remove(fake.Path("enabled/" + unit))).To(Succeed())
		fake.Calls()
		Expect(apply("demo", want)).To(BeEmpty())
		Expect(fake.State(unit)).To(BeEmpty())
	})

	It("doesn't run a finished oneshot again", func() {
		write(source, "[Service]\nType=oneshot\nExecStart=/bin/true\n[Install]\nWantedBy=default.target\n")
		apply("demo", want)
		fake.Calls()
		Expect(apply("demo", want)).To(BeEmpty())
		Expect(units.States(context.Background(), "demo")).To(Equal([]units.State{{Unit: unit, Active: "inactive"}}))
	})

	It("replaces its file and restarts the unit when the source changed", func() {
		apply("demo", want)
		fake.Calls()
		write(source, other)
		Expect(apply("demo", want)).To(Equal([]string{
			"  Update " + installed + " from " + source,
			"  Reload the unit files of the user's systemd",
			"  Restart demo.service",
		}))
		Expect(content(installed)).To(Equal(other))
	})

	It("restarts the unit in the next run when the restart failed", func() {
		apply("demo", want)
		write(source, other)
		fake.Set(GinkgoT(), "refuse-restart", "")
		_, err := units.Apply(context.Background(), "demo", want, units.Options{})
		Expect(err).To(MatchError(ContainSubstring("Job for demo.service failed")))
		Expect(os.Remove(fake.Path("refuse-restart"))).To(Succeed())
		fake.Calls()
		Expect(apply("demo", want)).To(ContainElement("  Restart demo.service"))
		fake.Calls()
		Expect(apply("demo", want)).To(BeEmpty())
	})

	It("keeps a unit file that the user edited, also on uninstall", func() {
		apply("demo", want)
		write(installed, service+"# mine\n")
		write(source, other)
		fake.Calls()
		keep := "  Keep " + installed + ": changed since DevEx installed it"
		Expect(apply("demo", want)).To(Equal([]string{keep}))
		Expect(retire("demo", units.RetireOptions{})).To(Equal([]string{"  Stop demo.service", "  Disable demo.service", keep}))
		Expect(content(installed)).To(ContainSubstring("# mine"))
	})

	It("puts back a unit file that is gone", func() {
		apply("demo", want)
		Expect(os.Remove(installed)).To(Succeed())
		fake.Calls()
		Expect(apply("demo", want)).To(ContainElements(HavePrefix("  Install "), "  Restart demo.service", "  Enable demo.service"))
	})

	It("follows enable and now", func() {
		apply("demo", want)
		want.Enable, want.Now = false, false
		fake.Calls()
		Expect(apply("demo", want)).To(Equal([]string{"  Disable demo.service", "  Stop demo.service"}))
		want.Enable, want.Now = true, true
		fake.Calls()
		Expect(apply("demo", want)).To(Equal([]string{"  Enable demo.service", "  Start demo.service"}))
	})

	It("refuses a file that someone else put there, and uses an equal one without taking it", func() {
		write(installed, other)
		_, err := units.Apply(context.Background(), "demo", want, units.Options{})
		Expect(err).To(MatchError(ContainSubstring("DevEx didn't install it")))
		Expect(content(installed)).To(Equal(other))
		Expect(fake.Calls()).To(BeEmpty())

		write(installed, service)
		Expect(apply("demo", want)).To(Equal([]string{"  Enable demo.service", "  Start demo.service"}))
		fake.Calls()
		Expect(retire("demo", units.RetireOptions{})).To(Equal([]string{"  Stop demo.service", "  Disable demo.service"}))
		Expect(installed).To(BeAnExistingFile())
	})

	It("leaves a unit running that ran before the install", func() {
		fake.Set(GinkgoT(), "packaged/"+unit, service)
		fake.Set(GinkgoT(), "enabled/"+unit, "")
		fake.Set(GinkgoT(), "active/"+unit, "active")
		want.Source = ""
		Expect(apply("demo", want)).To(BeEmpty())
		Expect(retire("demo", units.RetireOptions{})).To(BeEmpty())
		Expect(fake.State(unit)).To(Equal("enabled active"))
	})

	It("moves from its own file to the unit of a package", func() {
		apply("demo", want)
		fake.Set(GinkgoT(), "packaged/"+unit, other)
		want.Source = ""
		fake.Calls()
		Expect(apply("demo", want)).To(Equal([]string{
			"  Stop demo.service", "  Disable demo.service", "  Remove " + installed, "  Reload the unit files of the user's systemd",
			"  Enable demo.service", "  Start demo.service",
		}))
	})

	DescribeTable("explains a unit that can't work", func(content string, message string) {
		if content == "" {
			want.Source = ""
		} else {
			write(source, content)
		}
		_, err := units.Apply(context.Background(), "demo", want, units.Options{})
		Expect(err).To(MatchError(ContainSubstring(message)))
		Expect(err).NotTo(MatchError(units.ErrUnavailable))
	},
		Entry("an unknown one", "", "there is no user unit demo.service"),
		Entry("one that can't be enabled", "[Service]\nExecStart=/bin/true\n", "no [Install] section"),
		Entry("one that fails at once", "[Service]\nExecStart=/bin/false\n[Install]\n", "was started and failed"),
	)

	It("explains a masked unit and a static one of a package", func() {
		want.Source = ""
		fake.Set(GinkgoT(), "packaged/"+unit, "[Service]\nExecStart=/bin/true\n")
		_, err := units.Apply(context.Background(), "demo", want, units.Options{})
		Expect(err).To(MatchError(ContainSubstring("no [Install] section")))
		Expect(os.MkdirAll(filepath.Dir(installed), 0o700)).To(Succeed())
		Expect(os.Symlink(os.DevNull, installed)).To(Succeed())
		_, err = units.Apply(context.Background(), "demo", want, units.Options{})
		Expect(err).To(MatchError(ContainSubstring("is masked")))
	})

	It("doesn't use a source that changed after the plan was confirmed", func() {
		want.Digest = execinputs.Digest([]byte(other))
		_, err := units.Apply(context.Background(), "demo", want, units.Options{})
		Expect(err).To(MatchError(execinputs.ErrChanged))
		Expect(installed).NotTo(BeAnExistingFile())
	})

	It("says when there is no user systemd, and changes nothing", func() {
		fake.Set(GinkgoT(), "off", "")
		for _, dry := range []bool{true, false} {
			_, err := units.Apply(context.Background(), "demo", want, units.Options{Dry: dry})
			Expect(err).To(MatchError(units.ErrUnavailable))
			Expect(err).To(MatchError(ContainSubstring("No medium found")))
		}
		Expect(installed).NotTo(BeAnExistingFile())
		Expect(recorded("demo")).To(BeEmpty())
		GinkgoT().Setenv("PATH", GinkgoT().TempDir())
		_, err := units.Apply(context.Background(), "demo", want, units.Options{})
		Expect(err).To(MatchError(units.ErrUnavailable))
		Expect(err).To(MatchError(ContainSubstring("systemctl isn't installed")))
	})

	It("still disables and removes a unit while no user systemd runs", func() {
		apply("demo", want)
		fake.Set(GinkgoT(), "off", "")
		fake.Calls()
		Expect(retire("demo", units.RetireOptions{})).To(Equal([]string{"  Disable demo.service", "  Remove " + installed}))
		Expect(fake.Calls()).To(Equal([]string{"disable demo.service"}))
		Expect(installed).NotTo(BeAnExistingFile())
	})

	It("enables every unit again without a user systemd, and names what can't start", func() {
		second := units.Wanted{Unit: "second.service", Source: source, Enable: true}
		apply("demo", want)
		fake.Calls()
		apply("demo", second)
		_, stopped, err := units.Deactivate(context.Background(), "demo", units.RetireOptions{}, units.Options{})
		Expect(err).NotTo(HaveOccurred())
		Expect(stopped).To(HaveLen(2))
		fake.Set(GinkgoT(), "off", "")
		Expect(units.Reactivate(context.Background(), "demo", stopped)).To(MatchError(units.ErrUnavailable))
		Expect(fake.State(unit)).To(Equal("enabled"))
		Expect(fake.State(second.Unit)).To(Equal("enabled"))
	})

	It("keeps the file but not the unit's state with KeepFiles, and knows it again", func() {
		apply("demo", want)
		fake.Calls()
		Expect(retire("demo", units.RetireOptions{KeepFiles: true})).To(Equal([]string{"  Stop demo.service", "  Disable demo.service"}))
		Expect(installed).To(BeAnExistingFile())
		fake.Calls()
		Expect(apply("demo", want)).To(Equal([]string{"  Enable demo.service", "  Start demo.service"}))
		fake.Calls()
		Expect(retire("demo", units.RetireOptions{})).To(ContainElement("  Remove " + installed))
	})

	It("hands a unit over to another application that uses it", func() {
		apply("demo", want)
		fake.Calls()
		Expect(apply("other", want)).To(BeEmpty())
		Expect(retire("demo", units.RetireOptions{})).To(BeEmpty())
		Expect(fake.State(unit)).To(Equal("enabled active"))
		Expect(recorded("demo")).To(BeEmpty())
		Expect(retire("other", units.RetireOptions{})).To(HaveLen(4))
		Expect(installed).NotTo(BeAnExistingFile())
	})

	It("doesn't hand a unit over to an application that goes too, or that is gone", func() {
		apply("demo", want)
		fake.Calls()
		apply("other", want)
		Expect(retire("demo", units.RetireOptions{Skip: []string{"other"}})).To(HaveLen(4))
		Expect(units.Forget("other")).To(Succeed())
		fake.Calls()

		apply("first", want)
		fake.Calls()
		apply("second", want)
		retire("first", units.RetireOptions{KeepFiles: true})
		fake.Calls()
		Expect(retire("second", units.RetireOptions{KeepFiles: true})).To(HaveLen(2))
		fake.Calls()
		apply("third", want)
		fake.Calls()
		Expect(retire("third", units.RetireOptions{})).NotTo(BeEmpty())
	})

	It("retires only the units that are no longer declared", func() {
		second := units.Wanted{Unit: "second.service", Source: source, Enable: true, Now: true}
		apply("demo", want)
		fake.Calls()
		apply("demo", second)
		fake.Calls()
		Expect(retire("demo", units.RetireOptions{Keep: []string{"second.service"}})).To(HaveLen(4))
		Expect(recorded("demo")).To(Equal([]string{"second.service"}))
		Expect(units.Files("demo")).To(HaveLen(1))
		Expect(units.Forget("demo")).To(Succeed())
		Expect(recorded("demo")).To(BeEmpty())
	})

	It("starts the units again when the removal fails", func() {
		apply("demo", want)
		Expect(units.Uninstall(context.Background(), "demo", func() error {
			Expect(fake.State(unit)).To(BeEmpty())
			return os.ErrPermission
		})).To(MatchError(os.ErrPermission))
		Expect(fake.State(unit)).To(Equal("enabled active"))
		fake.Calls()
		Expect(apply("demo", want)).To(BeEmpty(), "its record is as before")
		Expect(units.Uninstall(context.Background(), "demo", func() error { return nil })).To(Succeed())
		Expect(installed).NotTo(BeAnExistingFile())
	})

	It("enables the other units offline when one can't be enabled", func() {
		const second = "second.service"
		want.Now = false
		apply("demo", want)
		fake.Calls()
		other := want
		other.Unit, other.Source = second, filepath.Join(home, "files", second)
		write(other.Source, service)
		apply("demo", other)
		fake.Set(GinkgoT(), "off", "")
		Expect(units.Uninstall(context.Background(), "demo", func() error {
			Expect(fake.State(unit) + fake.State(second)).To(BeEmpty())
			Expect(os.Remove(installed)).To(Succeed())
			return os.ErrPermission
		})).To(And(MatchError(ContainSubstring(unit)), MatchError(os.ErrPermission)))
		Expect(fake.State(second)).To(Equal("enabled"))
	})

	It("gives up on a unit that doesn't start again", func() {
		DeferCleanup(units.SetReactivateTimeout(500 * time.Millisecond))
		apply("demo", want)
		fake.Set(GinkgoT(), "hang", "")
		ctx, cancel := context.WithCancel(context.Background())
		started := time.Now()
		err := units.Uninstall(ctx, "demo", func() error {
			cancel()
			return os.ErrPermission
		})
		Expect(err).To(And(MatchError(os.ErrPermission), MatchError(context.DeadlineExceeded)))
		Expect(time.Since(started)).To(BeNumerically("<", 20*time.Second))
	})

	It("still owns a shared unit when its removal fails", func() {
		apply("demo", want)
		fake.Calls()
		apply("other", want)
		Expect(units.Uninstall(context.Background(), "demo", func() error { return os.ErrPermission })).To(MatchError(os.ErrPermission))
		Expect(recorded("demo")).To(Equal([]string{unit}))
		Expect(retire("other", units.RetireOptions{})).To(BeEmpty(), "demo still needs the unit")
		Expect(fake.State(unit)).To(Equal("enabled active"))
		Expect(retire("demo", units.RetireOptions{})).To(HaveLen(4))
	})

	It("disables a packaged unit whose install was interrupted after it was enabled", func() {
		packaged := units.Wanted{Unit: unit, Enable: true}
		write(fake.Path("packaged/"+unit), service)
		fake.Set(GinkgoT(), "refuse-enable", "")
		_, err := units.Apply(context.Background(), "demo", packaged, units.Options{})
		Expect(err).To(MatchError(ContainSubstring("Access denied")))
		fake.Calls()
		Expect(retire("demo", units.RetireOptions{})).To(BeEmpty(), "nothing was enabled")

		Expect(os.Remove(fake.Path("refuse-enable"))).To(Succeed())
		fake.Set(GinkgoT(), "interrupt", "")
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		go func() {
			defer cancel()
			for range 200 {
				if fake.State(unit) != "" {
					return
				}
				time.Sleep(50 * time.Millisecond)
			}
		}()
		_, err = units.Apply(ctx, "demo", packaged, units.Options{})
		Expect(err).To(MatchError(context.Canceled))
		Expect(os.Remove(fake.Path("interrupt"))).To(Succeed())
		fake.Calls()
		Expect(retire("demo", units.RetireOptions{})).To(Equal([]string{"  Disable demo.service"}))
	})

	It("previews what an install does after the old channel has stopped the unit", func() {
		apply("demo", want)
		write(source, other)
		fake.Calls()
		preview, err := units.Apply(context.Background(), "demo", want, units.Options{Dry: true, Deactivated: true})
		Expect(err).NotTo(HaveOccurred())
		_, _, err = units.Deactivate(context.Background(), "demo", units.RetireOptions{}, units.Options{})
		Expect(err).NotTo(HaveOccurred())
		steps, err := units.Apply(context.Background(), "demo", want, units.Options{})
		Expect(err).NotTo(HaveOccurred())
		Expect(preview).To(Equal(steps))
		Expect(lines(steps)).To(HaveLen(4))
	})

	It("doesn't remove anything when a unit can't be stopped", func() {
		apply("demo", want)
		fake.Set(GinkgoT(), "refuse-stop", "")
		Expect(units.Uninstall(context.Background(), "demo", func() error { Fail("removed"); return nil })).
			To(MatchError(ContainSubstring("Job for demo.service failed")))
		Expect(installed).To(BeAnExistingFile())
	})

	It("reports what is wrong with a unit", func() {
		state := func() units.State {
			GinkgoHelper()
			states, err := units.States(context.Background(), "demo")
			Expect(err).NotTo(HaveOccurred())
			Expect(states).To(HaveLen(1))
			return states[0]
		}
		apply("demo", want)
		Expect(state()).To(Equal(units.State{Unit: unit, Active: "active"}))
		fake.Set(GinkgoT(), "active/"+unit, "failed")
		Expect(state().Problem).To(Equal("it failed"))
		fake.Set(GinkgoT(), "active/"+unit, "inactive")
		Expect(state().Problem).To(Equal("it isn't running"))
		Expect(os.Remove(fake.Path("enabled/" + unit))).To(Succeed())
		Expect(state().Problem).To(Equal("it isn't enabled"))
		Expect(os.Remove(installed)).To(Succeed())
		Expect(state().Problem).To(Equal("its unit file is missing"))
		fake.Set(GinkgoT(), "off", "")
		Expect(state().Problem).To(ContainSubstring("no user systemd"))
	})

	Describe("under sudo", func() {
		It("works as the user who called sudo, in a process of its own", func() {
			rootHome := GinkgoT().TempDir()
			DeferCleanup(testhelper.FakeSudo(rootHome, home, "alice", 4242, 4242))
			var ran int
			DeferCleanup(testhelper.FakePrivilegeAdapterInstall(func(ctx context.Context, plan sdk.ExecutionPlan, streams sdk.OperationIO) error {
				ran++
				Expect(plan.IntendedUser.Username).To(Equal("alice"))
				inner := sdk.NewPrivilegeResolver
				sdk.NewPrivilegeResolver = func() sdk.PrivilegeResolver { return sdk.PrivilegeResolver{} }
				defer func() { sdk.NewPrivilegeResolver = inner }()
				handled, err := units.RunHelper(ctx, []string{"__devex-systemd-user"}, streams.Stdin, streams.Stdout, streams.Stderr)
				Expect(handled).To(BeTrue())
				return err
			}))
			steps, err := units.Apply(context.Background(), "demo", want, units.Options{})
			Expect(err).NotTo(HaveOccurred())
			Expect(steps).To(HaveLen(4))
			Expect(installed).To(BeAnExistingFile())
			Expect(units.Recorded("demo")).To(Equal([]string{unit}))
			fake.Set(GinkgoT(), "off", "")
			want.Now = false
			_, err = units.Apply(context.Background(), "demo", want, units.Options{})
			Expect(err).To(MatchError(units.ErrUnavailable), "the kind of the error survives the other process")
			Expect(ran).To(Equal(2))
			Expect(filepath.Join(rootHome, ".config", "systemd")).NotTo(BeADirectory())
		})

		It("refuses a broken request and ignores other arguments", func() {
			var stdout, stderr bytes.Buffer
			Expect(units.RunHelper(context.Background(), []string{"status"}, nil, &stdout, &stderr)).To(BeFalse())
			handled, err := units.RunHelper(context.Background(), []string{"__devex-systemd-user"}, bytes.NewBufferString("{"), &stdout, &stderr)
			Expect(handled).To(BeTrue())
			Expect(err).To(HaveOccurred())
			handled, err = units.RunHelper(context.Background(), []string{"__devex-systemd-user"},
				bytes.NewBufferString(`{"action":"nonsense","app":"demo","dir":"`+home+`/records"}`), &stdout, &stderr)
			Expect(handled).To(BeTrue())
			Expect(err).NotTo(HaveOccurred())
			var result map[string]any
			Expect(json.Unmarshal(stdout.Bytes(), &result)).To(Succeed())
			Expect(result["error"]).To(ContainSubstring("nonsense"))
		})
	})
})

var _ = Describe("a system other than Linux (#848)", func() {
	It("has no user systemd", func() {
		if runtime.GOOS == "linux" {
			Skip("this is Linux")
		}
		home := GinkgoT().TempDir()
		testhelper.SetProfileEnv(GinkgoT(), home)
		source := filepath.Join(home, unit)
		Expect(os.WriteFile(source, []byte(service), 0o600)).To(Succeed())
		_, err := units.Apply(context.Background(), "demo", units.Wanted{Unit: unit, Source: source, Enable: true, Now: true}, units.Options{})
		Expect(err).To(MatchError(units.ErrUnavailable))
		Expect(err).To(MatchError(ContainSubstring("Linux only")))
		Expect(filepath.Join(home, ".config")).NotTo(BeADirectory())
	})
})
