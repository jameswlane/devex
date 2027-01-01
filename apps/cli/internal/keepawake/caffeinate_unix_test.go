//go:build unix

package keepawake

import (
	"bufio"
	"bytes"
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"github.com/spf13/viper"

	"github.com/jameswlane/devex/apps/cli/internal/log"
)

// recorderScript writes its process ID and arguments to a file next to it and,
// like caffeinate -w, runs until the process in its last argument is gone.
const recorderScript = `#!/bin/sh
echo "$$ $*" >> "$0.calls"
while kill -0 "$4" 2>/dev/null; do sleep 0.05; done
`

// useProgram runs path with the arguments that caffeinate gets.
func useProgram(path string) (restore func()) {
	original := caffeinateCommand
	caffeinateCommand = func(ctx context.Context, pid string) *exec.Cmd {
		cmd := original(ctx, pid)
		cmd.Path = path
		return cmd
	}
	return func() { caffeinateCommand = original }
}

func init() {
	installHelper = func() {
		useProgram(os.Getenv(helperEnv))
		hold = caffeinate
		viper.Set(Setting, true)
		ctx, _ := NewRun(context.Background())
		Start(ctx)
		fmt.Println("installing")
		time.Sleep(time.Minute)
	}
}

// safeBuffer is a log that the specs read while caffeinate's watcher writes it.
type safeBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *safeBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *safeBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

func writeScript(content string) string {
	GinkgoHelper()
	path := filepath.Join(GinkgoT().TempDir(), "caffeinate")
	Expect(os.WriteFile(path, []byte(content), 0o700)).To(Succeed())
	return path
}

// recordedCalls returns the process ID and arguments of each recorder that ran.
func recordedCalls(path string) (pids []int, args []string) {
	data, _ := os.ReadFile(path + ".calls")
	for line := range strings.Lines(string(data)) {
		pid, arguments, _ := strings.Cut(strings.TrimSpace(line), " ")
		number, err := strconv.Atoi(pid)
		Expect(err).NotTo(HaveOccurred())
		pids, args = append(pids, number), append(args, arguments)
	}
	return pids, args
}

func running(pid int) bool { return syscall.Kill(pid, 0) == nil }

