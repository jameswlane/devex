package skillpacks_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/jameswlane/devex/apps/cli/internal/skillpacks"
	"github.com/jameswlane/devex/apps/cli/internal/testhelper"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

const skillCommandEnv = "DEVEX_TEST_SKILL_COMMAND"

// skillCommand is a skill pack command that a spec runs in a second process.
type skillCommand struct {
	Op, Skill, Repo, SHA string
	Scope, ProjectDir    string
	// Pause is a path prefix. When set, the command writes Pause.loaded once it
	// has loaded the lock file and goes on when Pause.go exists.
	Pause string
}

func (c skillCommand) run() error {
	var once sync.Once
	pause := func() {
		if c.Pause == "" {
			return
		}
		once.Do(func() {
			_ = os.WriteFile(c.Pause+".loaded", nil, 0o600)
			for giveUp := time.Now().Add(time.Minute); time.Now().Before(giveUp); time.Sleep(10 * time.Millisecond) {
				if _, err := os.Stat(c.Pause + ".go"); err == nil {
					return
				}
			}
		})
	}
	reqs := allPresentReqs()
	mgr := fixtureManager(c.Repo, c.SHA, reqs)
	var err error
	switch c.Op {
	case "add":
		// Requirements are checked after the lock file is loaded.
		mgr.Requirements.RunCheck = func(context.Context, string, ...string) error { pause(); return nil }
		_, err = mgr.Add(context.Background(), skillpacks.AddOptions{PackSpec: "tstack", Skills: []string{c.Skill}, Agent: "claude", Scope: c.Scope, ProjectDir: c.ProjectDir})
	case "update":
		mgr.Fetcher = hookedFetcher{mgr.Fetcher, pause}
		_, err = mgr.Update(context.Background(), skillpacks.UpdateOptions{Scope: c.Scope, ProjectDir: c.ProjectDir})
	case "remove":
		_, err = mgr.Remove(hookedContext{context.Background(), pause}, skillpacks.RemoveOptions{Pack: "tstack", Skills: []string{c.Skill}, Agent: "claude", Scope: c.Scope, ProjectDir: c.ProjectDir})
	}
	return err
}

// Specs start this test binary again as the second process.
func init() {
	raw := os.Getenv(skillCommandEnv)
	if raw == "" {
		return
	}
	RegisterFailHandler(func(message string, _ ...int) { panic(message) })
	var command skillCommand
	err := json.Unmarshal([]byte(raw), &command)
	if err == nil {
		err = command.run()
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(3)
	}
	os.Exit(0)
}

// hookedContext calls hook whenever a command asks whether it was cancelled,
// which both replacing and removing do just before they move a skill.
type hookedContext struct {
	context.Context
	hook func()
}

func (c hookedContext) Err() error {
	c.hook()
	return c.Context.Err()
}

type hookedFetcher struct {
	skillpacks.Fetcher
	hook func()
}

func (f hookedFetcher) Fetch(ctx context.Context, source, sha string) (string, func(), error) {
	f.hook()
	return f.Fetcher.Fetch(ctx, source, sha)
}

type process struct {
	cmd    *exec.Cmd
	stderr strings.Builder
	done   chan struct{}
	err    error
}

func startSkillCommand(command skillCommand) *process {
	GinkgoHelper()
	raw, err := json.Marshal(command)
	Expect(err).NotTo(HaveOccurred())
	p := &process{cmd: exec.CommandContext(context.Background(), os.Args[0]), done: make(chan struct{})}
	p.cmd.Env = append(os.Environ(), skillCommandEnv+"="+string(raw))
	p.cmd.Stderr = &p.stderr
	Expect(p.cmd.Start()).To(Succeed())
	go func() { p.err = p.cmd.Wait(); close(p.done) }()
	DeferCleanup(func() { _ = p.cmd.Process.Kill(); <-p.done })
	return p
}

func (p *process) expectSuccess() {
	GinkgoHelper()
	Eventually(p.done, 90*time.Second).Should(BeClosed())
	Expect(p.err).NotTo(HaveOccurred(), p.stderr.String())
}

