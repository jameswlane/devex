package tryrun

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"

	"github.com/jameswlane/devex/apps/cli/internal/shellrc"
	"github.com/jameswlane/devex/apps/cli/internal/state"
	"github.com/jameswlane/devex/apps/cli/internal/trybox"
	"github.com/jameswlane/devex/apps/cli/internal/types"
	managed "github.com/jameswlane/devex/packages/plugin-sdk/shellrc"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

func line(r Result) string {
	data, err := json.Marshal(r)
	Expect(err).NotTo(HaveOccurred())
	return string(data) + "\n"
}

var _ = Describe("trial evidence", func() {
	var plan Plan
	var data bytes.Buffer
	var journal Journal
	var a types.CrossPlatformApp
	BeforeEach(func() {
		data.Reset()
		a = app("Ollama", "apt")
		plan = Plan{}
		plan.Spec.add(a.Name, Install, 0, "")
		journal = Journal{Write: func(r Result) error { return json.NewEncoder(&data).Encode(r) }, Check: func(context.Context, types.CrossPlatformApp) bool { return true }}
	})
	It("never accepts a missing, duplicate, incomplete, unknown or malformed answer as proof", func() {
		id := plan.Spec.Steps[0].ID
		good := line(Result{id, Worked, "ok"})
		for _, in := range []string{"", good + good, strings.TrimSpace(good), good + "junk\n", line(Result{"unknown", Worked, "ok"}), line(Result{id, "passed", "ok"}), line(Result{id, Worked, ""}), strings.Replace(good, `"status"`, `"status":"failed","status"`, 1)} {
			Expect(ExitCode(plan.Merge([]byte(in)))).To(Equal(3), in)
		}
		Expect(ExitCode(plan.Merge([]byte(good)))).To(Equal(0))
		Expect(plan.Merge([]byte(good + line(Result{"install/0/other", Worked, "ok"})))).To(Equal(plan.Merge([]byte(good))))
		Expect(ExitCode(plan.Merge([]byte(good + line(Result{id, Failed, "bad"}))))).To(Equal(1))
	})
	It("does not accept an unchecked shell result for a copy step", func() {
		plan.Spec.add(a.Name, Post, 0, "")
		result := line(Result{plan.Spec.Steps[0].ID, Worked, "ok"}) + line(Result{plan.Spec.Steps[1].ID, ran, unchecked})
		Expect(ExitCode(plan.Merge([]byte(result)))).To(Equal(3))
	})
	It("keeps host skips and failures above a successful install", func() {
		plan.Spec.add(a.Name, Post, 0, serviceReason)
		result := line(Result{plan.Spec.Steps[0].ID, Worked, "installed with apt"}) + line(Result{plan.Spec.Steps[1].ID, Worked, "ok"})
		groups := plan.Merge([]byte(result))
		Expect(groups).To(HaveLen(1))
		Expect(groups[0].Detail).To(Equal(serviceReason + " (the program itself installed)"))
		Expect(ExitCode(groups)).To(Equal(3))
		plan.Spec.add(a.Name, File, 0, "")
		result += line(Result{plan.Spec.Steps[2].ID, Failed, "copy failed"})
		Expect(ExitCode(plan.Merge([]byte(result)))).To(Equal(1))
	})
	It("downgrades dependents if a service was discovered during the run", func() {
		b := app("client", "apt")
		b.DependsOn = []string{a.Name}
		plan.Spec.Apps = []Application{application(a, a.SelectedOption()), application(b, b.SelectedOption())}
		plan.Spec.add(a.Name, Script, 0, "")
		plan.Spec.add(b.Name, Install, 0, "")
		result := line(Result{plan.Spec.Steps[0].ID, Worked, "ok"}) + line(Result{plan.Spec.Steps[1].ID, NotTried, serviceReason}) + line(Result{plan.Spec.Steps[2].ID, Worked, "ok"})
		groups := plan.Merge([]byte(result))
		Expect(groups[1].Status).To(Equal(NotTried))
		Expect(groups[1].Detail).To(ContainSubstring("requires Ollama"))
	})
	It("requires an installed check even after exit zero", func(ctx SpecContext) {
		journal.Spec = plan.Spec
		journal.Check = func(context.Context, types.CrossPlatformApp) bool { return false }
		journal.Observe(ctx, a, "installed", nil)
		Expect(plan.Merge(data.Bytes())[0].Detail).To(Equal(unchecked))
		Expect(ExitCode(plan.Merge(data.Bytes()))).To(Equal(3))
	})
	It("records unchecked shell hooks as details and demands a destination for a file", func(ctx SpecContext) {
		path := filepath.Join(GinkgoT().TempDir(), "config")
		source := filepath.Join(GinkgoT().TempDir(), "source")
		Expect(os.WriteFile(source, []byte("present"), 0600)).To(Succeed())
		a.Hooks.PostInstall = []types.InstallCommand{{Shell: "true"}, {Copy: &types.CopyCommand{Source: source, Destination: path}}}
		plan.Spec.add(a.Name, Post, 0, "")
		plan.Spec.Steps[1].Unchecked = true
		plan.Spec.add(a.Name, Post, 1, "")
		journal.Spec = plan.Spec
		journal.Installed = map[string]bool{}
		journal.Observe(ctx, a, "installed", nil)
		Expect(ExitCode(plan.Merge(data.Bytes()))).To(Equal(3))
		Expect(os.WriteFile(path, []byte("present"), 0600)).To(Succeed())
		data.Reset()
		journal.Observe(ctx, a, "installed", nil)
		groups := plan.Merge(data.Bytes())
		Expect(ExitCode(groups)).To(Equal(3))
		Expect(groups[0].Status).To(Equal(Worked))
		Expect(groups[0].Detail).To(ContainSubstring("a hook " + unchecked))
		var out bytes.Buffer
		plan.Print(&out, trybox.Choice{}, groups, "", "", "")
		Expect(out.String()).To(ContainSubstring("1 of the applications that worked also ran a hook"))
	})
	It("requires the startup line, managed shell marker and destination file", func(ctx SpecContext) {
		if runtime.GOOS != "linux" {
			Skip("Linux shell startup files")
		}
		home := os.Getenv("HOME")
		hook := types.InstallCommand{ShellInit: map[string]string{"bash": "export TRY_LANGUAGE=en"}}
		opt := a.SelectedOption()
		opt.Hooks.PostInstall = []types.InstallCommand{hook}
		dest := filepath.Join(home, "prefs")
		source := filepath.Join(home, "source")
		Expect(os.WriteFile(source, []byte("prefs"), 0600)).To(Succeed())
		opt.ConfigFiles = []types.ConfigFile{{Source: source, Destination: dest}}
		shellCtx := shellrc.WithShell(ctx, "bash")
		status, _ := checkAction(shellCtx, Step{Kind: Post}, opt)
		Expect(status).To(Equal(NotTried))
		status, _ = checkAction(shellCtx, Step{Kind: File}, opt)
		Expect(status).To(Equal(NotTried))
		_, err := shellrc.ApplyHook(shellCtx, hook)
		Expect(err).NotTo(HaveOccurred())
		status, _ = checkAction(shellCtx, Step{Kind: Post}, opt)
		Expect(status).To(Equal(Worked))
		Expect(shellPresent(home, "bash")).To(BeFalse())
		_, err = managed.Merge(filepath.Join(home, ".bashrc"), []string{"# DevEx Shell Configuration"})
		Expect(err).NotTo(HaveOccurred())
		Expect(shellPresent(home, "bash")).To(BeTrue())
		// A refused copy leaves what was there before.
		Expect(os.WriteFile(dest, []byte("default"), 0600)).To(Succeed())
		status, _ = checkAction(shellCtx, Step{Kind: File}, opt)
		Expect(status).To(Equal(NotTried))
		Expect(os.Remove(dest)).To(Succeed())
		Expect(os.Symlink(source, dest)).To(Succeed())
		status, _ = checkAction(shellCtx, Step{Kind: File}, opt)
		Expect(status).To(Equal(NotTried))
		Expect(os.Remove(dest)).To(Succeed())
		Expect(os.WriteFile(dest, []byte("prefs"), 0600)).To(Succeed())
		status, _ = checkAction(shellCtx, Step{Kind: File}, opt)
		Expect(status).To(Equal(Worked))
		opt.Hooks.PostInstall = []types.InstallCommand{{Shell: "true", Copy: &types.CopyCommand{Source: source, Destination: dest}}}
		status, _ = checkAction(shellCtx, Step{Kind: Post}, opt)
		Expect(status).To(Equal(ran))
		Expect(os.Remove(dest)).To(Succeed())
		status, _ = checkAction(shellCtx, Step{Kind: Post}, opt)
		Expect(status).To(Equal(NotTried))
	})
	It("counts a preinstalled app only with the image's manager and all its packages", func() {
		image := trybox.Image{Distribution: "ubuntu", Packages: []string{"git", "sudo"}}
		Expect(prepared(image, app("git", "apt").SelectedOption())).To(BeTrue())
		Expect(prepared(image, app("git", "dnf").SelectedOption())).To(BeFalse())
		Expect(prepared(image, app("vim", "apt").SelectedOption())).To(BeFalse())
		Expect(prepared(image, types.InstallOption{Provider: "apt"})).To(BeFalse())
		opt := app("git", "apt").SelectedOption()
		opt.Config["sources"] = []any{map[string]any{"ppa": "example/broken"}}
		Expect(prepared(image, opt)).To(BeFalse())
		Expect(prepared(image, types.InstallOption{Provider: "apt", Config: types.ProviderConfig([]string{"git"}, map[string]any{"flags": []any{"--no-such-flag"}})})).To(BeFalse())
	})
	It("catches a vendor script that exits zero without its service", func(ctx SpecContext) {
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path == "/bad" {
				http.NotFound(w, r)
				return
			}
			fmt.Fprintln(w, "if command -v systemctl; then systemctl enable ollama; fi\nexit 0")
		}))
		defer server.Close()
		a.Install[0].Provider = "curlpipe"
		a.Install[0].Config = map[string]any{"url": server.URL}
		plan.Spec.add(a.Name, Script, 0, "")
		journal.Spec = plan.Spec
		Expect(journal.Begin(ctx, []types.CrossPlatformApp{a}, nil)).To(Succeed())
		journal.Observe(ctx, a, "installed", nil)
		groups := plan.Merge(data.Bytes())
		Expect(groups[0].Status).To(Equal(NotTried))
		Expect(groups[0].Detail).To(ContainSubstring(serviceReason))
		Expect(inspectScript(ctx, server.URL+"/bad")).To(ContainSubstring("couldn't be searched"))
	})
	It("doesn't blame a script that stopped because the container has no services", func(ctx SpecContext) {
		reply := "curl x | tar x"
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { fmt.Fprintln(w, reply) }))
		defer server.Close()
		a.Install[0].Provider = "curlpipe"
		a.Install[0].Config = map[string]any{"url": server.URL}
		plan.Spec.add(a.Name, Script, 0, "")
		journal.Spec = plan.Spec
		for script, want := range map[string]string{"systemctl start x": NotTried, "true": Failed} {
			data.Reset()
			reply = script
			Expect(journal.Begin(ctx, []types.CrossPlatformApp{a}, nil)).To(Succeed())
			journal.Observe(ctx, a, "failed", errors.New("exit status 127"))
			groups := plan.Merge(data.Bytes())
			Expect(groups[0].Status).To(Equal(want), script)
			if want == NotTried {
				Expect(groups[0].Detail).To(Equal("the install script stopped with an error, " + serviceReason))
			}
		}
	})
	It("attributes new installable units by package and summarizes the rest", func() {
		dir := GinkgoT().TempDir()
		write := func(name, body string) {
			Expect(os.WriteFile(filepath.Join(dir, name), []byte(body), 0600)).To(Succeed())
		}
		write("old.service", "[Install]")
		before, err := snapshot([]string{dir})
		Expect(err).NotTo(HaveOccurred())
		for _, name := range []string{"a.socket", "b.timer", "c.service", "d.path", "daemon.service"} {
			write(name, "[Unit]\n[Install]\n")
		}
		write("ignored.service", "[Unit]\n")
		after, err := snapshot([]string{dir})
		Expect(err).NotTo(HaveOccurred())
		a.Install[0].Config = types.ProviderConfig([]string{"daemon"}, nil)
		owner := "other"
		packageOf := func(string) string { return owner }
		groups, err := newUnits(before, after, []types.CrossPlatformApp{a}, packageOf)
		Expect(err).NotTo(HaveOccurred())
		Expect(groups[a.Name]).To(Equal([]string{"daemon.service"}))
		Expect(unitSummary(groups[""])).To(ContainSubstring("a.socket, b.timer, c.service and 1 more"))
		for _, name := range []string{"daemon", ""} {
			owner = name
			groups, err = newUnits(before, after, []types.CrossPlatformApp{a}, packageOf)
			Expect(err).NotTo(HaveOccurred())
			Expect(groups[a.Name]).To(HaveLen(5), "units of the package, or of no package with one application")
			Expect(groups[""]).To(BeEmpty())
		}
		groups, err = newUnits(before, after, []types.CrossPlatformApp{a, app("second", "apt")}, packageOf)
		Expect(err).NotTo(HaveOccurred())
		Expect(groups[""]).To(HaveLen(4))
	})
	It("finds units that are links and ignores masked ones", func() {
		if runtime.GOOS == "windows" {
			Skip("links need rights on Windows")
		}
		dir, opt := GinkgoT().TempDir(), filepath.Join(GinkgoT().TempDir(), "real.service")
		Expect(os.WriteFile(opt, []byte("[Install]\n"), 0600)).To(Succeed())
		Expect(os.Symlink(opt, filepath.Join(dir, "linked.service"))).To(Succeed())
		Expect(os.Symlink(os.DevNull, filepath.Join(dir, "masked.service"))).To(Succeed())
		Expect(os.Symlink(filepath.Join(dir, "gone"), filepath.Join(dir, "broken.service"))).To(Succeed())
		found, err := snapshot([]string{dir})
		Expect(err).NotTo(HaveOccurred())
		Expect(found).To(Equal(units{filepath.Join(dir, "linked.service"): true}))
	})
})

