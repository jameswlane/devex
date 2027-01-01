// Package vcshost implements the shared setup protocol for hosted Git services.
package vcshost

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	sdk "github.com/jameswlane/devex/packages/plugin-sdk"
	"golang.org/x/term"
)

type Service string

const (
	GitHub Service = "github"
	GitLab Service = "gitlab"
)

func (s Service) binary() string {
	if s == GitLab {
		return "glab"
	}
	return "gh"
}

func (s Service) app() string {
	if s == GitLab {
		return "GitLab CLI"
	}
	return "GitHub CLI"
}

type Settings struct {
	sdk.SettingsBase
	Hosts       []string `json:"hosts,omitempty"`
	GitProtocol string   `json:"git_protocol,omitempty" devex:"enum=ssh|https"`
	SSHKeyTitle string   `json:"ssh_key_title,omitempty"`
}

type Item struct {
	ID        string `json:"id,omitempty"`
	UploadKey bool   `json:"upload_key,omitempty"`
	Path      string `json:"path,omitempty"`
	Undo      *Undo  `json:"undo,omitempty"`
}

type Report struct {
	Hosts    []string `json:"hosts,omitempty"`
	Changes  []string `json:"changes,omitempty"`
	Undo     []Undo   `json:"undo,omitempty"`
	NextStep string   `json:"next_step,omitempty"`
}

type Plugin struct {
	*sdk.Provider[Item, Settings]
	service Service
}

func New(service Service, version string) *Plugin {
	info := sdk.PluginInfo{
		APIVersion:  sdk.APIVersion,
		Name:        "tool-" + string(service),
		Version:     version,
		Description: service.app() + " sign-in, SSH keys and Git credentials",
		Author:      "DevEx Team",
		Repository:  "https://github.com/jameswlane/devex",
		Provides:    []string{string(service)},
		Roles:       []string{"vcs-host"},
		Requires:    []string{service.app()},
		Schemas:     []string{"item", "settings"},
		Commands: []sdk.PluginCommand{
			{Name: "ensure-installed", Description: "Verify the catalog CLI is on PATH"},
			{Name: "auth-status", Description: "Check sign-in without prompting"},
			{Name: "auth", Description: "Sign in on the terminal if needed"},
			{Name: "ssh-key", Description: "Upload the selected public key if missing"},
			{Name: "setup-git", Description: "Configure host-specific Git credentials"},
			{Name: "undo", Description: "Restore a recorded credential helper or remove a newly uploaded key"},
		},
	}
	p := &Plugin{Provider: sdk.NewProvider[Item, Settings](info), service: service}
	for _, command := range info.Commands {
		p.Handle(command.Name, p.run)
	}
	return p
}

func (p *Plugin) ExecuteRequest(ctx context.Context, req sdk.Request, emitter *sdk.EventEmitter) ([]sdk.Result, error) {
	req.Options.StrictSettings = true
	if err := useSessionOfInvokingUser(); err != nil {
		return nil, err
	}
	// As root, the hosting CLI and Git would use root's sign-in and
	// configuration, or leave root owning the user's.
	if results, handled, err := sdk.RunAsInvokingUser(ctx, req, emitter); handled {
		return results, err
	}
	return p.Provider.ExecuteRequest(ctx, req, emitter)
}

// useSessionOfInvokingUser points at the session of the user behind sudo, where
// both CLIs can keep their token in a keyring. sudo drops the variable.
func useSessionOfInvokingUser() error {
	user, err := sdk.InvokingUser()
	if user == nil || err != nil {
		return err
	}
	dir := filepath.Join("/run/user", user.UID)
	if info, err := os.Stat(dir); err != nil || !info.IsDir() {
		return nil //nolint:nilerr // no session folder means no session to use
	}
	return os.Setenv("XDG_RUNTIME_DIR", dir)
}

var hostnameLabel = regexp.MustCompile(`^[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?$`)

func validHost(host string) bool {
	if len(host) > 253 {
		return false
	}
	for _, label := range strings.Split(host, ".") {
		if !hostnameLabel.MatchString(label) {
			return false
		}
	}
	return true
}

