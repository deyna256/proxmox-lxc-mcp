# Contributing to proxmox-lxc-mcp

Use plain English. Keep each change focused on one observable outcome.
Check the [specification](SPEC.md) and [release scope](ROADMAP.md) first.
Separate proposals from agreed behaviour and shipped features.

## Issues

Search existing issues first. Use a short title and the [issue template](.github/ISSUE_TEMPLATE/issue.md).
Explain the problem, who it affects and how to verify the fix. Include a small,
sanitized reproduction for bugs. Never publish credentials or private cluster data.

Choose one type label. If you cannot apply labels, a maintainer will do it.

| Type | Use for |
| --- | --- |
| `bug` | Behaviour that violates the contract |
| `feature` | A new capability or change in behaviour |
| `maintenance` | Refactoring, dependency updates or cleanup |
| `docs` | Documentation only |
| `question` | A request for clarification |

Add `ci` for automation and developer tooling, `dependencies` for dependency
updates or `good first issue` for a small, self-contained task. Use GitHub's
close reasons for duplicates and declined work.

## Branches and commits

Branch from an up-to-date `main`. Use the issue number alone as the branch
name. For work without an issue, use a short descriptive name and omit the
number from commits.

```sh
git switch -c 42
git diff --cached
git commit -m '#42: report pending memory changes'
```

Start the description with an action. Keep the message to one line. Put
context in the issue or pull request. Omit attribution banners, generated-by
notes, commit bodies and trailers. Keep local experiments in ignored
`.local/`. Published documentation must stand on its own.

## Go and tests

- Start with a failing behaviour test. Make it pass, then simplify.
  For a bug, reproduce the failure before changing the implementation.
- Give each package a clear responsibility. Return concrete types from
  constructors. Define small interfaces where callers need them. Avoid
  catch-all utilities and abstractions with no current use.
- Use explicit types when mixing identifiers or units could change the
  wrong resource. Validate external input at the boundary. Keep policy
  decisions independent of MCP and generated API types.
- Pass context through network calls. Bound waits and concurrency. Keep
  locks out of network calls. Wrap errors with useful, sanitized context.
- Test decisions with table-driven cases and API behaviour with
  `httptest`. Cover denial before a write, partial success, timeouts and
  ambiguous targets. Exercise the wire contract with an MCP client.
- Keep live tests opt-in on disposable resources. Never expose cluster
  credentials to code from an untrusted pull request.

## Validation and review

For documentation, run `git diff --cached --check`, follow changed links,
parse examples and check them against the contracts.

Use Go 1.27.5 or later and [just](https://github.com/casey/just).
Run `just ci` for the same checks as GitHub Actions. No cluster is required.

| Command | Purpose |
| --- | --- |
| `just build` | Build the executable in `bin/` |
| `just format` | Format Go code. Add `--check` to check only. |
| `just deps` | Tidy and verify modules. Add `--check` to check only. |
| `just lint` | Run Go vet |
| `just test-unit` | Run fast tests |
| `just test-integration` | Check stdio and discovery against a local HTTPS fixture |
| `just test` | Run offline tests |
| `just test-live` | Run the [disposable Proxmox test](docs/live.md) |

Use `go test -race ./...` for concurrent code.

Use the [pull request template](.github/pull_request_template.md). Describe
the outcome, link the issue with `Closes #42` when appropriate and report
checks run, results and gaps. Update the contract alongside behaviour changes.

Review the diff and relevant tests. Put blockers inline at the affected
line with the consequence and a suggested fix or test. Mark optional comments
with `Nit:` and requests for clarification with `Question:`. Summarize
blocking findings, optional suggestions and checks performed. Recheck fixes
on the latest commit. Maintainers merge after review and required checks pass.

## License

By contributing, you agree to offer your contribution under both the
[MIT](LICENSE-MIT) and [Apache 2.0](LICENSE-APACHE) licenses so recipients
can choose either one.