type fakeBox struct {
	calls       []string
	result      []byte
	cancel      context.CancelFunc
	readErr     error
	version     int
	exit        int
	closeErr    error
	leftoverErr error
}

func (b *fakeBox) Name() string                           { return "Docker" }
func (b *fakeBox) RemoveImageCommand(trybox.Image) string { return "docker image rm test" }
func (b *fakeBox) RemoveLeftovers(context.Context) (int, error) {
	b.calls = append(b.calls, "leftovers")
	return 0, b.leftoverErr
}
func (b *fakeBox) Start(_ context.Context, _ trybox.Options) (Box, error) {
	b.calls = append(b.calls, "start")
	return b, nil
}
func (b *fakeBox) Run(ctx context.Context, args []string, out, _ io.Writer) (int, error) {
	b.calls = append(b.calls, args[1])
	if args[1] == "--version" {
		return b.version, nil
	}
	fmt.Fprintln(out, "\x1b[2Jnoise of a package manager")
	fmt.Fprintln(Announce(out), "installing\x1b[2J password=hidden")
	if b.cancel != nil {
		b.cancel()
	}
	return b.exit, ctx.Err()
}
func (b *fakeBox) Read(ctx context.Context, _ string, _ int64) ([]byte, error) {
	b.calls = append(b.calls, "read")
	return b.result, errors.Join(b.readErr, ctx.Err())
}
func (b *fakeBox) Close() error     { b.calls = append(b.calls, "close"); return b.closeErr }
func (b *fakeBox) KeptHelp() string { return "docker exec test sh\ndocker rm test" }

