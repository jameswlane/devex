// Command fakescoop is a native fake scoop executable for cross-platform
// contract specs without /bin/sh.
package main

import (
	"encoding/json"
	"fmt"
	"os"
	"slices"
)

type callLog struct {
	Args              []string `json:"args"`
	GitTerminalPrompt string   `json:"git_terminal_prompt"`
	GCMInteractive    string   `json:"gcm_interactive"`
}

type scriptEntry struct {
	Args     []string `json:"args"`
	ExitCode int      `json:"exit_code"`
	Stdout   string   `json:"stdout,omitempty"`
	Stderr   string   `json:"stderr,omitempty"`
	Once     bool     `json:"once,omitempty"`
}

func main() {
	dir := os.Getenv("DEVEX_FAKE_SCOOP_DIR")
	if dir == "" {
		return
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		fmt.Fprintf(os.Stderr, "fakescoop: open state dir: %v\n", err)
		os.Exit(1)
	}
	defer func() { _ = root.Close() }()

	args := os.Args[1:]
	if err := appendCall(root, callLog{
		Args:              args,
		GitTerminalPrompt: os.Getenv("GIT_TERMINAL_PROMPT"),
		GCMInteractive:    os.Getenv("GCM_INTERACTIVE"),
	}); err != nil {
		fmt.Fprintf(os.Stderr, "fakescoop: log call: %v\n", err)
		os.Exit(1)
	}

	raw, err := root.ReadFile("script.json")
	if err != nil {
		if os.IsNotExist(err) {
			return
		}
		fmt.Fprintf(os.Stderr, "fakescoop: read script: %v\n", err)
		os.Exit(1)
	}
	var entries []scriptEntry
	if err := json.Unmarshal(raw, &entries); err != nil {
		fmt.Fprintf(os.Stderr, "fakescoop: decode script: %v\n", err)
		os.Exit(1)
	}

	for i, entry := range entries {
		if !slices.Equal(entry.Args, args) {
			continue
		}
		if entry.Once {
			remaining := append(entries[:i:i], entries[i+1:]...)
			encoded, err := json.Marshal(remaining)
			if err != nil {
				fmt.Fprintf(os.Stderr, "fakescoop: encode script: %v\n", err)
				os.Exit(1)
			}
			if err := root.WriteFile("script.json", encoded, 0o600); err != nil {
				fmt.Fprintf(os.Stderr, "fakescoop: update script: %v\n", err)
				os.Exit(1)
			}
		}
		if entry.Stdout != "" {
			_, _ = os.Stdout.WriteString(entry.Stdout)
		}
		if entry.Stderr != "" {
			_, _ = os.Stderr.WriteString(entry.Stderr)
		}
		os.Exit(entry.ExitCode)
	}
}

func appendCall(root *os.Root, rec callLog) error {
	line, err := json.Marshal(rec)
	if err != nil {
		return err
	}
	f, err := root.OpenFile("calls.jsonl", os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		return err
	}
	_, writeErr := f.Write(append(line, '\n'))
	closeErr := f.Close()
	if writeErr != nil {
		return writeErr
	}
	return closeErr
}
