# GitLab setup

Choose `gitlab` for the `vcs-host` role in `devex setup` to use this plugin.
Its manifest requires the [**GitLab CLI** catalog entry](../../apps/cli/config/applications/development/gitlab-cli.yaml).
Setup installs it through the selected platform channel and verifies that
`glab` is on PATH.

```yaml
stack:
  vcs-host: gitlab
plugins:
  tool-gitlab:
    hosts: [gitlab.com, gitlab.example.org]
    git_protocol: ssh
    ssh_key_title: Work laptop
```

Omit `hosts` to use only `gitlab.com`. New logins default to HTTPS.
On Linux you can select or generate an SSH key during setup. Each host
receives the same selected public key unless it already has that key.

[Usage and undo](USAGE.md)
