package main

import (
	"context"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"path/filepath"
	"strings"
	"unicode/utf8"

	sdk "github.com/jameswlane/devex/packages/plugin-sdk"
	"github.com/jameswlane/devex/packages/plugin-sdk/settingsfile"
)

func systemSetting(file string) (string, error) {
	for _, base := range xdgDirs("XDG_CONFIG_DIRS", "/etc/xdg") {
		data, err := readText(filepath.Join(base, file))
		if !errors.Is(err, fs.ErrNotExist) {
			return data, err
		}
	}
	return "", fs.ErrNotExist
}

func checkOpenbox() error {
	if wayland() {
		return errors.New("configure Openbox in an LXQt X11 session. Wayland uses a compositor instead")
	}
	if !sdk.CommandExists("openbox") {
		return errors.New("openbox is not installed")
	}
	data, err := readText(configPath(sessionFile))
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	wm := iniValue(data, "General", "window_manager")
	if wm == "" {
		data, err = systemSetting(sessionFile)
		if err != nil && !errors.Is(err, fs.ErrNotExist) {
			return err
		}
		wm = iniValue(data, "General", "window_manager")
	}
	if wm != "" && filepath.Base(wm) != "openbox" {
		return fmt.Errorf("LXQt window_manager is %q, expected openbox", wm)
	}
	return nil
}

func (p *LXQtPlugin) handleConfigureOpenbox(_ context.Context, cc *sdk.CommandContext, _ []LXQtItem, _ LXQtSettings) ([]sdk.Result, error) {
	if err := p.requireLXQt(); err != nil {
		return nil, err
	}
	if err := checkOpenbox(); err != nil {
		return nil, err
	}
	if cc.Options.DryRun {
		return planned("configure-openbox", configPath(rcFile)), nil
	}
	changes, err := configureOpenbox()
	if err != nil {
		return nil, fmt.Errorf("failed to configure Openbox: %w", err)
	}
	fmt.Println("✓ Configured Openbox window manager")
	if len(changes) > 0 {
		fmt.Println("To reload Openbox, run openbox --reconfigure")
	}
	return []sdk.Result{{Item: "configure-openbox", Status: settingsfile.Status(changes), Changes: changes}}, nil
}

func configureOpenbox() ([]sdk.Change, error) {
	path := configPath(rcFile)
	original, err := readText(path)
	source := original
	if errors.Is(err, fs.ErrNotExist) {
		source, err = systemSetting(rcFile)
		if errors.Is(err, fs.ErrNotExist) {
			source, err = rcConfig, nil
		}
	}
	if err != nil {
		return nil, err
	}
	root, err := parseRC(source)
	if err != nil {
		return nil, fmt.Errorf("invalid Openbox rc.xml: %w", err)
	}
	defaults, err := parseRC(rcConfig)
	if err != nil {
		return nil, err
	}
	merged := source[:root.start] + root.merge(source, defaults) + source[root.end:]
	var conflict bool
	changes, err := editFile(rcFile, func(current string) string {
		conflict = current != original
		if conflict {
			return current
		}
		return merged
	})
	if conflict {
		return nil, errors.New("rc.xml changed while configuring Openbox")
	}
	return changes, err
}

// Keep offsets into the original document. Re-encoding the XML would change
// namespace prefixes, comments, entity references and whitespace.
type element struct {
	name                    string
	start, body, close, end int64
	children                []*element
	text                    []span
}

type span struct{ start, end int64 }

func parseRC(data string) (*element, error) {
	if !utf8.ValidString(data) {
		return nil, errors.New("only UTF-8 encoding is supported")
	}
	decoder := xml.NewDecoder(strings.NewReader(data))
	decoder.CharsetReader = func(charset string, _ io.Reader) (io.Reader, error) {
		return nil, fmt.Errorf("only UTF-8 encoding is supported, found %s", charset)
	}
	document := &element{}
	stack := []*element{document}
	for {
		start := decoder.InputOffset()
		token, err := decoder.Token()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return nil, err
		}
		parent := stack[len(stack)-1]
		switch t := token.(type) {
		case xml.Directive:
			if strings.HasPrefix(string(t), "DOCTYPE") && strings.Contains(string(t), "<!ENTITY") {
				return nil, errors.New("custom DOCTYPE entities are not supported")
			}
		case xml.StartElement:
			child, err := newElement(t, start, decoder.InputOffset())
			if err != nil {
				return nil, err
			}
			parent.children = append(parent.children, child)
			stack = append(stack, child)
		case xml.EndElement:
			parent.close, parent.end = start, decoder.InputOffset()
			stack = stack[:len(stack)-1]
		case xml.CharData:
			if strings.TrimSpace(string(t)) != "" {
				parent.text = append(parent.text, span{start, decoder.InputOffset()})
			}
		}
	}
	if len(document.text) != 0 || len(document.children) != 1 || document.children[0].name != "openbox_config" {
		return nil, errors.New("expected a single openbox_config element")
	}
	return document.children[0], nil
}

