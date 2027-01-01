// Command fakewinget is a native fake winget executable used by Windows
// contract tests so they run without /bin/sh and exercise real 32-bit HRESULT
// exit codes.
package main

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strconv"
)

type callRecord struct {
	Args []string `json:"args"`
}

type scriptedResponse struct {
	Args     []string `json:"args"`
	ExitCode uint32   `json:"exit_code"`
	Stdout   string   `json:"stdout,omitempty"`
	Stderr   string   `json:"stderr,omitempty"`
}

func main() {
	args := os.Args[1:]
	if logPath := os.Getenv("DEVEX_FAKE_WINGET_LOG"); logPath != "" {
		line, err := json.Marshal(callRecord{Args: args})
		if err != nil {
			fmt.Fprintf(os.Stderr, "fakewinget: marshal call: %v\n", err)
			os.Exit(1)
		}
		f, err := os.OpenFile(logPath, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
		if err != nil {
			fmt.Fprintf(os.Stderr, "fakewinget: open log: %v\n", err)
			os.Exit(1)
		}
		_, writeErr := f.Write(append(line, '\n'))
		closeErr := f.Close()
		if writeErr != nil || closeErr != nil {
			fmt.Fprintf(os.Stderr, "fakewinget: write log: %v / %v\n", writeErr, closeErr)
			os.Exit(1)
		}
	}

	// A successful change can alter the inventory the next vswhere call sees.
	if dir := os.Getenv("DEVEX_FAKE_STUDIO"); dir != "" {
		if err := studioCall(dir); err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
	}
	respPath := os.Getenv("DEVEX_FAKE_WINGET_RESPONSES")
	if respPath == "" {
		return
	}
	data, err := os.ReadFile(respPath)
	if err != nil {
		if os.IsNotExist(err) {
			return
		}
		fmt.Fprintf(os.Stderr, "fakewinget: read responses: %v\n", err)
		os.Exit(1)
	}
	var responses []scriptedResponse
	if err := json.Unmarshal(data, &responses); err != nil {
		fmt.Fprintf(os.Stderr, "fakewinget: decode responses: %v\n", err)
		os.Exit(1)
	}
	for _, resp := range responses {
		if equalArgs(resp.Args, args) {
			if resp.Stdout != "" {
				_, _ = os.Stdout.WriteString(resp.Stdout)
			}
			if resp.Stderr != "" {
				_, _ = os.Stderr.WriteString(resp.Stderr)
			}
			os.Exit(int(resp.ExitCode))
		}
	}
}

func studioCall(dir string) error {
	root, err := os.OpenRoot(dir)
	if err != nil {
		return err
	}
	defer root.Close()
	switch filepath.Base(os.Args[0]) {
	case "vswhere.exe":
		if _, err := root.Stat("changed"); err == nil {
			if os.Getenv("DEVEX_FAKE_AFTER_FAILURE") == "1" {
				return fmt.Errorf("simulated vswhere failure")
			}
			if _, err := root.Stat("config.json"); err == nil {
				fmt.Print(os.Getenv("DEVEX_FAKE_AFTER_CONFIG"))
			} else {
				fmt.Print(os.Getenv("DEVEX_FAKE_AFTER"))
			}
			os.Exit(0)
		}
	case "winget", "winget.exe", "setup.exe":
		if len(os.Args) > 1 && os.Args[1] == "list" {
			return nil
		}
		for _, name := range []string{"setup.exe", "vswhere.exe"} {
			if _, err := root.Stat(name); os.IsNotExist(err) {
				if err := root.Link("fake.exe", name); err != nil {
					return err
				}
			}
		}
		if err := root.WriteFile("changed", nil, 0o600); err != nil {
			return err
		}
		if index := slices.Index(os.Args, "--config"); index > 0 {
			raw, err := os.ReadFile(os.Args[index+1])
			if err != nil {
				return err
			}
			if err := root.WriteFile("config.json", raw, 0o600); err != nil {
				return err
			}
			code, _ := strconv.Atoi(os.Getenv("DEVEX_FAKE_CONFIG_EXIT"))
			os.Exit(code)
		}
	}
	return nil
}

func equalArgs(left, right []string) bool {
	if len(left) != len(right) {
		return false
	}
	for i := range left {
		if left[i] != right[i] {
			return false
		}
	}
	return true
}
