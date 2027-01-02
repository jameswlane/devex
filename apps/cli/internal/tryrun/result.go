package tryrun

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/jameswlane/devex/apps/cli/internal/trybox"
	"github.com/jameswlane/devex/apps/cli/internal/types"
)

const (
	Worked   = "worked"
	Failed   = "failed"
	NotTried = "not tried"
	checked  = "checked"
	ran      = "ran"
)

type Result struct {
	ID     string `json:"id"`
	Status string `json:"status"`
	Detail string `json:"detail"`
}

type Group struct {
	Name   string   `json:"name"`
	Status string   `json:"status"`
	Detail string   `json:"detail"`
	Steps  []Result `json:"steps"`
}

func clean(s string, redact func(string) string) string {
	s = strings.Map(func(r rune) rune {
		if !unicode.IsPrint(r) {
			return ' '
		}
		return r
	}, s)
	if redact != nil {
		s = redact(s)
	}
	if len(s) > 512 {
		s = strings.ToValidUTF8(s[:512], "") + "…"
	}
	return strings.TrimSpace(s)
}

// The writer emits canonical JSON, one record per line. Requiring the exact
// encoding also rejects repeated JSON keys, unknown fields and truncated tails.
func (p Plan) decode(data []byte) map[string]Result {
	known := map[string]Step{}
	for _, step := range p.Spec.Steps {
		if step.Skip == "" {
			known[step.ID] = step
		}
	}
	records := map[string]Result{}
	malformed := false
	for len(data) > 0 {
		line, rest, ok := bytes.Cut(data, []byte{'\n'})
		data = rest
		var r Result
		if !ok || len(line) > 16384 || !utf8.Valid(line) || json.Unmarshal(line, &r) != nil {
			malformed = true
			continue
		}
		step, found := known[r.ID]
		if !found {
			continue
		}
		canonical, _ := json.Marshal(r)
		if !bytes.Equal(canonical, line) || !step.accepts(r) || strings.TrimSpace(r.Detail) == "" {
			r = Result{r.ID, NotTried, "invalid result"}
		}
		if old, dup := records[r.ID]; dup && r.Status != Failed {
			r = Result{r.ID, NotTried, "duplicate result"}
			if old.Status == Failed {
				r = old
			}
		}
		r.Detail = clean(r.Detail, p.Redact)
		if r.Detail == "" {
			r = Result{r.ID, NotTried, "invalid result"}
		}
		records[r.ID] = r
	}
	if malformed {
		for id, r := range records {
			if r.Status != Failed {
				records[id] = Result{id, NotTried, "incomplete or invalid results"}
			}
		}
	}
	return records
}

func (s Step) accepts(r Result) bool {
	if r.Status == NotTried || r.Status == Failed {
		return true
	}
	switch s.Kind {
	case Services, Script:
		return r.Status == checked
	case Pre, Post:
		if s.Unchecked {
			return r.Status == ran
		}
		return r.Status == Worked
	default:
		return r.Status == Worked
	}
}

func (p Plan) Merge(data []byte) []Group {
	records := p.decode(data)
	index := map[string]int{}
	var groups []Group
	for _, s := range p.Spec.Steps {
		r, ok := records[s.ID]
		switch {
		case s.Skip != "":
			r = Result{s.ID, NotTried, clean(s.Skip, p.Redact)}
		case !ok:
			r = Result{s.ID, NotTried, "no result received"}
		}
		i, exists := index[s.Group]
		if !exists {
			i = len(groups)
			index[s.Group] = i
			groups = append(groups, Group{Name: clean(s.Group, p.Redact)})
		}
		groups[i].Steps = append(groups[i].Steps, r)
	}
	for i := range groups {
		groups[i].excuse()
		groups[i].summarize()
	}
	// A prerequisite can turn out to need a service only during the run.
	omitted := map[string]string{}
	apps := make([]types.CrossPlatformApp, 0, len(p.Spec.Apps))
	for _, a := range p.Spec.Apps {
		app := a.App
		app.DependencyApps = a.Dependencies
		apps = append(apps, app)
		if i, ok := index[app.Name]; !ok || groups[i].Status != Worked {
			omitted[app.Name] = NotTried
		}
	}
	blockDependents(apps, omitted)
	for name, why := range omitted {
		if i, ok := index[name]; ok && groups[i].Status == Worked {
			groups[i].Status = NotTried
			groups[i].Detail = why
		}
	}
	return slices.DeleteFunc(groups, func(g Group) bool { return g.Status == checked })
}

// excuse withdraws the failure of an install script that needs something a
// container doesn't have. It may well work on the real computer.
func (g *Group) excuse() {
	needs := slices.ContainsFunc(g.Steps, func(r Result) bool {
		return strings.HasPrefix(r.ID, Script+"/") && r.Status == NotTried &&
			slices.ContainsFunc(commands, func(c command) bool { return c.reason == r.Detail })
	})
	for i, r := range g.Steps {
		if needs && strings.HasPrefix(r.ID, Install+"/") && r.Status == Failed {
			g.Steps[i].Status = NotTried
			g.Steps[i].Detail = "the install script stopped with an error"
		}
	}
}

