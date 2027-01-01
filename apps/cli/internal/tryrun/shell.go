package tryrun

import (
	"path"
	"regexp"
	"strings"

	"mvdan.cc/sh/v3/syntax"
)

type command struct {
	match  *regexp.Regexp
	reason string
}

var commands = []command{
	{regexp.MustCompile(`\b(systemctl|systemd-run|service|loginctl|rc-service|rc-update|update-rc\.d|chkconfig|invoke-rc\.d)\b`), serviceReason},
	{regexp.MustCompile(`\b(chsh|usermod|gpasswd|newgrp|groupadd|groupmod|addgroup|useradd|adduser)\b`), "login shell or groups: no login session in a container"},
	{regexp.MustCompile(`\b(gsettings|dconf|kwriteconfig\w*|xdg-settings|gnome-extensions|plasmashell|xrandr)\b`), desktopReason},
	{regexp.MustCompile(`\b(xdg-open|gnome-open|kde-open\w*|gtk-launch)\b`), "no display in a container"},
	{regexp.MustCompile(`\b(modprobe|insmod|rmmod|sysctl|reboot|shutdown|poweroff|dkms|update-initramfs|nvidia-smi)\b`), "the container shares this computer's kernel"},
	{regexp.MustCompile(`\b(docker|dockerd)(\.sock)?\b`), "no Docker socket in a container"},
}

// unsupported names why shell text can't be tried. It reads the commands and
// not the whole text, because comments and messages mention services as well.
func unsupported(text string) string {
	file, err := syntax.NewParser(syntax.Variant(syntax.LangBash)).Parse(strings.NewReader(text), "")
	if err != nil {
		return mentioned(text)
	}
	found := make([]bool, len(commands))
	syntax.Walk(file, func(node syntax.Node) bool {
		if call, ok := node.(*syntax.CallExpr); ok {
			for _, word := range commandWords(call) {
				whole := !strings.ContainsAny(word, " \t\n")
				for i, c := range commands {
					// A file such as example.service is no call of service.
					found[i] = found[i] || (c.match.FindString(word) == word && word != "" || !whole && c.match.MatchString(word))
				}
			}
		}
		return true
	})
	for i, c := range commands {
		if found[i] {
			return c.reason
		}
	}
	return ""
}

func mentioned(text string) string {
	for _, c := range commands {
		if c.match.MatchString(text) {
			return c.reason
		}
	}
	return ""
}

// commandWords returns the words of a call that can name a command: every plain
// word, since wrappers such as sudo or a variable can come first, and the whole
// text that a nested shell would run.
func commandWords(call *syntax.CallExpr) []string {
	words := make([]string, 0, len(call.Args))
	for _, arg := range call.Args {
		words = append(words, literal(arg))
	}
	if len(words) == 0 {
		return nil
	}
	nested := false
	var names []string
	for i, word := range words {
		name := path.Base(word)
		if strings.Contains(word, "://") && !strings.ContainsAny(word, " \t\n") {
			continue
		}
		switch {
		case i == 0 && (name == "echo" || name == "printf"):
			return nil
		case name == "sysctl" && readsOnly(words[i+1:]):
			return names
		case nested:
			names = append(names, word)
		case !strings.ContainsAny(word, " \t\n"):
			names = append(names, name)
		}
		switch name {
		case "sh", "bash", "dash", "zsh", "su", "runuser", "eval":
			nested = true
		}
	}
	return names
}

// readsOnly is true for a sysctl call that changes no kernel setting. Install
// scripts use it to ask a Mac about its processor.
func readsOnly(args []string) bool {
	for _, arg := range args {
		if strings.Contains(arg, "=") || arg == "--system" || strings.HasPrefix(arg, "--load") || strings.HasPrefix(arg, "--write") {
			return false
		}
		if strings.HasPrefix(arg, "-") && !strings.HasPrefix(arg, "--") && strings.ContainsAny(arg, "wpf") {
			return false
		}
	}
	return true
}

// literal joins the fixed parts of a word. A variable counts as a space, so that
// its neighbors don't merge into the name of a command.
func literal(word *syntax.Word) string {
	var b strings.Builder
	var add func([]syntax.WordPart)
	add = func(parts []syntax.WordPart) {
		for _, part := range parts {
			switch p := part.(type) {
			case *syntax.Lit:
				b.WriteString(p.Value)
			case *syntax.SglQuoted:
				b.WriteString(p.Value)
			case *syntax.DblQuoted:
				add(p.Parts)
			default:
				b.WriteByte(' ')
			}
		}
	}
	add(word.Parts)
	return b.String()
}
