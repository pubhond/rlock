# 🧪 Local mutation testing after EC2

The optional helper runs tests through `rlock run -target here`. Install it alongside rlock with Python 3.10 or later on your PATH.

```sh
install -d "$HOME/.local/bin"
install -m 755 provisioning/ec2/mutation_cache.py "$HOME/.local/bin/rlock-mutations"
```

## Run a diff

From the application checkout, use its actual base branch. The Go command runs in `api/` when it has a Go module, otherwise at the top level. The web command requires the project's `web/scripts/mutate-changed.ts` planner, installed dependencies, generated files and public test settings.

```sh
rlock-mutations status
rlock-mutations go --diff origin/main ./internal/config
rlock-mutations web origin/main --plan
rlock-mutations web origin/main --max=1500
```

Use the planner's `--force` option when confirming a new assertion. Direct Vitest and non-incremental Stryker runs remain independent. A planner that only examines production changes can skip a test-only edit. Replay that mutant explicitly.

## Bring back a completed part

Use [collect](jobs.md) and inspect the part's exit code and report before importing. Only use trusted reports from the same project and build configuration. Reports include source code. Keep them private.

```sh
rlock-mutations import-web path/to/mutation.json
rlock-mutations import-go path/to/report.json BATCH_ID PART_NAME SOURCE_REVISION
```

Imports and status checks are local. A private watcher can also call `publish` with the verified Stryker report and the worker's settings hashes, or `archive` with the verified Gremlins report and its provenance. Only publish after matching the planned source, tests and mutant inventory. Keep worker addresses, credentials, projects and routing rules out of the repository.

## Cache behaviour

- The helper isolates repositories by the SHA-256 of the absolute Git common directory. Worktrees share the imported data in `~/.cache/rlock/mutations/`. Run `rlock-mutations status` to find the path.
- The web importer checks local source and test contents. It writes one StrykerJS 10.3.0 report fragment per source under `stryker/<environment>/<source-hash>.json`. The environment hash covers the lockfile and runner settings in `web_settings`. The source hash identifies the web-relative filename. Only kills linked to located tests are eligible. Static mutants run with an explicit test-file filter are omitted.
- A compatible planner selects the fragments for the diff, matches current tests and passes a working copy to Stryker with `--incremental --incrementalFile`. Stryker checks changed ranges and current coverage. The fragments are inputs for the planner. Installing the helper alone does not change direct Stryker runs.
- Go reports and revisions live under `gremlins/ec2/` for lookup. The Go command uses Gremlins' native verdict and test-map caches in `gremlins/local/`, scoped by its version and platform. The first run on this machine warms them. Linux [worker checkpoints](gremlins/README.md) stay on the worker. Use `--cache-salt` when an external fixture or dependency changes outside Gremlins' view.
