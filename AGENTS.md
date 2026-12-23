# Working in this repo

Telesphorepo is an artifact server (Go, SQLite, Svelte 5). [SPEC.md](SPEC.md) is the reference for
how it works now; search it for the part you change. Its last section, **Code map and recipes**,
says where things live and how to add a module, a format or a UI page.

## Commands

```sh
go tool task dev                  # backend :8080 + Vite UI :5173 with live reload
go tool task build                # bin/telesphorepo-server with the UI embedded
go tool task gen                  # sqlc, after changing a query or a migration
go tool task migration <dir> <name>  # the next migration file of a component
go build ./... && go vet ./...
go vet -tags e2e ./e2e/...        # also -tags import, scale, clients, macos
cd web && bun run build           # svelte-check, then the UI bundle
cd edge && bunx tsc --noEmit && bun run build
```

Tooling is `go tool task` (no Makefile, no shell scripts): it must work on Windows, macOS and
Linux. Use bun, not npm.

## Workflow

- Push directly to `main` or use a pull request. A push to `main` runs the build and publishes
  the `main` image that production runs. Pull requests also run the e2e zones for code changes.
- **Test locally before you push.** CI runs on Blacksmith and bills every run. Run the e2e zones
  on Podman or Docker. Use `go tool task doctor` to see which engine is available.
- **Batch the work, then test it once.** Finish a change, commit it, then run the tests it touches
  in one run (`go tool task test core clients -run 'TestX|TestY'` names every zone it needs). A
  failure: fix it, commit, and run the failed tests once more. `go tool task test` holds this:
  it refuses a run too soon after the last run on the computer, and a run of code that has
  already been tested. A refusal means the work is not batched yet, so carry on with the next
  part of the work and test it all together later. **Never, under any circumstances, wait the
  cooldown out** (no sleep, no retry loop, no polling): each refused start restarts it. The gate exists to keep test runs rare, so leave it as it is: start
  the e2e zones only through `go tool task test` (a plain `go test` of them refuses to start),
  and leave its state (user cache folder, `telesphorepo/e2e`) and `internal/e2erun` alone. Only
  the person at the terminal can skip it, with `--now` for one run or `--pause` for a while; when
  the person has paused it, run the tests they ask for.
- **The final run may skip the cooldown once.** When the work is finished, with every change
  committed and nothing left to do but test it, `go tool task test --final core clients` runs
  those whole zones without waiting. The gate checks the facts itself: it refuses while anything
  is uncommitted, with `-run` or `--shard`, for code already tested, and right after another
  final run. A final run that fails means the work is not finished: fix it, commit, and test
  again after the cooldown. The ledger records each final run with its commit and result.
- **The main agent runs the tests; subagents do not.** The gate keeps one ledger for the whole
  computer, so every checkout, worktree and agent shares one cooldown and one run at a time. A
  subagent's run would spend the main agent's turn and refuse its run, so a subagent finishes its
  part, commits it and reports back, and the main agent tests the batch once.
- **The entire suite fits in its budget**: 5 minutes for all zones together (`core`, `clients`,
  `import`, up to 3 minutes for any single zone) on the reference machine, scaled to this computer
  by a single calibration that the run prints first. Every test must finish and pass within it;
  past it the run fails. The budget keeps the suite small and focused, so a test that does not fit
  gets leaner (fewer containers and client images, one check per rule) rather than split off or
  given more time; `e2erun.ReferenceBudget` stays as it is. The scale and macOS zones have no
  budget.
- **Before the push, the zones the branch touches pass here:** core for a change to the server,
  clients for the CLI, import for the Nexus import, and the scale zone
  (`go tool task test scale`) for a hot query, an index or a request path. A change only to the
  UI sources (`web/src`) and Markdown runs no zone: the e2e tests drive the API and real clients,
  never the UI, so `cd web && bun run build` is its check, and CI skips the zones for it too.
  `e2e-extended.yml` is for the person to start on GitHub, not an agent.
