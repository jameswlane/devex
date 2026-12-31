package types

import (
	"slices"
	"strings"
)

// dockerRunSwitches lists every `docker run` long option that takes no value,
// verified against `docker container run` CLI documentation. Any other long
// option takes the following word as its value unless written as `--opt=val`.
var dockerRunSwitches = []string{
	"--detach",
	"--disable-content-trust",
	"--help",
	"--init",
	"--interactive",
	"--no-healthcheck",
	"--oom-kill-disable",
	"--privileged",
	"--publish-all",
	"--quiet",
	"--read-only",
	"--rm",
	"--sig-proxy",
	"--tty",
	"--use-api-socket",
}

// dockerRunShortSwitches lists the single-letter `docker run` options that
// take no value (-d, -i, -P, -q, -t). Note that -h is --hostname and takes a
// value.
const dockerRunShortSwitches = "diPqt"

type dockerRunOption struct {
	name     string
	value    string
	hasValue bool
}

type parsedDockerRun struct {
	options []dockerRunOption
	image   string
	command []string
}

// parseDockerRunWords parses the tokens after `docker run`, separating options
// (including grouped short switches like -dp 80:80, -it, and attached values
// like -p80:80) from the image operand and any container command words that
// follow it. Words after the image are never parsed as options.
func parseDockerRunWords(words []string) parsedDockerRun {
	var parsed parsedDockerRun
	for i := 0; i < len(words); i++ {
		word := words[i]
		if word == "--" {
			if i+1 < len(words) {
				parsed.image = words[i+1]
				if i+2 < len(words) {
					parsed.command = append([]string(nil), words[i+2:]...)
				}
			}
			break
		}
		if !strings.HasPrefix(word, "-") || word == "-" {
			parsed.image = word
			if i+1 < len(words) {
				parsed.command = append([]string(nil), words[i+1:]...)
			}
			break
		}
		if strings.HasPrefix(word, "--") {
			name, value, inline := strings.Cut(word, "=")
			switch {
			case inline:
				parsed.options = append(parsed.options, dockerRunOption{name: name, value: value, hasValue: true})
			case slices.Contains(dockerRunSwitches, name):
				parsed.options = append(parsed.options, dockerRunOption{name: name})
			case i+1 < len(words):
				i++
				parsed.options = append(parsed.options, dockerRunOption{name: name, value: words[i], hasValue: true})
			default:
				parsed.options = append(parsed.options, dockerRunOption{name: name})
			}
			continue
		}

		// Short option or grouped short options (e.g. -d, -it, -dp 80:80, -p80:80, -p=80:80).
		rest := word[1:]
		for j := 0; j < len(rest); j++ {
			flag := "-" + rest[j:j+1]
			if strings.ContainsRune(dockerRunShortSwitches, rune(rest[j])) {
				if j+1 < len(rest) && rest[j+1] == '=' {
					parsed.options = append(parsed.options, dockerRunOption{name: flag, value: rest[j+2:], hasValue: true})
					break
				}
				parsed.options = append(parsed.options, dockerRunOption{name: flag})
				continue
			}
			switch {
			case j+1 < len(rest):
				val := strings.TrimPrefix(rest[j+1:], "=")
				parsed.options = append(parsed.options, dockerRunOption{name: flag, value: val, hasValue: true})
			case i+1 < len(words):
				i++
				parsed.options = append(parsed.options, dockerRunOption{name: flag, value: words[i], hasValue: true})
			default:
				parsed.options = append(parsed.options, dockerRunOption{name: flag})
			}
			break
		}
	}
	return parsed
}

// DockerContainerName returns the --name of a `docker run` install command.
// A --name after the image belongs to the container's command and is ignored.
func DockerContainerName(command string) string {
	split, err := SplitCommand(command)
	if err != nil {
		return ""
	}
	words := split.SourceWords
	if len(words) < 2 || words[0] != "docker" || words[1] != "run" {
		return ""
	}
	parsed := parseDockerRunWords(words[2:])
	name := ""
	for _, opt := range parsed.options {
		if opt.name == "--name" && opt.hasValue {
			name = opt.value
		}
	}
	return name
}