func (s Service) hosts(settings Settings) ([]string, error) {
	if settings.GitProtocol != "" && settings.GitProtocol != "ssh" && settings.GitProtocol != "https" {
		return nil, errors.New("git_protocol must be ssh or https")
	}
	if strings.ContainsAny(settings.SSHKeyTitle, "\r\n\x00") {
		return nil, errors.New("invalid ssh_key_title")
	}
	if len(settings.Hosts) == 0 {
		return []string{string(s) + ".com"}, nil
	}
	var hosts []string
	for _, raw := range settings.Hosts {
		host := strings.ToLower(strings.TrimSpace(raw))
		if !validHost(host) {
			return nil, errors.New("hosts must contain hostnames without schemes, ports or paths")
		}
		if !slices.Contains(hosts, host) {
			hosts = append(hosts, host)
		}
	}
	return hosts, nil
}

func validateCommandItems(command string, items []Item, hosts []string) error {
	switch command {
	case "ensure-installed":
		if len(items) > 0 {
			return errors.New("ensure-installed takes no arguments")
		}
	case "auth", "auth-status", "setup-git":
		if len(items) > 1 {
			return fmt.Errorf("%s takes no host arguments; choose hosts with the hosts setting", command)
		}
		if len(items) == 1 {
			id := strings.ToLower(strings.TrimSpace(items[0].ID))
			if len(hosts) != 1 || (id != "" && id != hosts[0]) {
				return fmt.Errorf("%s acts on configured hosts; choose hosts with the hosts setting", command)
			}
		}
	case "ssh-key":
		if len(items) != 1 {
			return errors.New("expected one SSH public key")
		}
		id := strings.ToLower(strings.TrimSpace(items[0].ID))
		if len(hosts) != 1 || (id != "" && id != hosts[0]) {
			return errors.New("ssh-key acts on one configured host; choose hosts with the hosts setting")
		}
	}
	return nil
}

func (p *Plugin) run(ctx context.Context, cc *sdk.CommandContext, items []Item, settings Settings) ([]sdk.Result, error) {
	command := cc.Request.Command
	// Undo needs only its record, so a later settings mistake cannot block it.
	if command == "undo" && !cc.Options.DryRun {
		if len(items) != 1 || items[0].Undo == nil {
			return nil, errors.New("expected one undo record")
		}
		err := p.service.restore(ctx, *items[0].Undo)
		return []sdk.Result{result(items[0].ID, Report{}, err)}, err
	}
	hosts, err := p.service.hosts(settings)
	if err != nil {
		return nil, err
	}
	if err := validateCommandItems(command, items, hosts); err != nil {
		return nil, err
	}
	if cc.Options.DryRun {
		return cc.ItemResults(command, sdk.Result{Status: sdk.StatusSkipped}), nil
	}
	if command == "ensure-installed" {
		if _, err := exec.LookPath(p.service.binary()); err != nil {
			return nil, fmt.Errorf("%s is missing from PATH after installing %s; check the catalog installation", p.service.binary(), p.service.app())
		}
		return []sdk.Result{result(command, Report{Hosts: hosts}, nil)}, nil
	}
	var results []sdk.Result
	for _, host := range hosts {
		h := account{service: p.service, host: host}
		var report Report
		switch command {
		case "auth", "auth-status":
			interactive := command == "auth" && !sdk.IsUnattended(ctx) && term.IsTerminal(int(os.Stdin.Fd())) && term.IsTerminal(int(os.Stdout.Fd()))
			err = h.auth(ctx, settings.GitProtocol, interactive, len(items) == 1 && items[0].UploadKey, &report)
		case "ssh-key":
			err = h.upload(ctx, items[0].Path, settings.SSHKeyTitle, &report)
		case "setup-git":
			err = h.withHelpers(ctx, &report, func() error { return h.setupGit(ctx) })
		}
		id := host
		if len(items) == 1 {
			id = items[0].ID
		} else if err != nil {
			// The SDK reports an itemless failure under the empty ID. Use it
			// so the failure keeps this result's report and undo records.
			id = ""
		}
		results = append(results, result(id, report, err))
		if err != nil {
			return results, err
		}
	}
	return results, nil
}