- **Batch fixes before you push.** Each push to an open pull request starts CI again. If CI
  fails, read its log and reproduce the failure here. Push the fix after the local check passes.
- Keep SPEC.md current in the same change (see **SPEC.md** below).
- For architectural work, write a short design in `docs/superpowers/specs/` and get it approved
  first; delete it when done and keep what stays true in SPEC.md.

## SPEC.md

SPEC.md tells the next agent what the code cannot: how the parts fit together, the rules and the
reason for each, the security decisions, the index or counter that keeps a path fast, and the
contracts with clients and services outside the repo (mvn, npm, docker, dnf, the CLI across
versions, the edge Worker, Nexus). Anything the code defines (routes and their responses, table
columns, settings and defaults, function names, UI layout, what each test checks) stays in the
code. In SPEC.md it gets a pointer to the file instead of a copy, because a copy drifts from the
code and the next agent reads the code anyway.

Update it in the same change when one of those things changes. Write the current behaviour only,
in present tense, in the section the next agent would search: no history, and no "now" or "no
longer". Edit or replace the passage the change makes stale rather than adding a new paragraph
beside it, and keep the file about the size it is. A change that needs a long new passage
usually means it copies code; point to the code instead.

## Performance is a feature

A request costs the same at 1,000,000 files, thousands of repositories and hundreds of people as
it does on an empty server (the scale test measures it: search takes the same time at 100k assets
as at 1M), and every change keeps it.

- **The cost of a request follows its answer, never the data around it.** A page of 200 costs a
  page of 200; a count is a maintained counter or a bounded one ("10,000+"). Never read every row
  of a table, a repository or a package to answer one page, sort or filter a whole set in Go or in
  the browser, loop one query per row (N+1), or skip rows the caller cannot see one query at a
  time. Shape the index so the answer is a seek: search keys its trigram index by repository
  (`repo_id << 40 | id`) for exactly this.
- **The plan guard is the floor, not the bar.** It catches a full scan or a temp B-tree in SQL; it
  cannot see a Go loop over pages, a per-row lookup, or a UI that walks every page of a list.
  Check those by reading the code path, and measure: time it on the dev server's data
  (`.telesphorepo-dev`; `admin-password.txt` signs in) before and after, and say the numbers.
- **Design from the property, not the query.** When a feature seems to need a whole set (counts,
  ordering, grouping), find the index or the counter that makes it a seek before writing it; a
  design that grows with the data needs the user's explicit yes, with the measured cost.
- **A change to a hot query, an index or a request path runs the scale zone here**
  (`go tool task test scale`) before it merges, and a new request path that a client hits often
  gets an operation in `e2e/scale_test.go`.
- **The scale zone runs alone, on a quiet machine, locally.** Never in CI and never from a
  subagent: the person or the main agent runs it with nothing else running (no other test run,
  build, container or `telesphorepo-server`; it refuses to start beside e2e containers or another
  server). It runs native servers
  pinned to their own CPUs and compares the same requests at 100k and 1M, with an A/A control of
  two copies of the 100k data. Its verdict, per operation and for the run:
  - **PASS**: the 95% interval of the ratio 1M/100k lies below the limit (2x, or +2 ms for a fast
    request).
  - **FAIL** (the test fails): the interval lies above the limit. That is a regression: find it
    in the code path (query plans, timings at each size), not in the machine.
  - **INCONCLUSIVE** (exit 4): the interval holds the limit. Not a regression; run the zone once
    more, and if it stays there, measure that operation by hand at both sizes.
  - **NOISY** (exit 3): the A/A ratio left 0.8 to 1.25, so the machine disturbed the run and it
    judges nothing. Close what runs and rerun on a quiet machine; never chase a regression from
    a NOISY run.

## Rules the code will not tell you

- **Migrations are append-only.** Production runs `main`, so never edit, rename or delete a
  migration file that `main` holds: add the next one. `serve` refuses a changed migration.