var _ = Describe("Skill pack commands and other writers", func() {
	var home, repoDir, sha1 string

	BeforeEach(func() {
		home = GinkgoT().TempDir()
		testhelper.SetProfileEnv(GinkgoT(), home)
		GinkgoT().Setenv("KIMI_CODE_HOME", "")
		GinkgoT().Setenv("DEVEX_STATE_DIR", filepath.Join(home, "state"))
		repoDir, sha1 = buildTstackFixtureRepo()
	})

	skillPath := func(elem ...string) string {
		return filepath.Join(append([]string{home, ".claude", "skills"}, elem...)...)
	}
	add := func(skills ...string) {
		GinkgoHelper()
		_, err := fixtureManager(repoDir, sha1, allPresentReqs()).Add(context.Background(), skillpacks.AddOptions{PackSpec: "tstack", Skills: skills, Agent: "claude", Scope: "user"})
		Expect(err).NotTo(HaveOccurred())
	}
	changeUpstream := func(skills ...string) string {
		GinkgoHelper()
		for _, skill := range skills {
			Expect(os.WriteFile(filepath.Join(repoDir, "skills", skill, "SKILL.md"), []byte("new upstream\n"), 0o600)).To(Succeed())
		}
		runFixtureGit(repoDir, "commit", "-am", "change skills")
		return runFixtureGit(repoDir, "rev-parse", "HEAD")
	}
	lockedSHAs := func(lockPath string) map[string]string {
		GinkgoHelper()
		lock, err := skillpacks.LoadLock(lockPath)
		Expect(err).NotTo(HaveOccurred())
		shas := map[string]string{}
		for _, entry := range lock.Skills {
			shas[entry.Skill] = entry.SHA
		}
		return shas
	}
	userLock := func() string { return filepath.Join(home, "state", skillpacks.LockFileName) }

	Describe("an edit made after the check for local edits (#692)", func() {
		const edit = "my edit\n"
		// editOnce edits council's SKILL.md the first time ready reports true.
		editOnce := func(ready func() bool) func() {
			var once sync.Once
			return func() {
				if ready() {
					once.Do(func() {
						defer GinkgoRecover()
						Expect(os.WriteFile(skillPath("council", "SKILL.md"), []byte(edit), 0o600)).To(Succeed())
					})
				}
			}
		}
		staged := func() bool {
			found, _ := filepath.Glob(skillPath(".devex-install-*"))
			return len(found) > 0
		}
		expectOnlyEditedKept := func(items []skillpacks.SkillPlanItem, action skillpacks.SkillAction) {
			GinkgoHelper()
			backups, err := filepath.Glob(skillPath(".devex-backup-*"))
			Expect(err).NotTo(HaveOccurred())
			Expect(backups).To(HaveLen(1), "the edited copy is kept and the unedited one is not")
			Expect(os.ReadFile(filepath.Join(backups[0], "SKILL.md"))).To(BeEquivalentTo(edit))
			for _, item := range items {
				if item.Skill == "council" {
					Expect(item.Action).To(Equal(action))
					Expect(item.BackupPath).To(Equal(backups[0]))
					Expect(item.Reason).To(ContainSubstring("edited while the command was running"))
				} else {
					Expect(item.BackupPath).To(BeEmpty())
				}
			}
		}

		It("is kept as a backup by update --overwrite", func() {
			add("council", "sol-loop")
			sha2 := changeUpstream("council", "sol-loop")
			ctx := hookedContext{context.Background(), editOnce(staged)}
			res, err := fixtureManager(repoDir, sha2, allPresentReqs()).Update(ctx, skillpacks.UpdateOptions{Scope: "user", Overwrite: true})
			Expect(err).NotTo(HaveOccurred())
			Expect(res.Packs).To(HaveLen(1))
			expectOnlyEditedKept(res.Packs[0].Items, skillpacks.ActionReplace)
			Expect(os.ReadFile(skillPath("council", "SKILL.md"))).To(BeEquivalentTo("new upstream\n"))
		})

		It("is kept as a backup by add", func() {
			add("council", "sol-loop")
			sha2 := changeUpstream("council", "sol-loop")
			ctx := hookedContext{context.Background(), editOnce(staged)}
			res, err := fixtureManager(repoDir, sha2, allPresentReqs()).Add(ctx, skillpacks.AddOptions{PackSpec: "tstack", Skills: []string{"council", "sol-loop"}, Agent: "claude", Scope: "user"})
			Expect(err).NotTo(HaveOccurred())
			expectOnlyEditedKept(res.Items, skillpacks.ActionReplace)
			Expect(os.ReadFile(skillPath("council", "SKILL.md"))).To(BeEquivalentTo("new upstream\n"))
		})

		It("is kept as a backup by remove", func() {
			add("council", "sol-loop")
			ctx := hookedContext{context.Background(), editOnce(func() bool { return true })}
			res, err := fixtureManager(repoDir, sha1, allPresentReqs()).Remove(ctx, skillpacks.RemoveOptions{Pack: "tstack", Agent: "claude", Scope: "user"})
			Expect(err).NotTo(HaveOccurred())
			expectOnlyEditedKept(res.Items, skillpacks.ActionBackupAndRemove)
			Expect(skillPath("council")).NotTo(BeAnExistingFile())
			Expect(lockedSHAs(userLock())).To(BeEmpty())
		})
	})

	Describe("a skill that can't be read", func() {
		BeforeEach(func() {
			if runtime.GOOS == "windows" || os.Geteuid() == 0 {
				Skip("needs POSIX file permissions enforced for a non-root user")
			}
		})

		// block makes path unreadable until unblock is called.
		block := func(path string) (unblock func()) {
			GinkgoHelper()
			info, err := os.Stat(path)
			Expect(err).NotTo(HaveOccurred())
			Expect(os.Chmod(path, 0)).To(Succeed())
			unblock = func() { _ = os.Chmod(path, info.Mode()) }
			DeferCleanup(unblock)
			return unblock
		}
		// expectUntouched checks that the skill is still where it was, that no
		// copy of it was made, and that the lock still has sha1.
		expectUntouched := func() {
			GinkgoHelper()
			Expect(skillPath("council", "SKILL.md")).To(BeARegularFile())
			Expect(filepath.Glob(skillPath(".devex-*"))).To(BeEmpty())
			Expect(lockedSHAs(userLock())).To(HaveKeyWithValue("council", sha1))
		}

		DescribeTable("stops every command and stays where it is", func(run func(mgr *skillpacks.Manager) error) {
			add("council")
			sha2 := changeUpstream("council")
			for _, path := range []string{skillPath("council", "SKILL.md"), skillPath("council")} {
				unblock := block(path)
				err := run(fixtureManager(repoDir, sha2, allPresentReqs()))
				unblock()
				Expect(err).To(MatchError(os.ErrPermission), path)
				Expect(err).To(MatchError(ContainSubstring(fmt.Sprintf("%q", skillPath("council")))))
				expectUntouched()
			}
		},
			Entry("add", func(mgr *skillpacks.Manager) error {
				_, err := mgr.Add(context.Background(), skillpacks.AddOptions{PackSpec: "tstack", Skills: []string{"council"}, Agent: "claude", Scope: "user"})
				return err
			}),
			Entry("add --overwrite", func(mgr *skillpacks.Manager) error {
				_, err := mgr.Add(context.Background(), skillpacks.AddOptions{PackSpec: "tstack", Skills: []string{"council"}, Agent: "claude", Scope: "user", Overwrite: true})
				return err
			}),
			Entry("update --overwrite", func(mgr *skillpacks.Manager) error {
				_, err := mgr.Update(context.Background(), skillpacks.UpdateOptions{Scope: "user", Overwrite: true})
				return err
			}),
			Entry("remove --force", func(mgr *skillpacks.Manager) error {
				_, err := mgr.Remove(context.Background(), skillpacks.RemoveOptions{Pack: "tstack", Agent: "claude", Scope: "user", Force: true})
				return err
			}),
			Entry("list", func(mgr *skillpacks.Manager) error {
				_, err := mgr.List(skillpacks.ListOptions{Scope: "user"})
				return err
			}),
		)

		It("is reported even when the skill has a symlink too", func() {
			add("council")
			// Entries come in no fixed order, so surround the blocked file.
			for i := range 20 {
				Expect(os.Symlink("SKILL.md", skillPath("council", fmt.Sprintf("link-%d", i)))).To(Succeed())
			}
			block(skillPath("council", "SKILL.md"))
			_, err := fixtureManager(repoDir, sha1, allPresentReqs()).List(skillpacks.ListOptions{Scope: "user"})
			Expect(err).To(MatchError(os.ErrPermission))
		})

		It("stops add when DevEx doesn't manage it", func() {
			copyTree(filepath.Join("testdata", "tstack", "skills", "council"), skillPath("council"))
			block(skillPath("council", "SKILL.md"))
			_, err := fixtureManager(repoDir, sha1, allPresentReqs()).Add(context.Background(), skillpacks.AddOptions{PackSpec: "tstack", Skills: []string{"council"}, Agent: "claude", Scope: "user", Adopt: true})
			Expect(err).To(MatchError(And(ContainSubstring("inspect existing copy"), ContainSubstring(fmt.Sprintf("%q", skillPath("council"))))))
			Expect(userLock()).NotTo(BeAnExistingFile())
		})

		It("only gives a warning in the legacy Codex directory", func() {
			legacy := filepath.Join(home, ".codex", "skills", "council")
			copyTree(filepath.Join("testdata", "tstack", "skills", "council"), legacy)
			block(filepath.Join(legacy, "SKILL.md"))
			res, err := fixtureManager(repoDir, sha1, allPresentReqs()).Add(context.Background(), skillpacks.AddOptions{PackSpec: "tstack", Skills: []string{"council"}, Agent: "codex", Scope: "user"})
			Expect(err).NotTo(HaveOccurred())
			Expect(res.LegacyCodexCopies).To(BeEmpty())
			Expect(res.Warnings).To(ContainElement(And(ContainSubstring("legacy Codex copy"), ContainSubstring(fmt.Sprintf("%q", legacy)))))
			Expect(filepath.Join(home, ".agents", "skills", "council", "SKILL.md")).To(BeARegularFile())
		})

		It("is put back when it became unreadable while remove was running", func() {
			add("council")
			ctx := hookedContext{context.Background(), func() { block(skillPath("council", "SKILL.md")) }}
			_, err := fixtureManager(repoDir, sha1, allPresentReqs()).Remove(ctx, skillpacks.RemoveOptions{Pack: "tstack", Agent: "claude", Scope: "user"})
			Expect(err).To(MatchError(os.ErrPermission))
			expectUntouched()
		})

		It("is kept as a backup when it became unreadable while add was running", func() {
			add("council")
			sha2 := changeUpstream("council")
			ctx := hookedContext{context.Background(), func() { block(skillPath("council", "SKILL.md")) }}
			res, err := fixtureManager(repoDir, sha2, allPresentReqs()).Add(ctx, skillpacks.AddOptions{PackSpec: "tstack", Skills: []string{"council"}, Agent: "claude", Scope: "user"})
			Expect(err).NotTo(HaveOccurred())
			Expect(res.Items).To(HaveLen(1))
			Expect(filepath.Join(res.Items[0].BackupPath, "SKILL.md")).To(BeARegularFile())
			Expect(res.Items[0].Reason).To(ContainSubstring("permission denied"))
		})
	})

	It("doesn't take a file that disappears during the check for a missing skill", func() {
		gone := &os.PathError{Op: "openat", Path: "SKILL.md", Err: os.ErrNotExist}
		err := skillpacks.ReadFailureForTest(fmt.Errorf("read skill: %w", gone))
		Expect(err).To(MatchError(And(ContainSubstring("changed while it was being read"), ContainSubstring("SKILL.md"))))
		Expect(err).NotTo(MatchError(os.ErrNotExist))
	})

	It("counts a symlink in a skill, or in place of it, as an edit", func() {
		add("council", "sol-loop")
		if err := os.Symlink("SKILL.md", skillPath("council", "link.md")); err != nil {
			Skip("needs permission to create symlinks: " + err.Error())
		}
		Expect(os.Rename(skillPath("sol-loop"), filepath.Join(home, "moved"))).To(Succeed())
		Expect(os.Symlink(filepath.Join(home, "moved"), skillPath("sol-loop"))).To(Succeed())

		entries, err := fixtureManager(repoDir, sha1, allPresentReqs()).List(skillpacks.ListOptions{Scope: "user"})
		Expect(err).NotTo(HaveOccurred())
		Expect(entries).To(HaveLen(2))
		for _, entry := range entries {
			Expect(entry.Edited).To(BeTrue(), entry.Skill)
		}
	})

	Describe("two commands at once (#691)", func() {
		// hold starts command in a second process and returns once it has loaded
		// the lock file. finish lets it go on.
		hold := func(command skillCommand) (holder *process, finish func()) {
			GinkgoHelper()
			command.Repo, command.Scope = repoDir, "user"
			command.Pause = filepath.Join(GinkgoT().TempDir(), "holder")
			holder = startSkillCommand(command)
			Eventually(command.Pause+".loaded", 30*time.Second).Should(BeAnExistingFile())
			return holder, func() {
				GinkgoHelper()
				Expect(os.WriteFile(command.Pause+".go", nil, 0o600)).To(Succeed())
			}
		}

		DescribeTable("keep each other's lock entries", func(op, skill string, want func(sha2 string) map[string]string) {
			add("leaving-pr-comments")
			sha2 := changeUpstream("leaving-pr-comments")
			holder, finish := hold(skillCommand{Op: op, Skill: skill, SHA: sha2})
			second := startSkillCommand(skillCommand{Op: "add", Skill: "sol-loop", Repo: repoDir, SHA: sha1, Scope: "user"})
			// Without the lock, the second command finishes here and the first
			// then saves a lock file that doesn't have its entry.
			select {
			case <-second.done:
			case <-time.After(time.Second):
			}
			finish()
			holder.expectSuccess()
			second.expectSuccess()

			expected := want(sha2)
			expected["sol-loop"] = sha1
			Expect(lockedSHAs(userLock())).To(Equal(expected))
			Expect(treeSnapshot(filepath.Join(home, "state"))).To(Equal([]string{skillpacks.LockFileName}), "no other file stays behind")
		},
			Entry("add and add", "add", "council", func(sha2 string) map[string]string {
				return map[string]string{"leaving-pr-comments": sha1, "council": sha2}
			}),
			Entry("update and add", "update", "", func(sha2 string) map[string]string {
				return map[string]string{"leaving-pr-comments": sha2}
			}),
			Entry("remove and add", "remove", "leaving-pr-comments", func(string) map[string]string {
				return map[string]string{}
			}),
		)

		It("all succeed when many start in a new project", func() {
			project := GinkgoT().TempDir()
			skills := []string{"babysit-pr", "council", "file-pr", "full-send", "full-stop", "leaving-pr-comments", "modernize", "sol-loop", "takeover"}
			running := make([]*process, 0, len(skills))
			for _, skill := range skills {
				running = append(running, startSkillCommand(skillCommand{Op: "add", Skill: skill, Repo: repoDir, SHA: sha1, Scope: "project", ProjectDir: project}))
			}
			for _, p := range running {
				p.expectSuccess()
			}
			Expect(lockedSHAs(filepath.Join(project, ".devex", skillpacks.LockFileName))).To(HaveLen(len(skills)))
			Expect(treeSnapshot(filepath.Join(project, ".devex"))).To(Equal([]string{skillpacks.LockFileName}))
		})

		It("never hold the lock together while its file comes and goes", func() {
			path := filepath.Join(GinkgoT().TempDir(), "guard")
			var holders, taken, overlaps atomic.Int32
			var wg sync.WaitGroup
			stop := time.Now().Add(500 * time.Millisecond)
			for range 8 {
				wg.Go(func() {
					defer GinkgoRecover()
					for time.Now().Before(stop) {
						release, err := skillpacks.TryLockForTest(path)
						Expect(err).NotTo(HaveOccurred())
						if release == nil {
							continue
						}
						if holders.Add(1) > 1 {
							overlaps.Add(1)
						}
						taken.Add(1)
						holders.Add(-1)
						release()
					}
				})
			}
			wg.Wait()
			Expect(overlaps.Load()).To(BeZero())
			Expect(taken.Load()).To(BeNumerically(">", 10))
			Expect(path).NotTo(BeAnExistingFile())
		})

		It("stop waiting with a clear message and change nothing, but only within a scope", func() {
			add("leaving-pr-comments")
			_, finish := hold(skillCommand{Op: "add", Skill: "council", SHA: sha1})
			before := treeSnapshot(skillPath())

			mgr := fixtureManager(repoDir, changeUpstream("leaving-pr-comments"), allPresentReqs())
			mgr.LockTimeout = 200 * time.Millisecond
			addSkill := func(scope, project string) error {
				_, err := mgr.Add(context.Background(), skillpacks.AddOptions{PackSpec: "tstack", Skills: []string{"sol-loop"}, Agent: "claude", Scope: scope, ProjectDir: project})
				return err
			}
			update := func(ctx context.Context, dryRun bool) error {
				_, err := mgr.Update(ctx, skillpacks.UpdateOptions{Scope: "user", DryRun: dryRun})
				return err
			}
			remove := func(dryRun bool) error {
				_, err := mgr.Remove(context.Background(), skillpacks.RemoveOptions{Pack: "tstack", Agent: "claude", Scope: "user", DryRun: dryRun})
				return err
			}
			busy := MatchError(And(ContainSubstring("another devex command is still changing skills after 200ms"), ContainSubstring("nothing was changed"), ContainSubstring("run this command again")))
			Expect(addSkill("user", "")).To(busy)
			Expect(update(context.Background(), false)).To(busy)
			Expect(remove(false)).To(busy)

			mgr.LockTimeout = time.Hour
			ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
			defer cancel()
			Expect(update(ctx, false)).To(MatchError(And(ContainSubstring("stopped waiting"), ContainSubstring("deadline exceeded"))))
			Expect(treeSnapshot(skillPath())).To(Equal(before))

			// These don't write to the held scope, so they don't wait for it.
			Expect(update(context.Background(), true)).To(Succeed())
			Expect(remove(true)).To(Succeed())
			Expect(addSkill("project", GinkgoT().TempDir())).To(Succeed())
			finish()
		})

		It("don't block later ones when the first is killed", func() {
			holder, _ := hold(skillCommand{Op: "add", Skill: "council", SHA: sha1})
			Expect(holder.cmd.Process.Kill()).To(Succeed())
			Eventually(holder.done, 10*time.Second).Should(BeClosed())
			add("sol-loop")
			Expect(lockedSHAs(userLock())).To(HaveKey("sol-loop"))
			Expect(treeSnapshot(filepath.Join(home, "state"))).To(Equal([]string{skillpacks.LockFileName}))
		})

		It("save the lock file while another program reads it", func() {
			// Windows refuses to replace a file that is open.
			add("council", "sol-loop")
			lock, err := skillpacks.LoadLock(userLock())
			Expect(err).NotTo(HaveOccurred())
			delete(lock.Skills, skillpacks.DestinationKey(skillPath("council")))
			reader, err := os.Open(userLock())
			Expect(err).NotTo(HaveOccurred())
			closed := make(chan error, 1)
			time.AfterFunc(300*time.Millisecond, func() { closed <- reader.Close() })
			Expect(skillpacks.SaveLock(userLock(), lock)).To(Succeed())
			Expect(<-closed).To(Succeed())
			Expect(lockedSHAs(userLock())).To(HaveLen(1))
		})
	})

	It("doesn't create a project directory or .devex when there is nothing to lock", func() {
		missing := filepath.Join(GinkgoT().TempDir(), "missing")
		empty := GinkgoT().TempDir()
		mgr := fixtureManager(repoDir, sha1, allPresentReqs())
		_, err := mgr.Add(context.Background(), skillpacks.AddOptions{PackSpec: "tstack", Skills: []string{"council"}, Agent: "claude", Scope: "project", ProjectDir: missing})
		Expect(err).To(MatchError(ContainSubstring("does not exist")))
		Expect(missing).NotTo(BeADirectory())

		_, err = mgr.Update(context.Background(), skillpacks.UpdateOptions{Scope: "project", ProjectDir: empty})
		Expect(err).NotTo(HaveOccurred())
		_, err = mgr.Remove(context.Background(), skillpacks.RemoveOptions{Pack: "tstack", Agent: "claude", Scope: "project", ProjectDir: empty})
		Expect(err).To(MatchError(ContainSubstring("no installed skills")))
		_, err = os.Stat(filepath.Join(empty, ".devex"))
		Expect(errors.Is(err, os.ErrNotExist)).To(BeTrue())
	})
})
