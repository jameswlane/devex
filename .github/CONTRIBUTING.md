## You can find our [contribution guide on our website][contributing]

- Please read it carefully before opening a PR.
- Run `mise run lint:repo` before opening a PR to run the repository-wide checks CI enforces (`gofmt`, `shellcheck`, `yamllint`, Biome, and `arbitre`).
- CI on a pull request from a fork starts after a maintainer approves the run. Each new push may need another approval.
- Changes reach `main` only through a pull request whose `CI Result` check passes.
- In `.github/workflows`, pin every action to a full commit SHA and put its version in a comment, for example `actions/checkout@<sha> # v7.0.1`. GitHub rejects runs that use a tag.
- If you have any questions, you can:
    - [Open an issue][issues]
    - [Create a discussion][discussions]

[contributing]: https://github.com/jameswlane/devex/contributing
[issues]: https://github.com/jameswlane/devex/issues
[discussions]: https://github.com/jameswlane/devex/discussions
