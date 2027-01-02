package trybox

import (
	"archive/tar"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/jameswlane/devex/apps/cli/internal/filelock"
	"github.com/jameswlane/devex/apps/cli/internal/platform"
)

type fakeRunningProc struct {
	stdinR   *io.PipeReader
	stdinW   *io.PipeWriter
	stdoutR  *io.PipeReader
	stdoutW  *io.PipeWriter
	stderrR  *io.PipeReader
	stderrW  *io.PipeWriter
	waitCh   chan error
	onceTerm sync.Once
	termed   bool
	killed   bool
	mu       sync.Mutex
}

func newFakeRunningProc(printReady bool, stderrText string) *fakeRunningProc {
	inR, inW := io.Pipe()
	outR, outW := io.Pipe()
	errR, errW := io.Pipe()
	p := &fakeRunningProc{
		stdinR:  inR,
		stdinW:  inW,
		stdoutR: outR,
		stdoutW: outW,
		stderrR: errR,
		stderrW: errW,
		waitCh:  make(chan error, 1),
	}
	go func() {
		defer close(p.waitCh)
		defer func() {
			_ = outW.Close()
			_ = errW.Close()
		}()
		if stderrText != "" {
			_, _ = io.WriteString(errW, stderrText)
		}
		if !printReady {
			p.waitCh <- errors.New("exit status 1")
			return
		}
		_, _ = io.WriteString(outW, "ready\n")
		// Wait until DevEx closes stdin or terminates the process.
		_, _ = io.Copy(io.Discard, inR)
		p.waitCh <- nil
	}()
	return p
}

func (p *fakeRunningProc) Stdin() io.WriteCloser { return p.stdinW }
func (p *fakeRunningProc) Stdout() io.ReadCloser { return p.stdoutR }
func (p *fakeRunningProc) Stderr() io.ReadCloser { return p.stderrR }
func (p *fakeRunningProc) Wait() error           { return <-p.waitCh }
func (p *fakeRunningProc) Terminate() error {
	p.onceTerm.Do(func() {
		p.mu.Lock()
		p.termed = true
		p.mu.Unlock()
		_ = p.stdinR.Close()
		_ = p.stdinW.Close()
	})
	return nil
}

func (p *fakeRunningProc) Kill() error {
	p.mu.Lock()
	p.killed = true
	p.mu.Unlock()
	_ = p.stdoutR.Close()
	_ = p.stderrR.Close()
	return p.Terminate()
}

// engineFixture simulates a Docker or Podman engine in memory so Start/Run/Read/Close/RemoveLeftovers
// can be tested deterministically with full inspection of every call and tar payload.
type engineFixture struct {
	mu              sync.Mutex
	kind            engineKind
	stateDir        string
	runID           string
	imagePresent    bool
	imageMetaJSON   string
	inspectJSON     string
	insideProbeOut  string
	failStage       string
	failErrText     string
	blockStage      string
	blockStarted    chan struct{}
	calls           []recordedCall
	stages          []string
	copiedFiles     map[string][]byte
	copiedModes     map[string]int64
	lastRunProc     *fakeRunningProc
	rmCallCtxErr    error
	rmAlreadyGone   bool
	rmFail          bool
	rmErrText       string
	vanishedID      string
	containers      []containerInspect
	removedIDs      []string
	afterPs         func()
	customRunOutput string
	customRunCode   int
	customReadData  []byte
	customReadErr   string
}

func newEngineFixture(kind engineKind, stateDir string) *engineFixture {
	return &engineFixture{
		kind:          kind,
		stateDir:      stateDir,
		runID:         "abcdef0123456789",
		imagePresent:  true,
		imageMetaJSON: `[{"Size":29804989,"Architecture":"amd64","Config":{"Env":["PATH=/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin"],"Volumes":null}}]`,
		inspectJSON:   cleanInspectJSON(),
		insideProbeOut: strings.Join([]string{
			"ENV:PATH",
			"ENV:HOME",
			"ENV:HOSTNAME",
			"ENV:PWD",
			"ENV:SHLVL",
			"ENV:_",
			"CapPrm:\t00000000a00400fb",
			"CapEff:\t00000000a00400fb",
			"CapBnd:\t00000000a00400fb",
			"CapAmb:\t0000000000000000",
		}, "\n") + "\n",
		copiedFiles: make(map[string][]byte),
		copiedModes: make(map[string]int64),
	}
}

func cleanInspectJSON() string {
	item := containerInspect{
		ID: "cid-1",
	}
	item.Config.Env = []string{
		"PATH=/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin",
		"HOME=/root",
		"HOSTNAME=abc123",
	}
	item.HostConfig.NetworkMode = "bridge"
	item.HostConfig.PidMode = "private"
	item.HostConfig.IpcMode = "private"
	item.HostConfig.UTSMode = "private"
	item.HostConfig.CapAdd = []string{
		"CAP_CHOWN", "CAP_DAC_OVERRIDE", "CAP_FOWNER", "CAP_FSETID",
		"CAP_SETGID", "CAP_SETUID", "CAP_SETFCAP", "CAP_KILL",
		"CAP_SYS_CHROOT", "CAP_AUDIT_WRITE",
	}
	raw, err := json.Marshal([]containerInspect{item})
	Expect(err).NotTo(HaveOccurred())
	return string(raw)
}

func (f *engineFixture) engine() *Engine {
	cli := "docker"
	bin := "/usr/bin/docker"
	endpoint := "unix:///var/run/docker.sock"
	if f.kind == enginePodman {
		cli = "podman"
		bin = "/usr/bin/podman"
		endpoint = ""
	}
	deps := engineDeps{
		runner: f,
		getenv: func(string) string { return "" },
		environ: func() []string {
			return []string{"HOME=/tmp/fakehome", "PATH=/usr/bin"}
		},
		stateDir: func() (string, error) { return f.stateDir, nil },
		newRunID: func() (string, error) { return f.runID, nil },
		arch:     "amd64",
	}
	return &Engine{
		kind:     f.kind,
		binary:   bin,
		cliName:  cli,
		endpoint: endpoint,
		deps:     deps,
	}
}

func (f *engineFixture) LookPath(file string) (string, error) {
	return "/usr/bin/" + file, nil
}

