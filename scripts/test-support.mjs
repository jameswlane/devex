/* eslint-disable security/detect-non-literal-fs-filename -- for Codacy: the tests open paths they build themselves */
// Helpers that let the script tests run on Linux, macOS and Windows.
import { execFileSync } from "node:child_process";
import fs from "node:fs";
import os from "node:os";
import path from "node:path";
import { fileURLToPath } from "node:url";

const windows = process.platform === "win32";
const repo = fileURLToPath(new URL("../", import.meta.url));

/**
 * Finds a POSIX shell. On Windows it returns the one in Git for Windows: that
 * is usually not on PATH, and a bare "bash" there can start WSL instead.
 * @param {"bash" | "sh"} name
 * @returns {string}
 */
export function shell(name) {
	if (!windows) return name;
	let directory = execFileSync("git", ["--exec-path"], {
		encoding: "utf8",
	}).trim();
	while (path.dirname(directory) !== directory) {
		const candidate = path.join(directory, "usr", "bin", `${name}.exe`);
		// nosemgrep: javascript_pathtraversal_rule-non-literal-fs-filename -- the path comes from the tests
		if (fs.existsSync(candidate)) return candidate;
		directory = path.dirname(directory);
	}
	throw new Error(`${name} not found; install Git for Windows`);
}

/**
 * Finds tar. On Windows it returns the system one: the GNU tar that Git Bash
 * puts first on PATH reads "C:" in a path as a remote host.
 * @returns {string}
 */
export function tar() {
	if (!windows) return "tar";
	// biome-ignore lint/suspicious/noUndeclaredEnvVars: Windows sets it; it never changes task output.
	return path.join(process.env.SystemRoot, "System32", "tar.exe");
}

/**
 * Returns a PATH with only the given directories and the system tools.
 * @param {...string} directories
 * @returns {string}
 */
export function isolatedPath(...directories) {
	const system = windows ? [path.dirname(shell("bash"))] : ["/usr/bin", "/bin"];
	return [...directories, ...system].join(path.delimiter);
}

/**
 * Returns the current PATH plus the tools that shell scripts expect.
 * @returns {string}
 */
export function shellPath() {
	if (!windows) return process.env.PATH;
	return [process.env.PATH, path.dirname(shell("bash"))].join(path.delimiter);
}

/**
 * Links a directory. Windows uses a junction, which needs no extra rights.
 * @param {string} target Absolute path.
 * @param {string} link
 */
export function linkDirectory(target, link) {
	// nosemgrep: javascript_pathtraversal_rule-non-literal-fs-filename -- the path comes from the tests
	fs.symlinkSync(target, link, windows ? "junction" : "dir");
}

let launcher;
/**
 * Builds a program that runs the Node script beside it with the same name.
 * Windows can only spawn a bare command name when it is a real .exe.
 * @returns {string}
 */
function windowsLauncher() {
	if (launcher) return launcher;
	const directory = fs.mkdtempSync(path.join(os.tmpdir(), "devex-launcher-"));
	process.on("exit", () =>
		fs.rmSync(directory, { recursive: true, force: true }),
	);
	const source = path.join(directory, "main.go");
	// nosemgrep: javascript_pathtraversal_rule-non-literal-fs-filename -- the path comes from the tests
	fs.writeFileSync(
		source,
		`package main

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"strings"
)

func main() {
	self, err := os.Executable()
	if err == nil {
		args := append([]string{strings.TrimSuffix(self, ".exe")}, os.Args[1:]...)
		cmd := exec.Command(${JSON.stringify(process.execPath)}, args...)
		cmd.Stdin, cmd.Stdout, cmd.Stderr = os.Stdin, os.Stdout, os.Stderr
		err = cmd.Run()
	}
	var exit *exec.ExitError
	if errors.As(err, &exit) {
		os.Exit(exit.ExitCode())
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}
`,
	);
	const output = path.join(directory, "launcher.exe");
	execFileSync("go", ["build", "-o", output, source], {
		// Version managers such as mise pick Go from the repository's config.
		cwd: repo,
		env: { ...process.env, GOOS: "", GOARCH: "", GOFLAGS: "" },
		stdio: ["ignore", "pipe", "pipe"],
	});
	launcher = output;
	return launcher;
}

/**
 * Installs a fake command written as a CommonJS Node script.
 * @param {string} directory Directory the test puts on PATH.
 * @param {string} name Command name, such as "go".
 * @param {string} source Script body without a shebang.
 */
export function fakeNodeCommand(directory, name, source) {
	// nosemgrep: javascript_pathtraversal_rule-non-literal-fs-filename -- the path comes from the tests
	fs.mkdirSync(directory, { recursive: true });
	const file = path.join(directory, name);
	// nosemgrep: javascript_pathtraversal_rule-non-literal-fs-filename -- the path comes from the tests
	fs.writeFileSync(file, `#!/usr/bin/env node\n${source}`, { mode: 0o755 });
	if (windows) fs.copyFileSync(windowsLauncher(), `${file}.exe`);
}