func (g *Group) summarize() {
	g.Status = checked
	var details []string
	for _, status := range []string{Failed, NotTried, Worked, ran} {
		for _, r := range g.Steps {
			if r.Status == status && !slices.Contains(details, r.Detail) {
				details = append(details, r.Detail)
			}
		}
		if len(details) > 0 {
			g.Status = status
			break
		}
	}
	if g.Status == ran {
		g.Status = NotTried
	}
	if g.Status == Worked && g.hasUnchecked() {
		details = append(details, "a hook "+unchecked)
	}
	g.Detail = clean(strings.Join(details, ", "), nil)
	if g.Status == NotTried && strings.Contains(g.Detail, serviceReason) && slices.ContainsFunc(g.Steps, func(r Result) bool { return strings.HasPrefix(r.ID, "install/") && r.Status == Worked }) {
		g.Detail += " (the program itself installed)"
	}
}

// hasUnchecked is true when a command ran whose result nothing can show.
func (g Group) hasUnchecked() bool {
	return slices.ContainsFunc(g.Steps, func(r Result) bool { return r.Status == ran })
}

func ExitCode(groups []Group) int {
	code := 0
	for _, g := range groups {
		if g.Status == Failed {
			return 1
		}
		if g.Status != Worked || g.hasUnchecked() {
			code = 3
		}
	}
	return code
}

func (p Plan) Preview(out io.Writer, choice trybox.Choice, engine string, dry bool) {
	fmt.Fprintf(out, "This computer: %s\nImage: %s (%s)\n", choice.System, choice.Image.Ref, choice.Image.Name)
	if choice.StandIn {
		fmt.Fprintf(out, "%s is a stand-in for %s.\n", choice.Image.Name, choice.System)
	}
	if engine == "" {
		fmt.Fprintln(out, "No local Docker or Podman engine was found.")
	} else {
		fmt.Fprintln(out, "Engine:", engine)
	}
	fmt.Fprintln(out, "Files to copy:")
	for _, label := range p.Labels {
		fmt.Fprintln(out, "  "+clean(label, p.Redact))
	}
	if !dry {
		return
	}
	p.identity(out)
	if slices.ContainsFunc(p.Spec.Steps, func(s Step) bool { return s.Skip != "" }) {
		fmt.Fprintln(out, "Not tried")
	}
	for _, s := range p.Spec.Steps {
		if s.Skip != "" {
			fmt.Fprintf(out, "  %s  %s\n", clean(s.Group, p.Redact), clean(s.Skip, p.Redact))
		}
	}
}

func (p Plan) identity(out io.Writer) {
	if p.Spec.Setup.Name != "" || p.Spec.Setup.Email != "" {
		fmt.Fprintln(out, "DevEx uses a placeholder for your Git name and email.")
	}
}

func (p Plan) Print(out io.Writer, c trybox.Choice, groups []Group, install, remove, log string) {
	system := c.Image.Name + " (container)"
	if c.StandIn {
		system = c.Image.Name + ", a stand-in for " + c.System
	}
	fmt.Fprintf(out, "Tried on %s. This computer was not changed.\n\n", system)
	counts := map[string]int{}
	width := 0
	for _, g := range groups {
		width = max(width, utf8.RuneCountInString(g.Name))
		counts[g.Status]++
	}
	for _, heading := range []string{"Worked", "Failed", "Not tried"} {
		if counts[strings.ToLower(heading)] == 0 {
			continue
		}
		fmt.Fprintln(out, heading)
		for _, g := range groups {
			if g.Status == strings.ToLower(heading) {
				fmt.Fprintf(out, "  %-*s  %s\n", width, g.Name, g.Detail)
			}
		}
	}
	fmt.Fprintf(out, "\n%d worked, %d failed, %d not tried\n", counts[Worked], counts[Failed], counts[NotTried])
	if n := countUnchecked(groups); n > 0 {
		fmt.Fprintf(out, "%d of the applications that worked also ran a hook that DevEx can't check.\n", n)
	}
	fmt.Fprintln(out, "This was a fresh system, not a copy of this computer. Extra package sources, held packages and installed programs may differ.")
	p.identity(out)
	fmt.Fprintln(out, "To install on this computer:", install)
	fmt.Fprintln(out, "To remove the image:", remove)
	fmt.Fprintln(out, "Log:", log)
}

func countUnchecked(groups []Group) int {
	n := 0
	for _, g := range groups {
		if g.Status == Worked && g.hasUnchecked() {
			n++
		}
	}
	return n
}

func Save(dir string, groups []Group, log []byte) error {
	if err := os.MkdirAll(dir, 0700); err != nil {
		return err
	}
	info, err := os.Lstat(dir)
	if err != nil || !info.IsDir() {
		return fmt.Errorf("invalid result folder %s", dir)
	}
	data, err := json.MarshalIndent(groups, "", "  ")
	if err != nil {
		return err
	}
	if err := replace(filepath.Join(dir, "output.log"), log); err != nil {
		return err
	}
	return replace(filepath.Join(dir, "result.json"), append(data, '\n'))
}

func replace(path string, data []byte) error {
	f, err := os.CreateTemp(filepath.Dir(path), ".try-*")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	_, err = f.Write(data)
	if err == nil {
		err = f.Sync()
	}
	if closeErr := f.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		return err
	}
	return os.Rename(f.Name(), path)
}