var _ = Describe("caffeinate", func() {
	var logged *safeBuffer
	use := func(path string) {
		DeferCleanup(RecordForTesting(func(string) {}))
		DeferCleanup(useProgram(path))
		hold = caffeinate
	}
	BeforeEach(func() {
		logged = &safeBuffer{}
		log.InitDefaultLogger(logged)
		DeferCleanup(log.InitTestLogger)
	})

	started := func(path string) int {
		GinkgoHelper()
		Eventually(func() []int { pids, _ := recordedCalls(path); return pids }, 10*time.Second).Should(HaveLen(1))
		pids, args := recordedCalls(path)
		Expect(args).To(Equal([]string{fmt.Sprintf("-i -s -w %d", os.Getpid())}))
		Expect(running(pids[0])).To(BeTrue())
		return pids[0]
	}

	It("is tied to this process and gone once the run is released", func() {
		path := writeScript(recorderScript)
		use(path)
		ctx, release := NewRun(context.Background())
		Start(ctx)
		pid := started(path)
		release()
		Expect(running(pid)).To(BeFalse())
		Expect(logged.String()).NotTo(ContainSubstring("caffeinate"))
	})

	It("outlives Ctrl-C until the canceled install has cleaned up", func() {
		path := writeScript(recorderScript)
		use(path)
		ctx, cancel := context.WithCancel(context.Background())
		ctx, release := NewRun(ctx)
		Start(ctx)
		pid := started(path)
		// The terminal sends the signal to DevEx's process group only.
		group, err := syscall.Getpgid(pid)
		Expect(err).NotTo(HaveOccurred())
		Expect(group).To(Equal(pid))
		cancel()
		Consistently(func() bool { return running(pid) }, 200*time.Millisecond).Should(BeTrue())
		release()
		Expect(running(pid)).To(BeFalse())
	})

	It("only logs that it is missing", func() {
		use(filepath.Join(GinkgoT().TempDir(), "missing"))
		ctx, release := NewRun(context.Background())
		Start(ctx)
		release()
		Expect(logged.String()).To(And(ContainSubstring("Could not keep the Mac awake"), ContainSubstring("no such file")))
	})

	It("only logs that it failed", func() {
		use(writeScript("#!/bin/sh\nexit 64\n"))
		ctx, release := NewRun(context.Background())
		Start(ctx)
		Eventually(logged.String, 10*time.Second).Should(And(ContainSubstring("caffeinate stopped early"), ContainSubstring("exit status 64")))
		release()
	})

	// killInstall starts an install process that uses the caffeinate at path,
	// checks it with found, and kills it without a chance to clean up.
	killInstall := func(path string, found func(install int)) {
		GinkgoHelper()
		cmd := exec.Command(os.Args[0])
		cmd.Env = append(os.Environ(), helperEnv+"="+path)
		out, err := cmd.StdoutPipe()
		Expect(err).NotTo(HaveOccurred())
		Expect(cmd.Start()).To(Succeed())
		DeferCleanup(func() { _ = cmd.Process.Kill() })
		line, err := bufio.NewReader(out).ReadString('\n')
		Expect(err).NotTo(HaveOccurred())
		Expect(line).To(Equal("installing\n"))
		found(cmd.Process.Pid)
		Expect(cmd.Process.Kill()).To(Succeed())
		_ = cmd.Wait()
	}

	It("is gone after DevEx is killed", func() {
		path := writeScript(recorderScript)
		var pid int
		killInstall(path, func(install int) {
			Eventually(func() []int { pids, _ := recordedCalls(path); return pids }, 10*time.Second).Should(HaveLen(1))
			pids, args := recordedCalls(path)
			Expect(args).To(Equal([]string{fmt.Sprintf("-i -s -w %d", install)}))
			pid = pids[0]
		})
		Eventually(func() bool { return running(pid) }, 10*time.Second).Should(BeFalse())
	})

	It("holds the real macOS assertions until DevEx is killed", func() {
		if runtime.GOOS != "darwin" {
			Skip("only for macOS")
		}
		// pmset lists the process that caffeinate waits for with each assertion.
		assertions := func() string {
			out, err := exec.Command("/usr/bin/pmset", "-g", "assertions").CombinedOutput()
			Expect(err).NotTo(HaveOccurred(), string(out))
			return string(out)
		}
		processes := func(install int) []string {
			out, err := exec.Command("/bin/ps", "-axo", "pid=,args=").Output()
			Expect(err).NotTo(HaveOccurred())
			var pids []string
			for line := range strings.Lines(string(out)) {
				if pid, args, _ := strings.Cut(strings.TrimSpace(line), " "); args == fmt.Sprintf("/usr/bin/caffeinate -i -s -w %d", install) {
					pids = append(pids, pid)
				}
			}
			return pids
		}
		var install int
		var holder string
		killInstall("/usr/bin/caffeinate", func(pid int) {
			install = pid
			Eventually(func() []string { return processes(install) }, 10*time.Second).Should(HaveLen(1))
			holder = fmt.Sprintf("pid %s(caffeinate)", processes(install)[0])
			Eventually(assertions, 10*time.Second).Should(MatchRegexp(regexpFor(holder, "PreventUserIdleSystemSleep")))
		})
		Eventually(func() []string { return processes(install) }, 10*time.Second).Should(BeEmpty())
		Eventually(assertions, 10*time.Second).ShouldNot(ContainSubstring(holder))
	})
})

// regexpFor matches the pmset line on which holder has the assertion.
func regexpFor(holder, assertion string) string {
	return strings.NewReplacer("(", `\(`, ")", `\)`).Replace(holder) + `.*` + assertion
}
