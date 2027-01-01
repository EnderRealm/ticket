# AGENTS.md

## Task Management
'tk' is a CLI tool on PATH for task management. This project uses tickets to persistently manage all work items. Run 'tk help' for available commands and syntax. Tickets live in the central store (`<central_root>/tickets/<project>/`).

When adding/changing commands or flags, update:
1. The help text in `cmd/root.go`
2. The Usage section in `README.md`

## Architecture

Go binary. Three layers sharing one core library:

- `pkg/ticket/` — Core library (types, store, multistore, format, deps, filter, id, inbox, move)
- `cmd/` — CLI commands via cobra
- `internal/mcp/` — MCP server for AI agent access via `tk serve`

`Store` is the interface; `FileStore` (single project) and `MultiStore` (central store, all projects) implement it. `tk serve` uses `MultiStore` with namespaced IDs (`project/ticket-id`).

Tickets are markdown files with YAML frontmatter. Core YAML fields: `id`, `status`, `deps`, `links`, `created`, `type`, `priority`, `parent`, `tags`.

Statuses: `backlog`, `ready`, `open`, `testing`, `done`, `closed`. `testing` has landed and waits on a person: it satisfies its dependents (`depSatisfied`) and is not finished (`isTerminal`).
Types: `epic`, `feature`, `bug`.

The hierarchy is one level deep and enforced on write: `parent`, when set, must resolve to an epic — in the same project, or in another namespace once the catalog requires `cross-project-parents` — and an epic itself has no parent. Enforcement lives at the central boundary in `pkg/ticket/central.go`: every write (`Create`, `Update`, `Delete`, `Mutate`, `ImportAll`, a move) runs through `central.write`, which takes the exclusive store lock, snapshots the whole store under it and validates the write against that snapshot in `op.validate`, so CLI, MCP and library writes are all covered — do not add a second check at a call site. `ResolveParent` in `pkg/ticket/parent.go` is a read-only preview of the same check, taken without the exclusive lock, for a caller that wants the answer before writing: it canonicalizes `t.Parent` to the resolved epic's qualified ID but writes nothing, and the write itself is judged again under the lock.

Stores written before that rule still load and render; only writing one back is refused. `tk audit` reports the violations so a store can be cleaned first.

## Testing

```bash
# Run all tests
go test ./...

# Run specific package
go test ./pkg/ticket/
go test ./internal/mcp/
```

### MCP testing

MCP tools are tested in-process using the go-sdk's `NewInMemoryTransports`. The test harness in `internal/mcp/mcp_test.go` provides a `testServer(t)` helper that returns a connected `*mcp.ClientSession` backed by a temp directory. Use it to call any MCP tool without stdio:

```go
session := testServer(t)
result, err := session.CallTool(ctx, &mcp.CallToolParams{
    Name:      "ticket_create",
    Arguments: map[string]any{"title": "Test", "type": "feature"},
})
```

Do not replace the installed `tk` binary for testing — this machine runs MCP servers for other agents. Always use the in-process harness for unit tests.

### Dashboard testing

The `TestHostedWeb*` tests in `cmd/` drive the dashboard in a real headless browser against a hosted server. They look for a Chromium-family browser on `PATH`, in the puppeteer cache and in `/Applications`; `TK_TEST_BROWSER=<executable>` names one. With none they skip, or fail when `CI` is set. The driver is `cmd/browser_test.go`.

### Live MCP testing

`.mcp.json` provides a disabled dev server pointing to the locally built `./tk` binary:

- **`tk-dev`** — multi-project mode (`./tk serve`)

To test MCP changes live:
1. `go build -o tk .`
2. In `/mcp`, disable `plugin:forge:tk`, enable `tk-dev`
3. Test via MCP tool calls
4. Swap back when done

## Changelog

When committing notable changes (new commands, flags, bug fixes, behavior changes), update CHANGELOG.md in the same commit:
- Create `## [Unreleased]` section at top if it doesn't exist
- Add bullet points under appropriate heading (Added, Fixed, Changed, Removed)
- Only code changes need logging; docs/workflow changes don't

## Releases & Packaging

### How the version is determined

There is no version constant to bump in source. `cmd/root.go` declares `var Version = "dev"`, and the real value is injected at build time via ldflags from the git tag:

```
-X github.com/EnderRealm/ticket/v8/cmd.Version={{.Version}}
```

GoReleaser sets `{{.Version}}` from the tag being built (`v7.6.0` → `7.6.0`). So **the git tag is the single source of truth for the version** — tagging is what releases. A plain `go build` with no tag reports `dev (<short-sha>[, dirty])` via `debug.ReadBuildInfo`.

### Choosing the version (semver)

Look at the `[Unreleased]` section of CHANGELOG.md against the latest tag:
- New `Added`/`Changed` entries → minor bump (e.g. 7.5.1 → 7.6.0).
- Only `Fixed` → patch bump (e.g. 7.5.0 → 7.5.1).

### Cutting a release

1. Run `go test ./...` — must be green.
2. Rename the `[Unreleased]` heading in CHANGELOG.md to `[X.Y.Z] - YYYY-MM-DD` (today's date). Leave the bullets as-is.
3. Commit: `git commit -am "release: vX.Y.Z"`.
4. Tag and push (commit and tag are pushed separately):

```bash
git tag vX.Y.Z
git push
git push origin vX.Y.Z
```

### What the tag push triggers

The `v*` tag push fires `.github/workflows/release.yml`, which runs `go vet ./...` and `go test ./...` first; a failure in either publishes nothing. It then runs GoReleaser (`release --clean`), pinned to an exact version, which:
- builds `tk` for darwin/linux × amd64/arm64,
- publishes a GitHub release with archives + checksums (release notes use GitHub-native changelog),
- updates the Homebrew formula `ticket` in the `EnderRealm/homebrew-tools` tap.

**A tag also updates the live server.** Within about five minutes of the release being published, a launchd job on the Studio (`deploy/launchd/tk-server-updater.sh`) checks its checksum, installs it as `~/.tk-service/bin/tk` and restarts the tk server behind `tk.enderrealm.com`. It puts the previous binary back, and does not try that release again, if the server does not come up and report the new version. `~/.tk-service/updater.log` says what happened. On the Studio, `deploy/launchd/tk-server-job.sh pause` and `resume` stop and restart updates. README.md, "Releases on the live server", has how to go back by hand. A change under `deploy/launchd` is not installed by a release: run `deploy/launchd/tk-server-job.sh install` there again.

Pushes to `master` without a tag run CI only — no release.