func newElement(t xml.StartElement, start, body int64) (*element, error) {
	if strings.HasSuffix(t.Name.Space, ".w3.org/2001/XInclude") || strings.HasSuffix(t.Name.Space, ".w3.org/2003/XInclude") {
		return nil, errors.New("XInclude elements are not supported")
	}
	child := &element{name: t.Name.Local, start: start, body: body}
	seen := map[xml.Name]bool{}
	for _, attr := range t.Attr {
		if seen[attr.Name] {
			return nil, fmt.Errorf("duplicate attribute %s", attr.Name.Local)
		}
		seen[attr.Name] = true
		if child.name == "font" && attr.Name.Local == "place" {
			child.name += ":" + strings.ToLower(strings.TrimSpace(attr.Value))
		}
	}
	return child, nil
}

func (e *element) merge(data string, desired *element) string {
	var content strings.Builder
	pos := e.body
	if len(desired.children) == 0 {
		value := rcConfig[desired.body:desired.close]
		for _, s := range e.text {
			content.WriteString(data[pos:s.start])
			old := data[s.start:s.end]
			content.WriteString(strings.Replace(old, strings.TrimSpace(old), value, 1))
			pos = s.end
			value = ""
		}
		content.WriteString(value)
	} else {
		content.WriteString(e.mergeChildren(data, desired))
		pos = e.close
	}
	content.WriteString(data[pos:e.close])
	if e.end == e.body { // A self-closing element.
		name := strings.Fields(data[e.start+1 : e.body-2])[0]
		return data[e.start:e.body-2] + ">" + content.String() + "</" + name + ">"
	}
	return data[e.start:e.body] + content.String() + data[e.close:e.end]
}

func (e *element) mergeChildren(data string, desired *element) string {
	var out strings.Builder
	pos := e.body
	counts := map[string]int{}
	for _, want := range desired.children {
		counts[want.name]++
	}
	seen := map[*element]bool{}
	for _, child := range e.children {
		for _, want := range desired.children {
			if child.name != want.name || counts[want.name] > 1 && seen[want] {
				continue
			}
			out.WriteString(data[pos:child.start])
			out.WriteString(child.merge(data, want))
			pos = child.end
			seen[want] = true
			break
		}
	}
	out.WriteString(data[pos:e.close])
	for _, want := range desired.children {
		if !seen[want] {
			out.WriteString("\n" + rcConfig[want.start:want.end] + "\n")
		}
	}
	return out.String()
}

const rcConfig = `<?xml version="1.0" encoding="UTF-8"?>
<openbox_config xmlns="http://openbox.org/3.4/rc" xmlns:xi="http://www.w3.org/2001/XInclude">
  <resistance>
    <strength>10</strength>
    <screen_edge_strength>20</screen_edge_strength>
  </resistance>
  <focus>
    <focusNew>yes</focusNew>
    <followMouse>no</followMouse>
    <focusLast>yes</focusLast>
    <underMouse>no</underMouse>
    <focusDelay>200</focusDelay>
    <raiseOnFocus>no</raiseOnFocus>
  </focus>
  <placement>
    <policy>Smart</policy>
    <center>yes</center>
    <monitor>Primary</monitor>
    <primaryMonitor>1</primaryMonitor>
  </placement>
  <theme>
    <name>Clearlooks</name>
    <titleLayout>NLIMC</titleLayout>
    <keepBorder>yes</keepBorder>
    <animateIconify>yes</animateIconify>
    <font place="ActiveWindow">
      <name>sans</name>
      <size>8</size>
      <weight>bold</weight>
      <slant>normal</slant>
    </font>
    <font place="InactiveWindow">
      <name>sans</name>
      <size>8</size>
      <weight>bold</weight>
      <slant>normal</slant>
    </font>
  </theme>
  <desktops>
    <number>4</number>
    <firstdesk>1</firstdesk>
    <names>
      <name>Desktop 1</name>
      <name>Desktop 2</name>
      <name>Desktop 3</name>
      <name>Desktop 4</name>
    </names>
    <popupTime>875</popupTime>
  </desktops>
</openbox_config>`
