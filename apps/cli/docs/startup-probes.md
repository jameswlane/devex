# Startup and diagnostic probes

Help (`--help`, `help <command>`), version (`--version`), completion script
commands and Cobra's `__complete` / `__completeNoDesc` routes construct the
command tree without starting the runtime. They launch no subprocesses and
need no installed tools, database, or settings files.

Logging reads runtime information, environment variables and `/etc/os-release`.
It no longer runs `uname` or inventories tool versions, including in debug mode.
Dependency availability and installer registration use PATH lookups, not version
execution. Runtime commands check `PATH` for `git` and `unzip` on Linux and
macOS, and `git` on Windows, and stop with an install hint when any are missing.
Help, version, completion, and the read-only MCP server skip this check. `curl`
is not checked at startup because install plans install it when something needs
it.

Operation-specific commands (package queries, installation, desktop discovery,
plugin execution and hooks) still run when their operation needs them. The runtime platform detector
uses PATH to discover package managers; on Linux it may use `pgrep` for desktop
fallback (5 seconds per process check), and on macOS/Windows it queries OS
versions (10/15 seconds). None of these runtime queries runs for presentation
routes.
