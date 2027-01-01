package powershell

import (
	"context"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"time"
)

// Edition is an installed PowerShell with its own profile file.
type Edition struct {
	Name    string
	Program string
	Version string
	Core    bool
	Profile string
	Policy  string
	Blocked string // empty when the profile can load
}

const (
	coreName      = "PowerShell 7"
	desktopName   = "Windows PowerShell 5.1"
	cacheLifetime = 5 * time.Second
)

type queryFunc func(context.Context) ([]Edition, error)

var cache struct {
	sync.Mutex
	query    queryFunc
	editions []Edition
	until    time.Time
}

// UseForTest replaces discovery and rechecks, including the account-home check.
// Restore the previous query with the returned function.
func UseForTest(query func(context.Context) ([]Edition, error)) func() {
	cache.Lock()
	old := cache.query
	cache.query = query
	cache.until = time.Time{}
	cache.Unlock()
	return func() {
		cache.Lock()
		defer cache.Unlock()
		cache.query = old
		cache.until = time.Time{}
	}
}

// Editions asks every installed PowerShell. Errors are never cached.
func Editions(ctx context.Context) ([]Edition, error) {
	cache.Lock()
	defer cache.Unlock()
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	query := cache.query
	if query == nil {
		if runtime.GOOS != "windows" {
			return nil, nil
		}
		// Even a cache hit would expose the real profile in a redirected process.
		if err := checkHome(); err != nil {
			return nil, err
		}
		query = discover
	}
	if time.Now().Before(cache.until) {
		return slices.Clone(cache.editions), nil
	}
	result, err := query(ctx)
	if err != nil {
		return nil, err
	}
	cache.editions = slices.Clone(result)
	cache.until = time.Now().Add(cacheLifetime)
	return result, nil
}

// Recheck asks again, bypassing and invalidating the cache after an edit.
func Recheck(ctx context.Context, e Edition) (Edition, error) {
	cache.Lock()
	defer cache.Unlock()
	cache.until = time.Time{}
	if err := ctx.Err(); err != nil {
		return Edition{}, err
	}
	if cache.query == nil {
		if err := checkHome(); err != nil {
			return Edition{}, err
		}
		return ask(ctx, e)
	}
	editions, err := cache.query(ctx)
	if err != nil {
		return Edition{}, err
	}
	for _, candidate := range editions {
		if candidate.Program == e.Program && candidate.Core == e.Core {
			return candidate, nil
		}
	}
	return Edition{}, fmt.Errorf("%s is no longer installed", e.Name)
}

func checkHome() error {
	home, err := os.UserHomeDir()
	if err != nil {
		return err
	}
	account, err := user.Current()
	if err != nil {
		return err
	}
	// SameFile compares file IDs, including short paths and directory links.
	actual, err := os.Stat(account.HomeDir)
	if err != nil {
		return err
	}
	current, err := os.Stat(home)
	if err != nil || !os.SameFile(actual, current) {
		return fmt.Errorf("refusing to query PowerShell with a redirected home: USERPROFILE does not redirect the account's PowerShell profile")
	}
	return nil
}

func installed() ([]Edition, error) {
	var editions []Edition
	cwd, _ := os.Stat(".")
	var dirs []string
	for _, dir := range filepath.SplitList(os.Getenv("PATH")) {
		if !filepath.IsAbs(dir) {
			continue
		}
		// Compare the folders, because a path can also be a short name or a link.
		if info, err := fs.Stat(os.DirFS(dir), "."); err != nil || !os.SameFile(info, cwd) {
			dirs = append(dirs, dir)
		}
	}
	if root := os.Getenv("ProgramFiles"); filepath.IsAbs(root) {
		dirs = append(dirs, filepath.Join(root, "PowerShell", "7"))
	}
	for _, dir := range dirs {
		path := filepath.Join(dir, "pwsh.exe")
		// As a shell does, skip a PATH directory that can't be read, such as an empty drive.
		if ok, err := executable(path); err == nil && ok {
			editions = append(editions, Edition{Name: coreName, Program: path, Core: true})
			break
		}
	}
	root := os.Getenv("SystemRoot")
	if filepath.IsAbs(root) {
		path := filepath.Join(root, "System32", "WindowsPowerShell", "v1.0", "powershell.exe")
		ok, err := executable(path)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", desktopName, err)
		}
		if ok {
			editions = append(editions, Edition{Name: desktopName, Program: path})
		}
	}
	return editions, nil
}

func executable(path string) (bool, error) {
	info, err := fs.Stat(os.DirFS(filepath.Dir(path)), filepath.Base(path))
	if os.IsNotExist(err) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return !info.IsDir(), nil
}

func discover(ctx context.Context) ([]Edition, error) {
	editions, err := installed()
	if err != nil {
		return nil, err
	}
	errs := make([]error, len(editions))
	var wg sync.WaitGroup
	for i := range editions {
		wg.Go(func() { editions[i], errs[i] = ask(ctx, editions[i]) })
	}
	wg.Wait()
	for _, err := range errs {
		if err != nil {
			return nil, err
		}
	}
	return editions, nil
}

// Command runs a script in the selected edition without a profile or prompts.
func Command(ctx context.Context, e Edition, script string) *exec.Cmd {
	cmd := exec.CommandContext(ctx, "C:/Windows/System32/WindowsPowerShell/v1.0/powershell.exe", "-NoProfile", "-NonInteractive", "-Command", script)
	cmd.Path, cmd.Err = e.Program, nil // the edition that was found on this computer
	cmd.Args[0] = e.Program
	cmd.Env = slices.DeleteFunc(os.Environ(), func(pair string) bool {
		name, _, _ := strings.Cut(pair, "=")
		return strings.EqualFold(name, "PSExecutionPolicyPreference") || strings.EqualFold(name, "PSModulePath")
	})
	return cmd
}