func (f *engineFixture) Start(spec commandSpec) (runningProcess, error) {
	f.mu.Lock()
	f.calls = append(f.calls, recordedCall{
		Name: spec.Name,
		Args: append([]string(nil), spec.Args...),
		Env:  append([]string(nil), spec.Env...),
	})
	f.stages = append(f.stages, "launch")
	failStage := f.failStage
	blockStage := f.blockStage
	blockStarted := f.blockStarted
	f.mu.Unlock()

	if failStage == "launch-start" {
		return nil, errors.New("failed to launch engine binary")
	}
	if failStage == "launch-no-ready" {
		p := newFakeRunningProc(false, "image error")
		f.mu.Lock()
		f.lastRunProc = p
		f.mu.Unlock()
		return p, nil
	}
	if failStage == "launch-stuck" {
		// Ends its output, but not its error output, and ignores everything else.
		inR, inW := io.Pipe()
		outR, outW := io.Pipe()
		errR, errW := io.Pipe()
		p := &fakeRunningProc{
			stdinR: inR, stdinW: inW, stdoutR: outR, stdoutW: outW, stderrR: errR, stderrW: errW,
			waitCh: make(chan error, 1),
		}
		p.waitCh <- nil
		_ = outW.Close()
		close(blockStarted)
		f.mu.Lock()
		f.lastRunProc = p
		f.mu.Unlock()
		return p, nil
	}
	if blockStage == "launch" {
		// Never writes ready; waits for stdin close or Terminate.
		inR, inW := io.Pipe()
		outR, outW := io.Pipe()
		errR, errW := io.Pipe()
		p := &fakeRunningProc{
			stdinR: inR, stdinW: inW, stdoutR: outR, stdoutW: outW, stderrR: errR, stderrW: errW,
			waitCh: make(chan error, 1),
		}
		go func() {
			defer close(p.waitCh)
			defer func() { _ = outW.Close(); _ = errW.Close() }()
			if blockStarted != nil {
				close(blockStarted)
			}
			_, _ = io.Copy(io.Discard, inR)
			p.waitCh <- nil
		}()
		f.mu.Lock()
		f.lastRunProc = p
		f.mu.Unlock()
		return p, nil
	}
	p := newFakeRunningProc(true, "")
	f.mu.Lock()
	f.lastRunProc = p
	f.mu.Unlock()
	return p, nil
}

func (f *engineFixture) Run(ctx context.Context, spec commandSpec) (int, error) {
	var stdinBytes []byte
	if spec.Stdin != nil {
		var err error
		stdinBytes, err = io.ReadAll(spec.Stdin)
		if err != nil {
			return -1, err
		}
	}

	sub, rest := subcommandFromArgs(spec.Args)
	f.mu.Lock()
	f.calls = append(f.calls, recordedCall{
		Name:  spec.Name,
		Args:  append([]string(nil), spec.Args...),
		Env:   append([]string(nil), spec.Env...),
		Stdin: stdinBytes,
	})
	failStage := f.failStage
	failErrText := f.failErrText
	blockStage := f.blockStage
	blockStarted := f.blockStarted
	f.mu.Unlock()

	waitBlock := func(stage string) (int, error, bool) {
		if blockStage != stage {
			return 0, nil, false
		}
		if blockStarted != nil {
			select {
			case <-blockStarted:
			default:
				close(blockStarted)
			}
		}
		<-ctx.Done()
		return -1, ctx.Err(), true
	}

	switch sub {
	case "image":
		if len(rest) >= 1 && rest[0] == "inspect" {
			f.mu.Lock()
			present := f.imagePresent
			meta := f.imageMetaJSON
			f.mu.Unlock()
			if !present {
				_, _ = io.WriteString(spec.Stderr, "Error: No such image\n")
				return 1, errors.New("exit status 1")
			}
			_, _ = io.WriteString(spec.Stdout, meta)
			return 0, nil
		}
	case "pull":
		f.recordStage("pull")
		if code, err, blocked := waitBlock("pull"); blocked {
			return code, err
		}
		if failStage == "pull" {
			_, _ = io.WriteString(spec.Stderr, "pull access denied\n")
			return 1, errors.New("exit status 1")
		}
		f.mu.Lock()
		f.imagePresent = true
		f.mu.Unlock()
		return 0, nil
	case "run":
		f.recordStage("launch-keep")
		if failStage == "launch-keep" {
			_, _ = io.WriteString(spec.Stderr, "cannot start kept container\n")
			return 1, errors.New("exit status 1")
		}
		return 0, nil
	case "ps":
		f.recordStage("ps")
		if f.afterPs != nil {
			f.afterPs()
		}
		f.mu.Lock()
		var ids []string
		for _, c := range f.containers {
			ids = append(ids, c.ID)
		}
		f.mu.Unlock()
		if len(ids) > 0 {
			_, _ = io.WriteString(spec.Stdout, strings.Join(ids, "\n")+"\n")
		}
		return 0, nil
	case "inspect":
		f.recordStage("inspect")
		f.mu.Lock()
		ctrs := f.containers
		insp := f.inspectJSON
		f.mu.Unlock()
		if len(ctrs) > 0 && len(rest) > 0 && !strings.HasPrefix(rest[0], "devex-try-") {
			for _, ctr := range ctrs {
				if ctr.ID == rest[0] && ctr.ID != f.vanishedID {
					raw, _ := json.Marshal([]containerInspect{ctr})
					_, _ = spec.Stdout.Write(raw)
					return 0, nil
				}
			}
			_, _ = io.WriteString(spec.Stderr, "Error: No such object: "+rest[0]+"\n")
			return 1, errors.New("exit status 1")
		}
		_, _ = io.WriteString(spec.Stdout, insp)
		return 0, nil
	case "cp":
		f.recordStage("cp")
		if failStage == "cp" {
			_, _ = io.WriteString(spec.Stderr, "cp failed\n")
			return 1, errors.New("exit status 1")
		}
		tr := tar.NewReader(bytes.NewReader(stdinBytes))
		for {
			hdr, err := tr.Next()
			if errors.Is(err, io.EOF) {
				break
			}
			if err != nil {
				return 1, err
			}
			data, err := io.ReadAll(tr)
			if err != nil {
				return 1, err
			}
			f.mu.Lock()
			f.copiedFiles["/"+hdr.Name] = data
			f.copiedModes["/"+hdr.Name] = hdr.Mode
			f.mu.Unlock()
		}
		return 0, nil
	case "rm":
		f.recordStage("rm")
		f.mu.Lock()
		f.rmCallCtxErr = ctx.Err()
		if len(rest) > 0 {
			f.removedIDs = append(f.removedIDs, rest[len(rest)-1])
		}
		alreadyGone := f.rmAlreadyGone
		rmFail := f.rmFail
		f.mu.Unlock()
		if alreadyGone {
			_, _ = io.WriteString(spec.Stderr, "Error: No such container\n")
			return 1, errors.New("exit status 1")
		}
		if rmFail {
			text := f.rmErrText
			if text == "" {
				text = "daemon busy\n"
			}
			_, _ = io.WriteString(spec.Stderr, text)
			return 1, errors.New("exit status 1")
		}
		return 0, nil
	case "exec":
		joined := strings.Join(rest, " ")
		switch {
		case strings.Contains(joined, "/proc/self/environ"):
			f.recordStage("probe")
			_, _ = io.WriteString(spec.Stdout, f.insideProbeOut)
			return 0, nil
		case strings.Contains(joined, "sudo -n true"):
			f.recordStage("sudo-check")
			if failStage == "sudo-check" {
				_, _ = io.WriteString(spec.Stderr, "sudo: PAM account management error\n")
				return 1, errors.New("exit status 1")
			}
			return 0, nil
		case strings.Contains(joined, runWrapperPath):
			f.recordStage("run-cmd")
			if code, err, blocked := waitBlock("run-cmd"); blocked {
				return code, err
			}
			f.mu.Lock()
			out := f.customRunOutput
			code := f.customRunCode
			f.mu.Unlock()
			if out != "" && spec.Stdout != nil {
				_, _ = io.WriteString(spec.Stdout, out)
			}
			if code != 0 {
				return code, errors.New("nonzero exit")
			}
			return 0, nil
		case strings.Contains(joined, "head -c"):
			f.recordStage("read")
			f.mu.Lock()
			readErr := f.customReadErr
			data := f.customReadData
			f.mu.Unlock()
			if readErr != "" {
				_, _ = io.WriteString(spec.Stderr, readErr)
				return 1, errors.New("exit status 1")
			}
			if spec.Stdout != nil {
				_, _ = spec.Stdout.Write(data)
			}
			return 0, nil
		default:
			script := string(stdinBytes)
			switch {
			case strings.Contains(script, "apt-get install"),
				strings.Contains(script, "dnf install"),
				strings.Contains(script, "zypper"),
				strings.Contains(script, "pacman -Syu"):
				f.recordStage("prepare-pkgs")
				if code, err, blocked := waitBlock("prepare-pkgs"); blocked {
					return code, err
				}
				if failStage == "prepare-pkgs" {
					msg := failErrText
					if msg == "" {
						msg = "package mirror unreachable\n"
					}
					_, _ = io.WriteString(spec.Stderr, msg)
					return 1, errors.New("exit status 1")
				}
			case strings.Contains(script, "useradd"):
				f.recordStage("prepare-user")
				if failStage == "prepare-user" {
					_, _ = io.WriteString(spec.Stderr, "useradd failed\n")
					return 1, errors.New("exit status 1")
				}
			case strings.Contains(script, "mkdir"):
				f.recordStage("pre-copy-dirs")
			case strings.Contains(script, "chmod"):
				f.recordStage("post-copy-chown")
				if failStage == "post-copy-chown" {
					msg := failErrText
					if msg == "" {
						msg = "chown failed\n"
					}
					_, _ = io.WriteString(spec.Stderr, msg)
					return 1, errors.New("exit status 1")
				}
			}
			return 0, nil
		}
	}
	return 0, nil
}

