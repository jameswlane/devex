package utils

import (
	"context"
	"errors"
	"fmt"
	"io"
	"strings"

	sdk "github.com/jameswlane/devex/packages/plugin-sdk"
)

// GitStatus is what a check found out about Git on this machine.
type GitStatus struct {
	// Path is the Git to use. It is empty while Git can't be used.
	Path string
	// Reason says why Git can't be used.
	Reason string
	// Install says what DevEx can do about it, as in "install ... with ...".
	// It is empty when only the user can fix it.
	Install string
	// Fix is what the user does instead: a sentence that names the exact command.
	Fix string
}

// GitProvider finds Git on one platform and installs it with that platform's own tool.
type GitProvider interface {
	// Check changes nothing outside this process and never opens a window.
	Check(ctx context.Context) GitStatus
	// Install runs the platform's installer and writes its progress to out.
	// Attended says that a person can answer windows now. The caller checks
	// Git again after a nil error, so nil means "finished", not "ready".
	Install(ctx context.Context, out io.Writer, attended bool) error
}

// ErrGitPending means that the install was started and still needs a person.
var ErrGitPending = errors.New("the Git install is still pending")

// InstallGitFlag allows DevEx to install a missing Git without asking.
const InstallGitFlag = "--install-git"

// GitSetup gets Git ready for a command that runs it.
type GitSetup struct {
	Provider GitProvider
	// DryRun says what a real run would do and changes nothing.
	DryRun bool
	// PreviewNeedsGit marks a command whose dry run also runs Git.
	PreviewNeedsGit bool
	// Offline forbids downloads, so only the user can install Git.
	Offline bool
	// Allowed is the user's consent through InstallGitFlag.
	Allowed bool
	// Ask asks the user a yes/no question. It is nil in a run without prompts.
	Ask func(ctx context.Context, question string) (bool, error)
	// CheckPolicy returns why the organization doesn't let DevEx install Git.
	CheckPolicy func(ctx context.Context) error
	Out         io.Writer
}

// Run returns nil when Git is ready, or in a dry run that can go on without it.
func (s GitSetup) Run(ctx context.Context) error {
	status := s.Provider.Check(ctx)
	if err := ctx.Err(); err != nil {
		return err
	}
	if status.Path != "" {
		return nil
	}
	if s.Offline && status.Install != "" {
		status.Install = ""
		status.Reason += ", and DevEx downloads nothing with --offline"
	}
	var refused error
	if status.Install != "" {
		refused = s.CheckPolicy(ctx)
	}
	if s.DryRun {
		_, _ = fmt.Fprintf(s.Out, "%s.\n  %s\n", upperFirst(status.Reason), s.preview(status, refused))
		if s.PreviewNeedsGit {
			return fmt.Errorf("%s, and this preview runs Git; %s", status.Reason, status.Fix)
		}
		return nil
	}
	if status.Install == "" {
		return fmt.Errorf("%s; %s, then run this command again", status.Reason, status.Fix)
	}
	if refused != nil {
		return fmt.Errorf("%s, and DevEx may not install it: %w", status.Reason, refused)
	}
	if !s.Allowed {
		if s.Ask == nil {
			return fmt.Errorf("%s; %s, then run this command again, or pass %s to let DevEx do it", status.Reason, status.Fix, InstallGitFlag)
		}
		yes, err := s.Ask(ctx, fmt.Sprintf("%s, and this command needs it.\nDevEx can %s.\nContinue? [y/N]: ", upperFirst(status.Reason), status.Install))
		if err != nil {
			return err
		}
		if !yes {
			return fmt.Errorf("%s, and this command needs it; %s, then run this command again", status.Reason, status.Fix)
		}
	}
	if err := s.Provider.Install(ctx, s.Out, s.Ask != nil); err != nil {
		return err
	}
	status = s.Provider.Check(ctx)
	if err := ctx.Err(); err != nil {
		return err
	}
	if status.Path == "" {
		return fmt.Errorf("the install finished, but %s; %s, then run this command again", status.Reason, status.Fix)
	}
	_, _ = fmt.Fprintf(s.Out, "Git is ready: %s\n", status.Path)
	return nil
}

// preview says what a real run would do about a Git that can't be used.
func (s GitSetup) preview(status GitStatus, refused error) string {
	switch {
	case status.Install == "":
		return "A real run would stop here: " + status.Fix + "."
	case refused != nil:
		return fmt.Sprintf("A real run would stop here, because DevEx may not install it: %v", refused)
	case s.Allowed:
		return fmt.Sprintf("Would %s, allowed by %s.", status.Install, InstallGitFlag)
	case s.Ask != nil:
		return fmt.Sprintf("Would %s, after asking you.", status.Install)
	default:
		return fmt.Sprintf("A real run without prompts would stop here: %s, or pass %s.", status.Fix, InstallGitFlag)
	}
}

func upperFirst(text string) string {
	if text == "" {
		return text
	}
	return strings.ToUpper(text[:1]) + text[1:]
}

// RunNative runs a platform tool and returns what it printed. The error keeps
// the exit status and everything the tool said.
func RunNative(ctx context.Context, name string, args ...string) (string, error) {
	// Each stream has its own writer, because they can write at the same time.
	var stdout, stderr strings.Builder
	cmd := sdk.NewCommandContext(ctx, name, args...)
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		if ctx.Err() != nil {
			return "", ctx.Err()
		}
		return "", fmt.Errorf("%s: %w: %s", strings.Join(append([]string{name}, args...), " "), err, strings.TrimSpace(stdout.String()+"\n"+stderr.String()))
	}
	return strings.TrimSpace(stdout.String()), nil
}
