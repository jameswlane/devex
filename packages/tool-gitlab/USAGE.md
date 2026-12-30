# Using tool-gitlab

Run `devex setup --dry-run` to inspect the plan. Use `devex setup` to apply it.

1. `ensure-installed` checks for `glab` after catalog installation.
2. `auth` checks `glab auth status`, then runs `glab auth login` on the terminal
   only when necessary and verifies the result. GitLab CLI manages credentials.
3. `ssh-key` compares the selected public key with account keys before upload.
   The default title is `DevEx`.
4. `setup-git` configures the HTTPS helper chain with `!glab auth git-credential` for each signed-in host.

`auth`, `auth-status` and `setup-git` act on every host in the `hosts` setting.
`ssh-key` uploads to one host per run, so it needs exactly one there. All four
refuse a host name that isn't the only one configured, so to work on another
host, set `hosts`. `ensure-installed` takes no names.

Unattended setup uses `auth-status` alone to check sign-in. If a host needs
a login, run `glab auth login --hostname HOST` and repeat setup.

Use the reported `devex undo` command while signed in. It removes keys added
by that run and restores unchanged Git helper entries. Undo restores the whole
helper chain or leaves it unchanged. If it fails because Git's config file is
locked, run the same undo command again. Setup refuses to save arbitrary helper
scripts that could contain credentials. Local keys remain. To sign out, run
`glab auth logout --hostname HOST`.

## Running under sudo

Every command runs as the user who ran `sudo`, so `glab` uses that user's
sign-in and Git writes that user's configuration. Variables kept with
`sudo -E`, such as `GITLAB_TOKEN` and proxy settings, still apply. Root without
`SUDO_USER` keeps its own sign-in and configuration.