func result(item string, report Report, err error) sdk.Result {
	data, _ := json.Marshal(report)
	r := sdk.Result{Item: item, Status: sdk.StatusInstalled, Data: data}
	if err != nil {
		r.Status = sdk.StatusFailed
		r.Error = err.Error()
	} else if report.NextStep != "" {
		r.Status = sdk.StatusSkipped
	}
	return r
}

type account struct {
	service Service
	host    string
}

func (h account) command(ctx context.Context, args ...string) *exec.Cmd {
	cmd := exec.CommandContext(ctx, h.service.binary(), args...)
	variable := "GH_HOST"
	if h.service == GitLab {
		variable = "GITLAB_HOST"
	}
	cmd.Env = append(os.Environ(), variable+"="+h.host)
	return cmd
}

func (h account) auth(ctx context.Context, protocol string, interactive, uploadKey bool, report *Report) error {
	// Status can include credential details. Discard both streams even on failure.
	signedIn := func() bool { return h.command(ctx, "auth", "status", "--hostname", h.host).Run() == nil }
	if signedIn() {
		report.Changes = append(report.Changes, h.host+": already signed in (unchanged)")
		if h.service == GitHub && uploadKey {
			return h.ensureKeyScope(ctx, interactive, report)
		}
		return nil
	}
	if ctx.Err() != nil {
		return ctx.Err()
	}
	if !interactive {
		login := h.service.binary() + " auth login"
		if h.host != string(h.service)+".com" {
			login += " --hostname " + h.host
		}
		report.NextStep = fmt.Sprintf("%s: sign in with `%s`, then rerun devex setup", h.host, login)
		return nil
	}
	if protocol == "" {
		protocol = "https"
	}
	args := []string{"auth", "login", "--hostname", h.host, "--git-protocol", protocol}
	if h.service == GitHub {
		args = append(args, "--skip-ssh-key")
		if uploadKey {
			args = append(args, "--scopes", "admin:public_key")
		}
	}
	return h.withHelpers(ctx, report, func() error {
		cmd := h.command(ctx, args...)
		// The SDK keeps a diagnostic tail of stderr. Send both login streams
		// straight to the inherited terminal instead.
		cmd.Stdin, cmd.Stdout, cmd.Stderr = os.Stdin, os.Stdout, os.Stdout
		if err := cmd.Run(); err != nil {
			return fmt.Errorf("%s auth login failed for %s: %w", h.service.binary(), h.host, err)
		}
		if !signedIn() {
			return fmt.Errorf("could not verify sign-in to %s after login", h.host)
		}
		report.Changes = append(report.Changes, fmt.Sprintf("%s: signed in. Undo leaves this session active. Sign out manually with %s auth logout --hostname %s", h.host, h.service.binary(), h.host))
		return nil
	})
}

// A session from a plain `gh auth login` lacks admin:public_key. Ask gh to
// add it on the terminal, or name the command when nobody can answer.
func (h account) ensureKeyScope(ctx context.Context, interactive bool, report *Report) error {
	if _, err := h.listKeys(ctx); !errors.Is(err, errKeyScope) {
		// Other list failures surface with the upload itself.
		return nil
	}
	if !interactive {
		report.NextStep = fmt.Sprintf("%s: allow SSH key upload with `%s`, then rerun devex setup", h.host, h.refreshCommand())
		return nil
	}
	// Refresh can offer to configure Git credentials, so record helpers too.
	return h.withHelpers(ctx, report, func() error {
		cmd := h.command(ctx, "auth", "refresh", "--hostname", h.host, "--scopes", "admin:public_key")
		cmd.Stdin, cmd.Stdout, cmd.Stderr = os.Stdin, os.Stdout, os.Stdout
		if err := cmd.Run(); err != nil {
			return fmt.Errorf("gh auth refresh failed for %s: %w", h.host, err)
		}
		if _, err := h.listKeys(ctx); errors.Is(err, errKeyScope) {
			return fmt.Errorf("gh on %s still lacks the admin:public_key scope after refresh", h.host)
		}
		report.Changes = append(report.Changes, h.host+": added the admin:public_key scope to the gh session")
		return nil
	})
}