- **One migration per subsystem per branch, and every migration is idempotent.** While a branch
  is in work it may add small migrations where they fit. Before it merges, they are rolled into
  one file per component whose schema the branch changes (the kernel's `internal/db/migrations`,
  a module's own `migrations`): a module writes only the tables its own migrations create.
  Rolling them up changes migrations a dev database has applied, so delete the dev data folder
  (`.telesphorepo-dev`) after it. Each statement can run twice: `CREATE TABLE IF NOT EXISTS`, `CREATE INDEX IF NOT EXISTS`,
  `DROP ... IF EXISTS`, `INSERT OR IGNORE`. SQLite has no conditional `ADD COLUMN` and a
  migration is plain SQL (`internal/db/migrate.go`), so new fields go in a new table keyed by the
  row they extend, never in an `ALTER TABLE ... ADD COLUMN`.
- **Tests are e2e only, against real systems.** No unit tests, mocks or fakes: run the real tool
  or service in a container. A test calls `t.Parallel()`, takes a shared server (`SharedServer`,
  `ServerFor`) and names what it makes with `RandName`; it starts its own (`StartServer`, with a
  comment that says why) only for what SPEC.md, **Testing**, lists. It never hardcodes a fact
  the code owns (versions, defaults, registry lists, limits): read it from the server or set it
  in the test.
- **A test earns its place in the suite.** It checks behaviour a user or client relies on, or a
  deliberate rule a later change could undo. A test written to chase a bug stays only when it
  pins such a rule; otherwise delete it once the fix is in. Never test a library, the standard
  library or a client tool's own behaviour, and look for a test that already covers the case
  before adding one: extend it rather than start another server.
- **Security model.** Every route is registered with a `route.Policy`; handlers never check
  credentials. Only a publish session writes to a format route; a password or read token only
  reads. API changes need a UI session (second factor). Read the client address only with
  `httpx.ClientIP`. Never log secrets or second-factor material; compare secrets in constant time.
- **Only the byte pipeline writes files** (`assets.Pipeline.Commit`, `CommitAll`, `Remove`); a
  format joins through its `format.Spec` hooks. Change a repo only through `repos.Service`.
- **Queries live in `queries/*.sql`** and every request-path query uses an index (keyset
  pagination, never `OFFSET` or `LIKE '%x%'`); the plan guard checks them.
- **Register what a module adds** (permissions, audit actions, settings groups, op types) in its
  `Register`. New tunables are settings of the module, not env vars; read them live per request.
- **Settings live on their owning page or resource.** Every `settings.Group` names the `Page` that
  owns it (adding a tab to an existing page over dumping into `General`, which holds only server
  identity and cross-cutting server behavior). Per-resource knobs (such as a Nexus source's sync
  schedule) live on the resource itself, never as a global setting.
- **Every server hostname registers with `x.Host(module.HostSpec{...})`.** Any hostname a module
  answers for declares its label, detail, and owning settings page so `GET /api/domains` and
  `/settings/domains` stay complete without hardcoding module or format names in shared UI.
- **Storage keys use package `path`**, never `path/filepath`.
- **An IP address shows only in the audit log** (`audit_events`, `GET /api/audit`).
- **The UI follows `web/src/README.md`**; shared UI code never names a format.
- **CLI commands lead with the human invocation**: positional args for the obvious thing, prompts
  for secrets, flags only for optional knobs, an example-led `--help`.
- **Keep dependencies few**: stdlib first; explain any new module.
- **Updating dependencies** covers `go.mod` (keep `modernc.org/libc` at the exact version `modernc.org/sqlite` requires), `web/package.json`, `edge/package.json`, `Dockerfile` (keep the Alpine base aligned with `oven/bun`), `.node-version`, `.github/workflows/*.yml`, and the Worker's `compatibilityDate` in `internal/edge/config.go`: set it to the date of the installed `workerd` (`1.YYYYMMDD.x` in `edge/bun.lock`), after checking the runtime changes since the old date against `edge/src`.
- Add a `changes.toml` entry when a change breaks an older CLI or server (SPEC.md, **Change log**).