func (f *engineFixture) recordStage(stage string) {
	f.mu.Lock()
	f.stages = append(f.stages, stage)
	f.mu.Unlock()
}

func subcommandFromArgs(args []string) (string, []string) {
	for i := 0; i < len(args); i++ {
		if args[i] == "--host" || args[i] == "--config" || args[i] == "--default-mounts-file" || args[i] == "--hooks-dir" {
			i++
			continue
		}
		if strings.HasPrefix(args[i], "-") {
			continue
		}
		return args[i], args[i+1:]
	}
	return "", nil
}

func ubuntu24Image() Image {
	choice, err := ImageFor(platform.DetectionResult{
		OS: "linux", Distribution: "ubuntu", Version: "24.04", Architecture: "amd64",
	})
	Expect(err).NotTo(HaveOccurred())
	return choice.Image
}

func fedora44Image() Image {
	choice, err := ImageFor(platform.DetectionResult{
		OS: "linux", Distribution: "fedora", Version: "44", Architecture: "amd64",
	})
	Expect(err).NotTo(HaveOccurred())
	return choice.Image
}

var _ = Describe("Box lifecycle, isolation, prepare, copy, cancel, keep, and leftovers", func() {
	It("passes exact run flags on Docker and Podman and isolates Run env without putting values in argv", func() {
		for _, kind := range []engineKind{engineDocker, enginePodman} {
			stateDir := GinkgoT().TempDir()
			fx := newEngineFixture(kind, stateDir)
			eng := fx.engine()

			srcDir := GinkgoT().TempDir()
			root, err := os.OpenRoot(srcDir)
			Expect(err).NotTo(HaveOccurred())
			Expect(root.WriteFile("binary", []byte("elf-bytes"), 0o600)).To(Succeed())
			Expect(root.Close()).To(Succeed())
			srcPath := filepath.Join(srcDir, "binary")

			var progress bytes.Buffer
			box, err := eng.Start(context.Background(), Options{
				Image: ubuntu24Image(),
				Files: []File{
					{Path: Dir + "/devex", Source: srcPath, Mode: 0o755, Owned: false},
					{Path: Home + "/.config/devex/config.yaml", Data: []byte("apps: []\n"), Mode: 0o600, Owned: true},
				},
				Env: map[string]string{
					"DEBIAN_FRONTEND": "noninteractive",
					"CUSTOM_VAR":      "do-not-put-in-argv-value",
				},
				Progress: &progress,
			})
			Expect(err).NotTo(HaveOccurred())

			// Check exact run flags.
			var runCall recordedCall
			for _, c := range fx.calls {
				sub, _ := subcommandFromArgs(c.Args)
				if sub == "run" {
					runCall = c
					break
				}
			}
			Expect(runCall.Args).To(ContainElements(
				"run", "--rm", "-i", "--pull=never", "--platform", "linux/amd64",
				"--label", labelRun+"="+fx.runID,
				"--label", labelOwner+"="+ownerID(stateDir),
				"--label", labelScope+"="+eng.scope(),
				"--name", "devex-try-"+fx.runID,
				"--cap-drop=ALL",
				"--cap-add=CHOWN",
				"--cap-add=DAC_OVERRIDE",
				"--cap-add=FOWNER",
				"--cap-add=FSETID",
				"--cap-add=SETGID",
				"--cap-add=SETUID",
				"--cap-add=SETFCAP",
				"--cap-add=KILL",
				"--cap-add=SYS_CHROOT",
				"--cap-add=AUDIT_WRITE",
				"docker.io/library/ubuntu:24.04",
				"sh", "-c", mainProcessScript,
			))
			if kind == enginePodman {
				Expect(runCall.Args).To(ContainElements("--http-proxy=false", "--env-host=false"))
			}

			// Verify isolation runs before prepare and before cp.
			Expect(fx.stages).To(ContainElements("inspect", "probe", "prepare-pkgs", "prepare-user", "sudo-check", "pre-copy-dirs", "cp", "post-copy-chown"))
			Expect(fx.stages).To(Equal([]string{
				"launch", "inspect", "probe", "prepare-pkgs", "prepare-user", "sudo-check", "pre-copy-dirs", "cp", "post-copy-chown",
			}))

			// Verify wrapper script copied into container uses env -i with our fixed env.
			wrapper := string(fx.copiedFiles[runWrapperPath])
			Expect(wrapper).To(ContainSubstring("exec env -i"))
			Expect(wrapper).To(ContainSubstring("'CUSTOM_VAR=do-not-put-in-argv-value'"))
			Expect(wrapper).To(ContainSubstring("'HOME=/home/devex'"))
			Expect(wrapper).To(ContainSubstring("'USER=devex'"))
			Expect(wrapper).To(ContainSubstring("'LANG=C.UTF-8'"))
			Expect(fx.copiedFiles[Dir+"/devex"]).To(Equal([]byte("elf-bytes")))
			Expect(fx.copiedModes[Dir+"/devex"]).To(Equal(int64(0o755)))
			Expect(fx.copiedFiles[Home+"/.config/devex/config.yaml"]).To(Equal([]byte("apps: []\n")))
			Expect(fx.copiedModes[Home+"/.config/devex/config.yaml"]).To(Equal(int64(0o600)))

			// Verify Run executes as devex in Home via wrapper and never leaks env values into argv.
			fx.customRunOutput = "hello-from-box\n"
			fx.customRunCode = 3
			var runOut, runErr bytes.Buffer
			code, err := box.Run(context.Background(), []string{Dir + "/devex", "setup"}, &runOut, &runErr)
			Expect(err).NotTo(HaveOccurred())
			Expect(code).To(Equal(3))
			Expect(runOut.String()).To(Equal("hello-from-box\n"))

			lastCall := fx.calls[len(fx.calls)-1]
			Expect(lastCall.Args).To(ContainElements("exec", "-u", User, "-w", Home, "devex-try-"+fx.runID, runWrapperPath, Dir+"/devex", "setup"))
			Expect(strings.Join(lastCall.Args, " ")).NotTo(ContainSubstring("do-not-put-in-argv-value"))

			// Verify Close removes container, cleans temp config dir, and releases lock.
			tempDir := box.cfg.dir
			Expect(box.Close()).To(Succeed())
			_, statErr := os.Stat(tempDir)
			Expect(os.IsNotExist(statErr)).To(BeTrue())
			Expect(os.ReadDir(tryLocksDir(stateDir))).To(BeEmpty())

			if kind == enginePodman {
				rmCall := fx.calls[len(fx.calls)-1]
				Expect(rmCall.Args).To(ContainElements("rm", "-f", "-v", "-t", "0", "devex-try-"+fx.runID))
			}
		}
	})

	It("pulls only when the image is missing and reports progress with a size hint", func() {
		stateDir := GinkgoT().TempDir()
		fx := newEngineFixture(engineDocker, stateDir)
		fx.imagePresent = false

		var progress bytes.Buffer
		box, err := fx.engine().Start(context.Background(), Options{
			Image:    ubuntu24Image(),
			Progress: &progress,
		})
		Expect(err).NotTo(HaveOccurred())
		DeferCleanup(func() { _ = box.Close() })

		Expect(fx.stages).To(ContainElement("pull"))
		Expect(progress.String()).To(ContainSubstring("Downloading Ubuntu 24.04"))
		Expect(progress.String()).To(ContainSubstring("30 MB"))

		// Second start with image present must not pull.
		fx.stages = nil
		fx.runID = "abcdef0123456790"
		var progress2 bytes.Buffer
		box2, err := fx.engine().Start(context.Background(), Options{
			Image:    ubuntu24Image(),
			Progress: &progress2,
		})
		Expect(err).NotTo(HaveOccurred())
		DeferCleanup(func() { _ = box2.Close() })
		Expect(fx.stages).NotTo(ContainElement("pull"))
		Expect(progress2.String()).NotTo(ContainSubstring("Downloading"))
	})

	It("replaces a downloaded image of another architecture", func() {
		fx := newEngineFixture(enginePodman, GinkgoT().TempDir())
		fx.imageMetaJSON = strings.Replace(fx.imageMetaJSON, "amd64", "arm64", 1)
		_, err := fx.engine().Start(context.Background(), Options{Image: ubuntu24Image()})
		Expect(err).To(MatchError(ContainSubstring("is not available for linux/amd64")))
		Expect(fx.stages).To(Equal([]string{"pull"}))
	})

	It("lets sudo keep the proxy only when there is one", func() {
		for _, env := range []map[string]string{nil, {"HTTPS_PROXY": "http://proxy.corp:3128"}} {
			fx := newEngineFixture(engineDocker, GinkgoT().TempDir())
			box, err := fx.engine().Start(context.Background(), Options{Image: ubuntu24Image(), Env: env})
			Expect(err).NotTo(HaveOccurred())
			Expect(box.Close()).To(Succeed())
			var scripts strings.Builder
			for _, c := range fx.calls {
				scripts.Write(c.Stdin)
			}
			Expect(strings.Contains(scripts.String(), "env_keep")).To(Equal(env != nil))
		}
	})

	It("writes Defaults:devex !pam_acct_mgmt only for dnf distros and not for apt/zypper/pacman", func() {
		cases := []struct {
			img       Image
			wantPam   bool
			wantInPkg string
		}{
			{ubuntu24Image(), false, "80-devex-e2e-retries"},
			{fedora44Image(), true, "dnf install -y --allowerasing"},
			{func() Image {
				c, err := ImageFor(platform.DetectionResult{OS: "linux", Distribution: "centos", Version: "9", Architecture: "amd64"})
				Expect(err).NotTo(HaveOccurred())
				return c.Image
			}(), true, "dnf install -y --allowerasing"},
			{func() Image {
				c, err := ImageFor(platform.DetectionResult{OS: "linux", Distribution: "opensuse-leap", Version: "16.0", Architecture: "amd64"})
				Expect(err).NotTo(HaveOccurred())
				return c.Image
			}(), false, "downloadcontent.opensuse.org"},
			{func() Image {
				c, err := ImageFor(platform.DetectionResult{OS: "linux", Distribution: "arch", Architecture: "amd64"})
				Expect(err).NotTo(HaveOccurred())
				return c.Image
			}(), false, "pacman -Syu --noconfirm --needed"},
		}

		for _, tc := range cases {
			fx := newEngineFixture(enginePodman, GinkgoT().TempDir())
			box, err := fx.engine().Start(context.Background(), Options{Image: tc.img})
			Expect(err).NotTo(HaveOccurred())
			Expect(box.Close()).To(Succeed())

			var pkgScript, userScript string
			for _, c := range fx.calls {
				s := string(c.Stdin)
				if strings.Contains(s, "useradd") {
					userScript = s
				}
				if strings.Contains(s, tc.wantInPkg) {
					pkgScript = s
				}
			}
			Expect(pkgScript).NotTo(BeEmpty(), "expected package script for %s", tc.img.Name)
			if tc.wantPam {
				Expect(userScript).To(ContainSubstring("Defaults:devex !pam_acct_mgmt"), "%s must set !pam_acct_mgmt", tc.img.Name)
			} else {
				Expect(userScript).NotTo(ContainSubstring("pam_acct_mgmt"), "%s must not set !pam_acct_mgmt", tc.img.Name)
			}
		}
	})

	Describe("isolation verification", func() {
		DescribeTable("rejects every isolation violation, removes the container, never copies files, and never leaks values",
			func(mutate func(fx *engineFixture, item *containerInspect), wantSubstr, forbidSubstr string) {
				stateDir := GinkgoT().TempDir()
				fx := newEngineFixture(engineDocker, stateDir)

				var items []containerInspect
				Expect(json.Unmarshal([]byte(fx.inspectJSON), &items)).To(Succeed())
				mutate(fx, &items[0])
				raw, err := json.Marshal(items)
				Expect(err).NotTo(HaveOccurred())
				fx.inspectJSON = string(raw)

				_, err = fx.engine().Start(context.Background(), Options{
					Image: ubuntu24Image(),
					Files: []File{{Path: Dir + "/plan.json", Data: []byte("{}")}},
				})
				Expect(err).To(HaveOccurred())
				Expect(err.Error()).To(ContainSubstring(wantSubstr))
				if forbidSubstr != "" {
					Expect(err.Error()).NotTo(ContainSubstring(forbidSubstr))
				}
				// Must verify BEFORE prepare and BEFORE copy, and must clean up container.
				Expect(fx.stages).NotTo(ContainElement("prepare-pkgs"))
				Expect(fx.stages).NotTo(ContainElement("cp"))
				Expect(fx.stages).To(ContainElement("rm"))
				Expect(fx.copiedFiles).To(BeEmpty())
			},
			Entry("unexpected bind mount",
				func(_ *engineFixture, c *containerInspect) {
					c.Mounts = []mountInspect{{Type: "bind", Destination: "/host-home"}}
				}, "unexpected mount at /host-home", "",
			),
			Entry("unexpected volume not declared by image",
				func(_ *engineFixture, c *containerInspect) {
					c.Mounts = []mountInspect{{Type: "volume", Destination: "/extra-vol"}}
				}, "unexpected mount at /extra-vol", "",
			),
			Entry("HostConfig.Binds entry",
				func(_ *engineFixture, c *containerInspect) {
					c.HostConfig.Binds = []string{"/home/victim/.ssh:/leaked:ro"}
				}, "unexpected bind mount at /leaked", "/home/victim",
			),
			Entry("privileged container",
				func(_ *engineFixture, c *containerInspect) {
					c.HostConfig.Privileged = true
				}, "privileged mode", "",
			),
			Entry("attached device",
				func(_ *engineFixture, c *containerInspect) {
					c.HostConfig.Devices = []deviceInspect{{PathInContainer: "/dev/kvm"}}
				}, "unexpected device /dev/kvm", "",
			),
			Entry("device cgroup rules",
				func(_ *engineFixture, c *containerInspect) {
					c.HostConfig.DeviceCgroupRules = []string{"c 10:200 rwm"}
				}, "unexpected device access rules", "",
			),
			Entry("host network namespace",
				func(_ *engineFixture, c *containerInspect) {
					c.HostConfig.NetworkMode = "host"
				}, "shared network namespace", "",
			),
			Entry("host PID namespace",
				func(_ *engineFixture, c *containerInspect) {
					c.HostConfig.PidMode = "host"
				}, "shared PID namespace", "",
			),
			Entry("host IPC namespace",
				func(_ *engineFixture, c *containerInspect) {
					c.HostConfig.IpcMode = "host"
				}, "shared IPC namespace", "",
			),
			Entry("host UTS namespace",
				func(_ *engineFixture, c *containerInspect) {
					c.HostConfig.UTSMode = "host"
				}, "shared UTS namespace", "",
			),
			Entry("shared container namespace",
				func(_ *engineFixture, c *containerInspect) {
					c.HostConfig.NetworkMode = "container:other-id"
				}, "shared network namespace", "",
			),
			Entry("PublishAllPorts enabled",
				func(_ *engineFixture, c *containerInspect) {
					c.HostConfig.PublishAllPorts = true
				}, "all ports are published", "",
			),
			Entry("PortBindings set",
				func(_ *engineFixture, c *containerInspect) {
					c.HostConfig.PortBindings = map[string][]any{"8080/tcp": {map[string]string{"HostPort": "8080"}}}
				}, "published port 8080/tcp", "",
			),
			Entry("NetworkSettings active port",
				func(_ *engineFixture, c *containerInspect) {
					c.NetworkSettings.Ports = map[string][]any{"22/tcp": {map[string]string{"HostPort": "2222"}}}
				}, "published port 22/tcp", "",
			),
			Entry("unexpected CapAdd",
				func(_ *engineFixture, c *containerInspect) {
					c.HostConfig.CapAdd = append(c.HostConfig.CapAdd, "CAP_SYS_ADMIN")
				}, "unexpected capability SYS_ADMIN", "",
			),
			Entry("weakened SecurityOpt",
				func(_ *engineFixture, c *containerInspect) {
					c.HostConfig.SecurityOpt = []string{"seccomp=unconfined"}
				}, "weakened security option", "",
			),
			Entry("unexpected env in inspect (never leaks value)",
				func(_ *engineFixture, c *containerInspect) {
					c.Config.Env = append(c.Config.Env, "HTTP_PROXY=http://alice:hunter2-proxy-pw@proxy.local:8080")
				}, "unexpected environment variable HTTP_PROXY", "hunter2-proxy-pw",
			),
			Entry("unexpected env inside container probe (never leaks value)",
				func(fx *engineFixture, _ *containerInspect) {
					fx.insideProbeOut += "ENV:AWS_SESSION_CRED\n"
				}, "unexpected environment variable AWS_SESSION_CRED", "",
			),
			Entry("extra Linux capability bit in /proc/self/status",
				func(fx *engineFixture, _ *containerInspect) {
					fx.insideProbeOut = strings.Replace(fx.insideProbeOut, "CapEff:\t00000000a00400fb", "CapEff:\t00000000a02400fb", 1)
				}, "extra Linux capabilities in CapEff", "",
			),
			Entry("missing capability lines in inside probe",
				func(fx *engineFixture, _ *containerInspect) {
					fx.insideProbeOut = "ENV:PATH\n"
				}, "could not verify Linux capability mask", "",
			),
			Entry("non-empty /run/secrets",
				func(fx *engineFixture, _ *containerInspect) {
					fx.insideProbeOut += "SECRET:rhel-entitlement.pem\n"
				}, "unexpected file in /run/secrets: rhel-entitlement.pem", "",
			),
			Entry("docker socket present",
				func(fx *engineFixture, _ *containerInspect) {
					fx.insideProbeOut += "SOCK:/var/run/docker.sock\n"
				}, "container engine socket present at /var/run/docker.sock", "",
			),
			Entry("podman socket present",
				func(fx *engineFixture, _ *containerInspect) {
					fx.insideProbeOut += "SOCK:/run/podman/podman.sock\n"
				}, "container engine socket present at /run/podman/podman.sock", "",
			),
		)

		It("permits volumes and environment variables declared by the image itself", func() {
			fx := newEngineFixture(engineDocker, GinkgoT().TempDir())
			fx.imageMetaJSON = `[{"Size":50000000,"Architecture":"amd64","Config":{"Env":["PATH=/usr/bin","DISTTAG=f44container","FGC=f44"],"Volumes":{"/data":{}}}}]`
			var items []containerInspect
			Expect(json.Unmarshal([]byte(fx.inspectJSON), &items)).To(Succeed())
			items[0].Mounts = []mountInspect{{Type: "volume", Destination: "/data"}}
			items[0].Config.Env = append(items[0].Config.Env, "DISTTAG=f44container", "FGC=f44")
			raw, err := json.Marshal(items)
			Expect(err).NotTo(HaveOccurred())
			fx.inspectJSON = string(raw)
			fx.insideProbeOut += "ENV:DISTTAG\nENV:FGC\n"

			box, err := fx.engine().Start(context.Background(), Options{Image: fedora44Image()})
			Expect(err).NotTo(HaveOccurred())
			Expect(box.Close()).To(Succeed())
		})
	})

	DescribeTable("cleans up container, temp config, and lock on every failing Start stage",
		func(stage string, expectContainerRemoved bool) {
			stateDir := GinkgoT().TempDir()
			fx := newEngineFixture(engineDocker, stateDir)
			if stage == "pull" {
				fx.imagePresent = false
			}
			fx.failStage = stage

			_, err := fx.engine().Start(context.Background(), Options{
				Image: ubuntu24Image(),
				Files: []File{{Path: Dir + "/app", Data: []byte("hi")}},
				Keep:  stage == "launch-keep",
			})
			Expect(err).To(HaveOccurred())
			if expectContainerRemoved {
				Expect(fx.stages).To(ContainElement("rm"))
			} else {
				Expect(fx.stages).NotTo(ContainElement("rm"))
			}
			Expect(os.ReadDir(tryLocksDir(stateDir))).To(BeEmpty(), "lock file must be released on failure")
		},
		Entry("image pull failure", "pull", false),
		Entry("launch start failure", "launch-start", false),
		Entry("container exits before ready", "launch-no-ready", true),
		Entry("prepare packages failure", "prepare-pkgs", true),
		Entry("prepare user failure", "prepare-user", true),
		Entry("sudo check failure", "sudo-check", true),
		Entry("file copy failure", "cp", true),
		Entry("post-copy chown failure", "post-copy-chown", true),
		Entry("keep launch failure", "launch-keep", true),
	)

	Describe("cancellation and Close after cancel", func() {
		DescribeTable("stops promptly and cleans up on context cancellation during Start",
			func(stage string) {
				stateDir := GinkgoT().TempDir()
				fx := newEngineFixture(engineDocker, stateDir)
				if stage == "pull" {
					fx.imagePresent = false
				}
				fx.blockStage = stage
				fx.blockStarted = make(chan struct{})

				ctx, cancel := context.WithCancel(context.Background())
				errCh := make(chan error, 1)
				go func() {
					_, err := fx.engine().Start(ctx, Options{Image: ubuntu24Image()})
					errCh <- err
				}()

				Eventually(fx.blockStarted, 3*time.Second).Should(BeClosed())
				cancel()

				var startErr error
				Eventually(errCh, 3*time.Second).Should(Receive(&startErr))
				Expect(startErr).To(MatchError(context.Canceled))
				if stage != "pull" {
					Expect(fx.stages).To(ContainElement("rm"))
					Expect(fx.rmCallCtxErr).To(Succeed(), "cleanup rm must use a non-cancelled context")
				}
			},
			Entry("during pull", "pull"),
			Entry("while waiting for ready", "launch"),
			Entry("during prepare", "prepare-pkgs"),
		)

		It("kills an engine command that ignores the cancel", func() {
			fx := newEngineFixture(engineDocker, GinkgoT().TempDir())
			fx.failStage = "launch-stuck"
			fx.blockStarted = make(chan struct{})
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			errCh := make(chan error, 1)
			go func() {
				_, err := fx.engine().Start(ctx, Options{Image: ubuntu24Image()})
				errCh <- err
			}()
			Eventually(fx.blockStarted, 3*time.Second).Should(BeClosed())
			cancel()

			var startErr error
			Eventually(errCh, mainExitGrace+killedExitWait+3*time.Second).Should(Receive(&startErr))
			Expect(startErr).To(MatchError(context.Canceled))
			Expect(fx.lastRunProc.killed).To(BeTrue())
			Expect(fx.stages).To(ContainElement("rm"))
		})

		It("cancels Run promptly and still removes the container in Close with a fresh context", func() {
			stateDir := GinkgoT().TempDir()
			fx := newEngineFixture(engineDocker, stateDir)
			box, err := fx.engine().Start(context.Background(), Options{Image: ubuntu24Image()})
			Expect(err).NotTo(HaveOccurred())

			fx.mu.Lock()
			fx.blockStage = "run-cmd"
			fx.blockStarted = make(chan struct{})
			fx.mu.Unlock()

			runCtx, cancel := context.WithCancel(context.Background())
			errCh := make(chan error, 1)
			go func() {
				_, runErr := box.Run(runCtx, []string{"sleep", "60"}, nil, nil)
				errCh <- runErr
			}()

			Eventually(fx.blockStarted, 3*time.Second).Should(BeClosed())
			cancel()

			var runErr error
			Eventually(errCh, 3*time.Second).Should(Receive(&runErr))
			Expect(runErr).To(MatchError(context.Canceled))

			Expect(box.Close()).To(Succeed())
			Expect(fx.rmCallCtxErr).To(Succeed())
		})
	})

	It("handles Read limits, missing files, Close when already gone, and Close failure guidance", func() {
		fx := newEngineFixture(engineDocker, GinkgoT().TempDir())
		box, err := fx.engine().Start(context.Background(), Options{Image: ubuntu24Image()})
		Expect(err).NotTo(HaveOccurred())

		fx.customReadData = []byte("0123456789")
		got, err := box.Read(context.Background(), OutDir+"/result.json", 4)
		Expect(err).NotTo(HaveOccurred())
		Expect(string(got)).To(Equal("0123"))

		fx.customReadErr = "head: cannot open '/opt/devex-try/out/missing': No such file or directory\n"
		_, err = box.Read(context.Background(), OutDir+"/missing", 1024)
		Expect(err).To(MatchError(os.ErrNotExist))

		fx.rmAlreadyGone = true
		Expect(box.Close()).To(Succeed())
		// Idempotent second close.
		Expect(box.Close()).To(Succeed())

		// Close failure names the exact command to remove the container.
		fx2 := newEngineFixture(enginePodman, GinkgoT().TempDir())
		box2, err := fx2.engine().Start(context.Background(), Options{Image: ubuntu24Image()})
		Expect(err).NotTo(HaveOccurred())
		fx2.rmFail = true
		closeErr := box2.Close()
		Expect(closeErr).To(HaveOccurred())
		Expect(closeErr.Error()).To(ContainSubstring("podman rm -f -v -t 0 devex-try-" + fx2.runID))
	})

	It("keeps the container when Options.Keep is set and provides KeptHelp", func() {
		stateDir := GinkgoT().TempDir()
		fx := newEngineFixture(engineDocker, stateDir)
		box, err := fx.engine().Start(context.Background(), Options{
			Image: ubuntu24Image(),
			Keep:  true,
		})
		Expect(err).NotTo(HaveOccurred())

		var runCall recordedCall
		for _, c := range fx.calls {
			sub, _ := subcommandFromArgs(c.Args)
			if sub == "run" {
				runCall = c
				break
			}
		}
		Expect(runCall.Args).To(ContainElement("-d"))
		Expect(runCall.Args).NotTo(ContainElement("--rm"))
		Expect(runCall.Args).To(ContainElements("--label", labelKeep+"=true"))

		help := box.KeptHelp()
		Expect(help).To(ContainSubstring("docker exec -it -u devex -w /home/devex devex-try-" + fx.runID))
		Expect(help).To(ContainSubstring("docker rm -f -v devex-try-" + fx.runID))

		Expect(box.Close()).To(Succeed())
		Expect(fx.stages).NotTo(ContainElement("rm"))

		// Even with Keep=true, a Start failure after launch removes the container.
		fxFail := newEngineFixture(engineDocker, GinkgoT().TempDir())
		fxFail.failStage = "prepare-pkgs"
		_, err = fxFail.engine().Start(context.Background(), Options{
			Image: ubuntu24Image(),
			Keep:  true,
		})
		Expect(err).To(HaveOccurred())
		Expect(fxFail.stages).To(ContainElement("rm"))
	})

	It("removes only own-owner, not-kept, inactive leftovers and cleans stale lock files without prune", func() {
		stateDir := GinkgoT().TempDir()
		owner := ownerID(stateDir)
		lockDir := tryLocksDir(stateDir)
		Expect(os.MkdirAll(lockDir, 0o700)).To(Succeed())
		fx := newEngineFixture(enginePodman, stateDir)
		scope := fx.engine().scope()

		// Active run holds its lock.
		releaseActive, err := filelock.Try(filepath.Join(lockDir, lockName("active01", scope)))
		Expect(err).NotTo(HaveOccurred())
		DeferCleanup(releaseActive)

		// Stale lock file has no holder and no container.
		staleLock := filepath.Join(lockDir, lockName("stale99", scope))
		Expect(os.WriteFile(staleLock, nil, 0o600)).To(Succeed())

		// Inactive container also has a leftover unlocked lock file.
		inactiveLock := filepath.Join(lockDir, lockName("dead01", scope))
		Expect(os.WriteFile(inactiveLock, nil, 0o600)).To(Succeed())

		// A killed run of another engine, whose container is out of sight here.
		otherEngine := filepath.Join(lockDir, lockName("dead02", newEngineFixture(engineDocker, stateDir).engine().scope()))
		Expect(os.WriteFile(otherEngine, nil, 0o600)).To(Succeed())

		fx.containers = []containerInspect{
			{ID: "ctr-inactive", Config: struct {
				Env    []string          `json:"Env"`
				Labels map[string]string `json:"Labels"`
			}{Labels: map[string]string{labelRun: "dead01", labelScope: scope, labelOwner: owner}}},
			{ID: "ctr-active", Config: struct {
				Env    []string          `json:"Env"`
				Labels map[string]string `json:"Labels"`
			}{Labels: map[string]string{labelRun: "active01", labelScope: scope, labelOwner: owner}}},
			{ID: "ctr-kept", Config: struct {
				Env    []string          `json:"Env"`
				Labels map[string]string `json:"Labels"`
			}{Labels: map[string]string{labelRun: "kept01", labelScope: scope, labelOwner: owner, labelKeep: "true"}}},
			{ID: "ctr-other-owner", Config: struct {
				Env    []string          `json:"Env"`
				Labels map[string]string `json:"Labels"`
			}{Labels: map[string]string{labelRun: "other01", labelScope: scope, labelOwner: "someoneelse"}}},
		}

		removed, err := fx.engine().RemoveLeftovers(context.Background())
		Expect(err).NotTo(HaveOccurred())
		Expect(removed).To(Equal(1))
		Expect(fx.removedIDs).To(Equal([]string{"ctr-inactive"}))

		// Verify no prune command was ever issued.
		for _, c := range fx.calls {
			Expect(c.Args).NotTo(ContainElement("prune"))
		}

		// Stale and inactive lock files are removed; active lock remains.
		_, err = os.Stat(staleLock)
		Expect(os.IsNotExist(err)).To(BeTrue())
		_, err = os.Stat(inactiveLock)
		Expect(os.IsNotExist(err)).To(BeTrue())
		Expect(filepath.Join(lockDir, lockName("active01", scope))).To(BeAnExistingFile())
		Expect(otherEngine).To(BeAnExistingFile())
	})

	It("reports a container that could not be removed because the engine is gone", func() {
		const engineGone = "failed to connect to the docker API at unix:///var/run/docker.sock: dial unix /var/run/docker.sock: connect: no such file or directory\n"
		fx := newEngineFixture(engineDocker, GinkgoT().TempDir())
		box, err := fx.engine().Start(context.Background(), Options{Image: ubuntu24Image()})
		Expect(err).NotTo(HaveOccurred())
		fx.rmFail, fx.rmErrText = true, engineGone
		Expect(box.Close()).To(MatchError(ContainSubstring("docker rm -f -v devex-try-" + fx.runID)))

		failed := newEngineFixture(engineDocker, GinkgoT().TempDir())
		failed.failStage = "prepare-user"
		failed.rmFail, failed.rmErrText = true, engineGone
		_, err = failed.engine().Start(context.Background(), Options{Image: ubuntu24Image()})
		Expect(err).To(MatchError(And(
			ContainSubstring("useradd failed"),
			ContainSubstring("docker rm -f -v devex-try-"+failed.runID),
		)))
	})

	It("does not blame the engine for a command that failed in the container", func() {
		fx := newEngineFixture(engineDocker, GinkgoT().TempDir())
		fx.failStage = "prepare-pkgs"
		fx.failErrText = "E: Could not connect to archive.ubuntu.com: connection refused\n"
		_, err := fx.engine().Start(context.Background(), Options{Image: ubuntu24Image()})
		Expect(err).To(MatchError(And(
			ContainSubstring("archive.ubuntu.com"),
			Not(ContainSubstring("is it running")),
		)))
	})

	It("rejects a source that is not a regular file before it starts a container", func() {
		fx := newEngineFixture(engineDocker, GinkgoT().TempDir())
		_, err := fx.engine().Start(context.Background(), Options{
			Image: ubuntu24Image(),
			Files: []File{{Path: Dir + "/app", Source: GinkgoT().TempDir()}},
		})
		Expect(err).To(MatchError(ContainSubstring("not a regular file")))
		Expect(fx.calls).To(BeEmpty())
	})

	It("finds a killed kept container again after it could not be removed", func() {
		stateDir := GinkgoT().TempDir()
		Expect(os.MkdirAll(tryLocksDir(stateDir), 0o700)).To(Succeed())
		fx := newEngineFixture(engineDocker, stateDir)
		scope := fx.engine().scope()
		Expect(os.WriteFile(filepath.Join(tryLocksDir(stateDir), lockName("killed01", scope)), nil, 0o600)).To(Succeed())
		ctr := containerInspect{ID: "ctr-killed"}
		ctr.Config.Labels = map[string]string{labelRun: "killed01", labelScope: scope, labelOwner: ownerID(stateDir), labelKeep: "true"}
		fx.containers = []containerInspect{ctr}

		fx.rmFail = true
		removed, err := fx.engine().RemoveLeftovers(context.Background())
		Expect(err).To(HaveOccurred())
		Expect(removed).To(BeZero())

		fx.rmFail = false
		Expect(fx.engine().RemoveLeftovers(context.Background())).To(Equal(1))
		Expect(os.ReadDir(tryLocksDir(stateDir))).To(BeEmpty())
	})

	It("looks for dead runs before it lists the containers", func() {
		stateDir := GinkgoT().TempDir()
		fx := newEngineFixture(engineDocker, stateDir)
		lock := filepath.Join(tryLocksDir(stateDir), lockName("late01", fx.engine().scope()))
		Expect(os.MkdirAll(tryLocksDir(stateDir), 0o700)).To(Succeed())
		// Another run starts a container and dies after this one listed them.
		fx.afterPs = func() { Expect(os.WriteFile(lock, nil, 0o600)).To(Succeed()) }
		Expect(fx.engine().RemoveLeftovers(context.Background())).To(BeZero())
		Expect(lock).To(BeAnExistingFile())
	})

	It("skips a leftover that vanished and removes a kept one whose run was killed", func() {
		stateDir := GinkgoT().TempDir()
		lockDir := tryLocksDir(stateDir)
		Expect(os.MkdirAll(lockDir, 0o700)).To(Succeed())
		fx := newEngineFixture(engineDocker, stateDir)
		scope := fx.engine().scope()
		Expect(os.WriteFile(filepath.Join(lockDir, lockName("killed01", scope)), nil, 0o600)).To(Succeed())
		for id, runID := range map[string]string{"ctr-vanished": "gone01", "ctr-killed": "killed01", "ctr-kept": "kept01"} {
			ctr := containerInspect{ID: id}
			ctr.Config.Labels = map[string]string{labelRun: runID, labelScope: scope, labelOwner: ownerID(stateDir), labelKeep: "true"}
			fx.containers = append(fx.containers, ctr)
		}
		fx.vanishedID = "ctr-vanished"

		removed, err := fx.engine().RemoveLeftovers(context.Background())
		Expect(err).NotTo(HaveOccurred())
		Expect(removed).To(Equal(1))
		Expect(fx.removedIDs).To(Equal([]string{"ctr-killed"}))
	})

	It("kills a real process that ignores the stop signal", func() {
		shPath, err := execRunner{}.LookPath("sh")
		if err != nil {
			Skip("POSIX sh not available")
		}
		proc, err := execRunner{}.Start(commandSpec{
			Name: shPath,
			Args: []string{"-c", "trap '' TERM; echo ready; while :; do sleep 1; done"},
		})
		Expect(err).NotTo(HaveOccurred())
		buf := make([]byte, 64)
		_, err = proc.Stdout().Read(buf)
		Expect(err).NotTo(HaveOccurred())

		Expect(proc.Kill()).To(Succeed())
		done := make(chan error, 1)
		go func() { done <- proc.Wait() }()
		Eventually(done, 5*time.Second).Should(Receive(HaveOccurred()))
	})

	It("starts a real long-lived process with execRunner.Start and stops it when stdin closes", func() {
		shPath, err := execRunner{}.LookPath("sh")
		if err != nil {
			Skip("POSIX sh not available")
		}
		proc, err := execRunner{}.Start(commandSpec{
			Name: shPath,
			Args: []string{"-c", mainProcessScript},
		})
		Expect(err).NotTo(HaveOccurred())

		buf := make([]byte, 64)
		n, readErr := proc.Stdout().Read(buf)
		Expect(readErr).NotTo(HaveOccurred())
		Expect(strings.TrimSpace(string(buf[:n]))).To(Equal("ready"))

		Expect(proc.Stdin().Close()).To(Succeed())
		Expect(proc.Wait()).To(Succeed())
	})
})
