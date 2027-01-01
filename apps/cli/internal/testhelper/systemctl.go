package testhelper

import (
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"strings"

	"github.com/onsi/ginkgo/v2"
)

// fakeSystemctl behaves like systemctl --user for one unit at a time. Its state
// is in files: enabled/<unit>, and active/<unit> with the ActiveState. It reads
// units only from ~/.config/systemd/user and from packaged/ in its folder.
const fakeSystemctl = `#!/bin/bash
PATH=/usr/bin:/bin
state=@STATE@
args=(); for a in "$@"; do case $a in --no-pager|--no-ask-password|--) ;; --property=*) prop=${a#*=} ;; *) args+=("$a") ;; esac; done
[ "${args[0]}" = --user ] || { [ -x /usr/bin/systemctl ] && exec /usr/bin/systemctl "$@"; echo "no system manager" >&2; exit 1; }
verb=${args[1]} unit=${args[2]}
if [ -e "$state/off" ] && [ -z "$SYSTEMD_OFFLINE" ]; then echo "Failed to connect to bus: No medium found" >&2; exit 1; fi
[ "$prop" = Version ] && { echo Version=255; exit; }
case $verb in show|is-enabled) ;; *) echo "$verb${unit:+ $unit}" >> "$state/log" ;; esac
file=$HOME/.config/systemd/user/$unit; [ -e "$file" ] || file=$state/packaged/$unit
need() { [ -e "$file" ] || { echo "Unit $unit does not exist" >&2; exit 1; }; }
case $verb in
show)
  load=loaded; [ -e "$file" ] || load=not-found
  [ -L "$file" ] && [ "$(readlink "$file")" = /dev/null ] && load=masked
  active=inactive result=success; [ -e "$state/active/$unit" ] && active=$(cat "$state/active/$unit"); [ $active = failed ] && result=exit-code
  enabled=disabled; grep -q '^\[Install\]' "$file" 2>/dev/null || enabled=static; [ -e "$state/enabled/$unit" ] && enabled=enabled
  [ $load = loaded ] || enabled=
  type=$(sed -n 's/^Type=//p' "$file" 2>/dev/null)
  printf 'LoadState=%s\nActiveState=%s\nSubState=\nUnitFileState=%s\nType=%s\nResult=%s\n' $load $active "$enabled" "${type:-simple}" $result ;;
is-enabled) need; [ -e "$state/enabled/$unit" ] && echo enabled || { echo disabled; exit 1; } ;;
enable) need; [ -e "$state/refuse-enable" ] && { echo "Access denied" >&2; exit 1; }; touch "$state/enabled/$unit"; [ -e "$state/interrupt" ] && exec sleep 30 ;;
disable) need; rm -f "$state/enabled/$unit" ;;
start|restart)
  need; [ -e "$state/hang" ] && exec sleep 30
  [ -e "$state/refuse-$verb" ] && { echo "Job for $unit failed" >&2; exit 1; }
  if grep -q '^ExecStart=/bin/false' "$file"; then echo failed
  elif grep -q '^Type=oneshot' "$file"; then echo inactive
  else echo active; fi > "$state/active/$unit" ;;
stop) [ -e "$state/refuse-stop" ] && { echo "Job for $unit failed" >&2; exit 1; }; rm -f "$state/active/$unit" ;;
esac
exit 0
`

// Systemctl is a fake systemctl --user in front of PATH.
type Systemctl struct{ dir string }

// FakeSystemctl puts a fake systemctl in front of PATH. It skips the spec on
// systems without systemd.
func FakeSystemctl(t ginkgo.FullGinkgoTInterface) Systemctl {
	t.Helper()
	if runtime.GOOS != "linux" {
		ginkgo.Skip("systemd is Linux only")
	}
	dir := t.TempDir()
	for _, name := range []string{"bin", "active", "enabled", "packaged"} {
		must(t, os.Mkdir(filepath.Join(dir, name), 0o700))
	}
	script := strings.ReplaceAll(fakeSystemctl, "@STATE@", "'"+dir+"'")
	// nosemgrep: go_file-permissions_rule-fileperm -- a program must be executable
	must(t, os.WriteFile(filepath.Join(dir, "bin", "systemctl"), []byte(script), 0o700)) //nolint:gosec // it must be executable
	t.Setenv("PATH", filepath.Join(dir, "bin")+string(os.PathListSeparator)+os.Getenv("PATH"))
	return Systemctl{dir: dir}
}

func must(t ginkgo.FullGinkgoTInterface, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

// Path returns the path of a file of the fake: "off" turns the user's systemd
// off, "refuse-start", "refuse-stop" and "refuse-enable" make that verb fail,
// "hang" makes a start take long and "interrupt" an enable, after it is done, "packaged/<unit>"
// is a unit that a package brought.
func (s Systemctl) Path(name string) string { return filepath.Join(s.dir, filepath.FromSlash(name)) }

// Set writes one of the files of the fake.
func (s Systemctl) Set(t ginkgo.FullGinkgoTInterface, name, content string) {
	t.Helper()
	must(t, os.WriteFile(s.Path(name), []byte(content), 0o600))
}

// State returns "enabled active", or what applies of it, or "" for a unit that
// is neither.
func (s Systemctl) State(unit string) string {
	var state []string
	if _, err := os.Stat(s.Path("enabled/" + unit)); err == nil {
		state = append(state, "enabled")
	}
	if data, err := fs.ReadFile(os.DirFS(s.Path("active")), unit); err == nil {
		state = append(state, strings.TrimSpace(string(data)))
	}
	return strings.Join(state, " ")
}

// Calls returns the changes asked of systemctl since the last call, such as
// "enable demo.service".
func (s Systemctl) Calls() []string {
	data, _ := fs.ReadFile(os.DirFS(s.dir), "log")
	_ = os.Remove(s.Path("log"))
	return strings.FieldsFunc(string(data), func(r rune) bool { return r == '\n' })
}
