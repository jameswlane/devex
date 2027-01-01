package commands

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"github.com/spf13/viper"

	"github.com/jameswlane/devex/apps/cli/internal/config"
	"github.com/jameswlane/devex/apps/cli/internal/testhelper"
)

var _ = Describe("Replacing the team configuration (#1695)", func() {
	var (
		settings      config.CrossPlatformSettings
		repo, teamDir string
	)

	git := func(args ...string) {
		GinkgoHelper()
		args = append([]string{"-C", repo, "-c", "user.name=t", "-c", "user.email=t@example.com", "-c", "commit.gpgsign=false"}, args...)
		output, err := exec.CommandContext(context.Background(), "git", args...).CombinedOutput()
		Expect(err).NotTo(HaveOccurred(), string(output))
	}
	sync := func(url string) (string, error) {
		GinkgoHelper()
		captured, err := os.Create(filepath.Join(GinkgoT().TempDir(), "output"))
		Expect(err).NotTo(HaveOccurred())
		stdout := os.Stdout
		os.Stdout = captured
		defer func() { os.Stdout = stdout }()
		syncErr := syncTeamConfig(context.Background(), settings, url, "main", true)
		Expect(captured.Close()).To(Succeed())
		output, err := os.ReadFile(captured.Name())
		Expect(err).NotTo(HaveOccurred())
		return string(output), syncErr
	}
	backups := func() []string {
		GinkgoHelper()
		found, err := filepath.Glob(teamDir + ".backup-*")
		Expect(err).NotTo(HaveOccurred())
		return found
	}
	expectLeftovers := func(count int) {
		GinkgoHelper()
		entries, err := os.ReadDir(filepath.Dir(teamDir))
		Expect(err).NotTo(HaveOccurred())
		Expect(entries).To(HaveLen(count), "the staged clone must be gone")
	}
	failSwap := func(hook func()) {
		teamSyncSwapHook = hook
		DeferCleanup(func() { teamSyncSwapHook = func() {} })
	}

	BeforeEach(func() {
		viper.Reset()
		DeferCleanup(viper.Reset)
		home := GinkgoT().TempDir()
		testhelper.SetProfileEnv(GinkgoT(), home)
		GinkgoT().Setenv("DEVEX_TEAM_CONFIG_DIR", filepath.Join(home, "shared", "team"))
		settings = config.CrossPlatformSettings{HomeDir: home}
		teamDir = settings.GetTeamConfigDir()
		Expect(os.MkdirAll(teamDir, 0o750)).To(Succeed())
		Expect(os.WriteFile(filepath.Join(teamDir, "notes.txt"), []byte("keep me"), 0o600)).To(Succeed())

		repo = GinkgoT().TempDir()
		git("init", "--quiet", "-b", "main")
		Expect(os.WriteFile(filepath.Join(repo, "system.yaml"), []byte("git: {}\n"), 0o600)).To(Succeed())
		git("add", ".")
		git("commit", "--quiet", "-m", "first")
	})

	It("keeps the old folder as a backup and names it", func() {
		for count := 1; count <= 3; count++ { // in the same second
			output, err := sync(repo)
			Expect(err).NotTo(HaveOccurred())
			Expect(filepath.Join(teamDir, "system.yaml")).To(BeARegularFile())
			Expect(backups()).To(HaveLen(count))
			Expect(output).To(ContainSubstring("The previous team configuration is kept in: " + teamDir + ".backup-"))
			expectLeftovers(count + 1)
		}
		Expect(os.ReadFile(filepath.Join(backups()[0], "notes.txt"))).To(BeEquivalentTo("keep me"))
		Expect(filepath.Join(teamDir, "notes.txt")).NotTo(BeAnExistingFile())
	})

	It("leaves the folder alone when the clone fails", func() {
		_, err := sync(filepath.Join(repo, "missing"))
		Expect(err).To(MatchError(ContainSubstring("failed to clone repository, so " + teamDir + " was not changed")))
		Expect(os.ReadFile(filepath.Join(teamDir, "notes.txt"))).To(BeEquivalentTo("keep me"))
		expectLeftovers(1)
	})

	It("asks for git when it is missing, and leaves the folder alone", func() {
		GinkgoT().Setenv("PATH", GinkgoT().TempDir())
		_, err := sync(repo)
		Expect(err).To(MatchError(exec.ErrNotFound))
		Expect(err).To(MatchError(ContainSubstring(`git is required; install it, for example with "devex install git"`)))
		Expect(os.ReadFile(filepath.Join(teamDir, "notes.txt"))).To(BeEquivalentTo("keep me"))
		expectLeftovers(1)
	})

	It("fails without --force when the folder has files", func() {
		err := syncTeamConfig(context.Background(), settings, repo, "main", false)
		Expect(err).To(MatchError(ContainSubstring("nothing was synced")))
		Expect(filepath.Join(teamDir, "notes.txt")).To(BeARegularFile())
		expectLeftovers(1)
	})

	It("leaves files that were added during the clone alone without --force", func() {
		_, err := replaceWithClone(context.Background(), repo, "main", teamDir, false)
		Expect(err).To(MatchError(ContainSubstring("files were added to " + teamDir)))
		Expect(os.ReadFile(filepath.Join(teamDir, "notes.txt"))).To(BeEquivalentTo("keep me"))
		expectLeftovers(1)
	})

	It("makes no backup of an empty folder", func() {
		Expect(os.Remove(filepath.Join(teamDir, "notes.txt"))).To(Succeed())
		output, err := sync(repo)
		Expect(err).NotTo(HaveOccurred())
		Expect(output).NotTo(ContainSubstring("previous"))
		expectLeftovers(1)
	})

	It("puts the old folder back when the clone can't take its place", func() {
		failSwap(func() {
			staged, err := filepath.Glob(filepath.Join(filepath.Dir(teamDir), ".team.sync-*", "clone"))
			Expect(err).NotTo(HaveOccurred())
			Expect(staged).To(HaveLen(1))
			Expect(os.RemoveAll(staged[0])).To(Succeed())
		})
		_, err := sync(repo)
		Expect(err).To(MatchError(ContainSubstring("the previous configuration was put back")))
		Expect(os.ReadFile(filepath.Join(teamDir, "notes.txt"))).To(BeEquivalentTo("keep me"))
		expectLeftovers(1)
	})

	It("names the backup when something else took the folder's place", func() {
		failSwap(func() {
			Expect(os.Mkdir(teamDir, 0o750)).To(Succeed())
			Expect(os.WriteFile(filepath.Join(teamDir, "other"), nil, 0o600)).To(Succeed())
		})
		_, err := sync(repo)
		Expect(backups()).To(HaveLen(1))
		Expect(err).To(MatchError(ContainSubstring("the previous configuration is in " + backups()[0])))
		Expect(filepath.Join(backups()[0], "notes.txt")).To(BeARegularFile())
		Expect(filepath.Join(teamDir, "other")).To(BeARegularFile())
	})

	It("says what it would do in a dry run, without the password of the address", func() {
		viper.Set("dry-run", true)
		output, err := sync("https://user:secret@example.com/team.git")
		Expect(err).NotTo(HaveOccurred())
		Expect(output).To(And(
			ContainSubstring("Would clone https://"), ContainSubstring("Would move "+teamDir+" to a backup folder"),
			Not(ContainSubstring("secret")), Not(ContainSubstring("synced successfully"))))
		Expect(filepath.Join(teamDir, "notes.txt")).To(BeARegularFile())
		expectLeftovers(1)
	})
})