var _ = Describe("trial lifecycle", func() {
	var plan Plan
	var run Run
	var engine *fakeBox
	var out bytes.Buffer
	BeforeEach(func() {
		out.Reset()
		plan = Plan{Redact: state.AuditRedactor(map[string]string{"password": "hidden"})}
		plan.Spec.add("a", Install, 0, "")
		engine = &fakeBox{result: []byte(line(Result{plan.Spec.Steps[0].ID, Worked, "installed\x1b[1mhidden\r\n" + strings.Repeat("x", 900)}))}
		run = Run{Engine: engine, Dir: filepath.Join(GinkgoT().TempDir(), "try"), Out: &out, InstallCommand: "devex install a", Choice: trybox.Choice{System: "Mint", StandIn: true, Image: trybox.Image{Name: "Ubuntu 24.04"}}}
	})
	It("preserves partial results on cancellation and still closes", func(ctx SpecContext) {
		canceled, cancel := context.WithCancel(ctx)
		defer cancel()
		engine.cancel = cancel
		code, err := plan.Execute(canceled, run)
		Expect(err).To(MatchError(ContainSubstring("canceled")))
		Expect(code).To(Equal(1))
		Expect(engine.calls).To(Equal([]string{"leftovers", "start", "--version", "try", "read", "close"}))
		Expect(out.String()).To(ContainSubstring("1 worked"))
	})
	It("shows a bounded, redacted result and saves only private files", func(ctx SpecContext) {
		run.Keep = true
		code, err := plan.Execute(ctx, run)
		Expect(err).NotTo(HaveOccurred())
		Expect(code).To(Equal(0))
		Expect(out.String()).To(SatisfyAll(ContainSubstring("stand-in for Mint"), ContainSubstring("devex install a"), ContainSubstring("docker image rm test"), ContainSubstring("docker rm test"), ContainSubstring("1 worked, 0 failed, 0 not tried")))
		Expect(out.String()).NotTo(Or(ContainSubstring("hidden"), ContainSubstring("\x1b"), ContainSubstring(strings.Repeat("x", 520))))
		for _, name := range []string{"result.json", "output.log"} {
			path := filepath.Join(run.Dir, name)
			saved, err := os.ReadFile(path)
			Expect(err).NotTo(HaveOccurred())
			Expect(string(saved)).NotTo(Or(ContainSubstring("hidden"), ContainSubstring("\x1b")))
			if runtime.GOOS != "windows" {
				info, err := os.Stat(path)
				Expect(err).NotTo(HaveOccurred())
				Expect(info.Mode().Perm()).To(Equal(os.FileMode(0600)))
			}
		}
	})
	It("shows what happens in the container while it runs", func(ctx SpecContext) {
		_, err := plan.Execute(ctx, run)
		Expect(err).NotTo(HaveOccurred())
		Expect(out.String()).To(MatchRegexp(`(?s)^installing.*password=.*Tried on`))
		Expect(out.String()).NotTo(ContainSubstring("noise"))
		saved, err := os.ReadFile(filepath.Join(run.Dir, "output.log"))
		Expect(err).NotTo(HaveOccurred())
		Expect(string(saved)).To(ContainSubstring("noise of a package manager"))
	})
	It("reports an exit code only when no step explains it", func(ctx SpecContext) {
		engine.exit = 1
		code, err := plan.Execute(ctx, run)
		Expect(code).To(Equal(1))
		Expect(err).To(MatchError(ContainSubstring("exited with code 1")))
		engine.result = []byte(line(Result{plan.Spec.Steps[0].ID, Failed, "apt: package not found"}))
		code, err = plan.Execute(ctx, run)
		Expect(code).To(Equal(1))
		Expect(err).NotTo(HaveOccurred())
	})
	It("continues with a warning when an earlier container can't be removed", func(ctx SpecContext) {
		engine.leftoverErr = errors.New("remove it with docker rm old")
		code, err := plan.Execute(ctx, run)
		Expect(err).NotTo(HaveOccurred())
		Expect(code).To(Equal(0))
		Expect(out.String()).To(ContainSubstring("Warning: remove it with docker rm old"))
	})
	It("names the time limit and keeps a failed removal", func(ctx SpecContext) {
		limited, cancel := context.WithTimeoutCause(ctx, 0, errors.New("the trial stopped after 1m"))
		defer cancel()
		engine.closeErr = errors.New("remove it with docker rm test")
		code, err := plan.Execute(limited, run)
		Expect(code).To(Equal(1))
		Expect(err.Error()).To(SatisfyAll(ContainSubstring("the trial stopped after 1m"), ContainSubstring("docker rm test"), Not(ContainSubstring("deadline"))))
	})
	It("shows no result when none could be read", func(ctx SpecContext) {
		engine.result, engine.readErr, engine.exit = nil, os.ErrNotExist, 1
		code, err := plan.Execute(ctx, run)
		Expect(code).To(Equal(1))
		Expect(err).To(HaveOccurred())
		Expect(out.String()).NotTo(Or(ContainSubstring("Tried on"), ContainSubstring("To install")))
		Expect(out.String()).To(ContainSubstring("output.log"))
	})
	It("says when the log was cut off", func() {
		var log logBuffer
		_, err := log.Write(bytes.Repeat([]byte("x\n"), logLimit))
		Expect(err).NotTo(HaveOccurred())
		Expect(string(log.clean(nil))).To(HaveSuffix("too long to keep.\n"))
	})
	It("refuses to install with a broken executable and reports failed cleanup", func(ctx SpecContext) {
		engine.version = 127
		engine.closeErr = errors.New("remove it with docker rm test")
		code, err := plan.Execute(ctx, run)
		Expect(code).To(Equal(1))
		Expect(err.Error()).To(SatisfyAll(ContainSubstring("couldn't start"), ContainSubstring("docker rm test")))
		Expect(engine.calls).To(Equal([]string{"leftovers", "start", "--version", "close"}))
	})
})
