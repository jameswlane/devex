//go:build e2e

package e2etry_test

import (
	"bufio"
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

func ownerLabelForHome(fakeHome string) string {
	stateDir := filepath.Join(fakeHome, ".local", "state", "devex")
	sum := sha256.Sum256([]byte(fmt.Sprintf("uid=%d\x00state=%s", os.Getuid(), filepath.Clean(stateDir))))
	return hex.EncodeToString(sum[:8])
}

func listContainersByOwner(engine, owner string) []string {
	GinkgoHelper()
	cmd := exec.Command(engine, "ps", "-a", "-q", "--filter", "label=dev.devex.try.owner="+owner)
	out, err := cmd.CombinedOutput()
	Expect(err).NotTo(HaveOccurred(), "%s ps failed: %s", engine, string(out))
	var ids []string
	for _, line := range strings.Split(strings.TrimSpace(string(out)), "\n") {
		if id := strings.TrimSpace(line); id != "" {
			ids = append(ids, id)
		}
	}
	return ids
}

func forceRemoveContainers(engine string, ids []string) {
	for _, id := range ids {
		args := []string{"rm", "-f", "-v", id}
		if engine == "podman" {
			args = []string{"rm", "-f", "-v", "-t", "0", id}
		}
		_ = exec.Command(engine, args...).Run()
	}
}

func imageAvailable(engine, ref string) bool {
	return exec.Command(engine, "image", "inspect", ref).Run() == nil
}

var _ = Describe("Real-engine trybox isolation and cleanup", Label("engine"), func() {
	var engines []string

	BeforeEach(func() {
		engines = availableEngines()
		if len(engines) == 0 {
			Skip("no local Docker or Podman engine available on this host")
		}
	})

	It("isolates host keys, proxy passwords, hostile configs, and mounts on every available engine", func() {
		exe, err := os.Executable()
		Expect(err).NotTo(HaveOccurred())

		for _, engine := range engines {
			By("running full isolation and lifecycle check on " + engine)
			fakeHome := GinkgoT().TempDir()
			canary := "trycanary-" + randomHex(6)
			owner := ownerLabelForHome(fakeHome)

			root, openErr := os.OpenRoot(fakeHome)
			Expect(openErr).NotTo(HaveOccurred())
			Expect(root.WriteFile("host-file.txt", []byte("root-file-content"), 0o600)).To(Succeed())
			Expect(root.Close()).To(Succeed())

			env := append(engineIsolatedEnv(engine, fakeHome, canary, true),
				helperModeEnv+"=isolation",
				"DEVEX_TRY_HOST_FILE="+filepath.Join(fakeHome, "host-file.txt"),
			)

			cmd := exec.Command(exe)
			cmd.Env = env
			var stdout, stderr bytes.Buffer
			cmd.Stdout = &stdout
			cmd.Stderr = &stderr
			DeferCleanup(func(eng, own string) func() {
				return func() {
					forceRemoveContainers(eng, listContainersByOwner(eng, own))
				}
			}(engine, owner))

			err = cmd.Run()
			Expect(err).NotTo(HaveOccurred(), "%s isolation helper failed\nstdout:\n%s\nstderr:\n%s", engine, stdout.String(), stderr.String())
			Expect(stdout.String()).To(ContainSubstring("HELPER_DONE"))
			Expect(listContainersByOwner(engine, owner)).To(BeEmpty(), "%s left containers behind after Close", engine)
		}
	})

	It("prepares Fedora 44 with working passwordless sudo on every available engine", func() {
		exe, err := os.Executable()
		Expect(err).NotTo(HaveOccurred())

		for _, engine := range engines {
			if !imageAvailable(engine, "docker.io/library/fedora:44") {
				By(engine + ": skipping fedora:44 (image not pre-pulled)")
				continue
			}
			By("running fedora:44 sudo check on " + engine)
			fakeHome := GinkgoT().TempDir()
			owner := ownerLabelForHome(fakeHome)

			env := append(engineIsolatedEnv(engine, fakeHome, "fed-"+randomHex(4), false),
				helperModeEnv+"=fedora-sudo",
			)
			cmd := exec.Command(exe)
			cmd.Env = env
			var stdout, stderr bytes.Buffer
			cmd.Stdout = &stdout
			cmd.Stderr = &stderr
			DeferCleanup(func(eng, own string) func() {
				return func() {
					forceRemoveContainers(eng, listContainersByOwner(eng, own))
				}
			}(engine, owner))

			err = cmd.Run()
			Expect(err).NotTo(HaveOccurred(), "%s fedora:44 helper failed\nstdout:\n%s\nstderr:\n%s", engine, stdout.String(), stderr.String())
			Expect(stdout.String()).To(ContainSubstring("FEDORA_SUDO_OK"))
			Expect(listContainersByOwner(engine, owner)).To(BeEmpty())
		}
	})

	It("keeps containers with Options.Keep and protects them from RemoveLeftovers", func() {
		exe, err := os.Executable()
		Expect(err).NotTo(HaveOccurred())

		for _, engine := range engines {
			By("running Keep lifecycle on " + engine)
			fakeHome := GinkgoT().TempDir()
			owner := ownerLabelForHome(fakeHome)

			env := append(engineIsolatedEnv(engine, fakeHome, "keep-"+randomHex(4), false),
				helperModeEnv+"=keep",
			)
			cmd := exec.Command(exe)
			cmd.Env = env
			var stdout, stderr bytes.Buffer
			cmd.Stdout = &stdout
			cmd.Stderr = &stderr
			DeferCleanup(func(eng, own string) func() {
				return func() {
					forceRemoveContainers(eng, listContainersByOwner(eng, own))
				}
			}(engine, owner))

			err = cmd.Run()
			Expect(err).NotTo(HaveOccurred(), "%s keep helper failed\nstdout:\n%s\nstderr:\n%s", engine, stdout.String(), stderr.String())
			Expect(stdout.String()).To(ContainSubstring("Container devex-try-"))

			kept := listContainersByOwner(engine, owner)
			Expect(kept).To(HaveLen(1), "%s kept container must stay after Close and RemoveLeftovers", engine)
			forceRemoveContainers(engine, kept)
			Expect(listContainersByOwner(engine, owner)).To(BeEmpty())
		}
	})

	Describe("leaves no labelled container behind after SIGKILL or SIGINT", func() {
		type killCase struct {
			stage     string
			signal    syscall.Signal
			marker    string
			pullImage string
		}

		DescribeTable("interrupting helper across stages",
			func(kc killCase) {
				exe, err := os.Executable()
				Expect(err).NotTo(HaveOccurred())

				for _, engine := range engines {
					By(fmt.Sprintf("%s: %s during %s", engine, kc.signal, kc.stage))
					if kc.stage == "pull" {
						// Ensure the tiny test image is absent so pull actually executes.
						_ = exec.Command(engine, "rmi", "-f", kc.pullImage).Run()
						DeferCleanup(func(eng, img string) func() {
							return func() {
								_ = exec.Command(eng, "rmi", "-f", img).Run()
							}
						}(engine, kc.pullImage))
					}

					fakeHome := GinkgoT().TempDir()
					owner := ownerLabelForHome(fakeHome)
					DeferCleanup(func(eng, own string) func() {
						return func() {
							forceRemoveContainers(eng, listContainersByOwner(eng, own))
						}
					}(engine, owner))

					env := append(engineIsolatedEnv(engine, fakeHome, "kill-"+randomHex(4), false),
						helperModeEnv+"=kill-stage",
						"DEVEX_TRY_KILL_STAGE="+kc.stage,
						"DEVEX_TRY_PULL_IMAGE="+kc.pullImage,
					)
					cmd := exec.Command(exe)
					cmd.Env = env
					stdoutPipe, pipeErr := cmd.StdoutPipe()
					Expect(pipeErr).NotTo(HaveOccurred())
					var stderr bytes.Buffer
					cmd.Stderr = &stderr

					Expect(cmd.Start()).To(Succeed())

					markerSeen := make(chan bool, 1)
					go func() {
						scanner := bufio.NewScanner(stdoutPipe)
						seen := false
						for scanner.Scan() {
							if !seen && strings.Contains(scanner.Text(), kc.marker) {
								seen = true
								markerSeen <- true
							}
						}
						if !seen {
							markerSeen <- false
						}
						_, _ = io.Copy(io.Discard, stdoutPipe)
					}()

					var reached bool
					Eventually(markerSeen, 90*time.Second).Should(Receive(&reached), "%s helper timed out waiting for %q\nstderr:\n%s", engine, kc.marker, stderr.String())
					Expect(reached).To(BeTrue(), "%s helper exited before reaching %q\nstderr:\n%s", engine, kc.marker, stderr.String())
					if kc.stage == "prepare" {
						// Let apt-get start inside the container before killing.
						time.Sleep(500 * time.Millisecond)
					}

					Expect(cmd.Process.Signal(kc.signal)).To(Succeed())
					done := make(chan error, 1)
					go func() { done <- cmd.Wait() }()
					Eventually(done, 15*time.Second).Should(Receive(), "%s helper did not exit after %s during %s", engine, kc.signal, kc.stage)

					// The signal ended the stage, and the stage didn't end before it.
					status, ok := cmd.ProcessState.Sys().(syscall.WaitStatus)
					Expect(ok).To(BeTrue())
					if kc.signal == syscall.SIGKILL {
						Expect(status.Signaled()).To(BeTrue(), "%s ended before %s\nstderr:\n%s", kc.stage, kc.signal, stderr.String())
					} else {
						Expect(status.ExitStatus()).To(Equal(130), "%s with %s\nstderr:\n%s", kc.stage, kc.signal, stderr.String())
					}

					// Container must disappear promptly on both SIGKILL (stdin pipe EOF + --rm)
					// and SIGINT (clean Close).
					Eventually(func() []string {
						return listContainersByOwner(engine, owner)
					}, 10*time.Second, 250*time.Millisecond).Should(BeEmpty(), "%s left labelled container after %s during %s\nstderr:\n%s", engine, kc.signal, kc.stage, stderr.String())
				}
			},
			Entry("SIGKILL during pull", killCase{stage: "pull", signal: syscall.SIGKILL, marker: "Downloading ", pullImage: "docker.io/library/busybox:musl"}),
			Entry("SIGINT during pull", killCase{stage: "pull", signal: syscall.SIGINT, marker: "Downloading ", pullImage: "docker.io/library/busybox:uclibc"}),
			Entry("SIGKILL during prepare", killCase{stage: "prepare", signal: syscall.SIGKILL, marker: "Preparing "}),
			Entry("SIGINT during prepare", killCase{stage: "prepare", signal: syscall.SIGINT, marker: "Preparing "}),
			Entry("SIGKILL during copy", killCase{stage: "copy", signal: syscall.SIGKILL, marker: "Copying files"}),
			Entry("SIGINT during copy", killCase{stage: "copy", signal: syscall.SIGINT, marker: "Copying files"}),
			Entry("SIGKILL during run", killCase{stage: "run", signal: syscall.SIGKILL, marker: "STAGE_RUN_READY"}),
			Entry("SIGINT during run", killCase{stage: "run", signal: syscall.SIGINT, marker: "STAGE_RUN_READY"}),
			Entry("SIGKILL during close", killCase{stage: "close", signal: syscall.SIGKILL, marker: "STAGE_CLOSE_READY"}),
			Entry("SIGINT during close", killCase{stage: "close", signal: syscall.SIGINT, marker: "STAGE_CLOSE_READY"}),
		)
	})
})
