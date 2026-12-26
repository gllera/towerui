# CLAUDE.md

towerui is the web UI for Tower (towerOS): one Go binary that drives Tower by running Tower's own
commands (`virsh`, `zfs`, `zpool`, `tower-update`…), over SSH from a host of the LAN or locally as
a towerOS module on Tower itself. `docs/SAFETY.md` holds the safety rules and `README.md` the
install and the deploy; this file is what to know before changing the code.

## Commands

    scripts/check.sh                 # the gate: golangci-lint (go vet in it), tests under -race, Tower's userland
    go test ./internal/web -update   # rewrite the golden pages after a markup change
    scripts/test-toweros.sh          # the tower, web and runner tests in BusyBox, in docker
    scripts/capture-real.sh          # record Tower's real output for the replay tests (read it before committing)
    scripts/deploy.sh [--ref TAG] HOST   # gate, build, install on HOST, verify, roll back a build that does not serve
    scripts/test-toweros-module.sh DIR   # the towerOS module under the engine of the towerOS tree DIR, in docker
    CHROME_IMAGE=IMG scripts/shots.sh DIR TAG WIDTH PAGE...   # screenshot the fixture pages in headless Chrome, in docker

Deploying changes what runs against Tower: do it only when asked.

## Layout

- `cmd/towerui`: `serve`, `check` (the read-only smoke test), `hash-password`, `set-password`, `version`.
- `cmd/towerui-capture`: records Tower's real output for the replay tests (`scripts/capture-real.sh`);
  not shipped.
- `internal/config`: `config.toml`, its defaults and the checks that refuse a bad one.
- `internal/runner`: `Runner` runs one argv on Tower, over SSH or locally. `Quote` makes a shell word.
  `internal/runner/runnertest` holds the test fakes (`Fake`, `Replay`, `ReadCalls`).
- `internal/tower`: the reads (`GatherWith` → `State`), their parsers, the argv or script of every
  action, and the VM XML checks (`vmxml.go`, and `vmaccept.go`, the allowlist).
- `internal/policy`: the `Can*` functions. Each decides one action from a `tower.State` and refuses
  with a sentence the page shows.
- `internal/web`: the handlers, the templates, and the two sweeps (relock, share repair).
- `internal/tlscert`: the self-signed certificate of a towerui that serves HTTPS itself.
- `deploy/toweros/towerui`: towerui's towerOS module (local mode on the host); `scripts/toweros-module.sh`
  packages it for a release, pinned to its binary.
- `internal/health`: the host's copy of Tower's `tower-health.report`. `internal/towertest`: fakes (the full scene, and a fresh towerOS with `nvme` alone) and the replay.

## What holds everywhere

- **Nothing is installed on Tower for an action.** An action is a command or a script sent over
  SSH, or run directly in local mode.
- **An action has one frame**, `Server.mutate` (`internal/web/mutate.go`): the in-process action
  lock, a fresh read of Tower, the `policy.Can*` check, the command under Tower's lock
  (`tower.Mutate`, an action function of `internal/tower` that takes it itself, or the job), one
  audit line. Do not run a changing command outside it.
- **Rules fail closed.** A rule that reads a part of the state refuses when that part could not be
  read. A new rule gets a test for the unread case, as in `internal/policy/failclosed_test.go`.
- **A rule lives in three places**: `docs/SAFETY.md` (each rule has an ID, such as `VM-1`), the
  `policy.Can*` function (its `// SAFETY: [VM-1] …` comment names the IDs) and the tests.
  `internal/policy/safety_test.go` checks the IDs, and that each `Can*` function has a row in the
  fail-closed matrix (`failClosedRows`). A new rule takes the next free number of its
  section; an ID is never used again.
- **The shell sent to Tower runs in BusyBox ash with GNU coreutils**, not in this box's dash and GNU
  tools. `scripts/test-toweros.sh` runs the tests there; `check.sh` includes it when docker answers.
- **The pages work without JavaScript**: forms, popovers and, on a page with neither, a meta refresh
  in a `<noscript>` (it would empty a field and close a panel). Two scripts add to them and nothing
  may depend on either: `static/busy.js` (a tap shows at once that it was taken, and a form is sent
  once) and `static/refresh.js` (a page that refreshes itself does it without a reload). The CSP allows only same-origin assets, so no inline script or handler, and a
  POST from another origin is refused (`http.CrossOriginProtection`), so no GET route may change
  anything.
- **When Tower goes down it stops the towerui that runs on it at once**, so what the user must read
  after a Restart or Power off is the POST's own answer (`mutation.Done`), not a redirect's page.
- **What a VM was asked is towerui's own memory** (`internal/web/progress.go`): libvirt reports a VM
  as running until its guest is off. It is lost with the process, and nothing is decided on it.
- **Static files are served under a versioned path** (`{{asset "style.css"}}`), because Cloudflare
  caches them at its edge: never link one by a bare path.

## Tests

- The web tests run every handler through a guard runner (`internal/web/guard_test.go`): a command
  under Tower's lock while the action lock is free, or a command outside Tower's lock that is not
  on its read list, fails the test. A new read command goes on that list.
- Every POST route but `/logout` has a row in `postRoutes` (`internal/web/routes_test.go`).
- The pages are compared with golden files in `internal/web/testdata/pages`.
- The replay tests gather and render from `internal/tower/testdata/real/calls.json`, Tower's real
  output. It holds account names, share names and smb.conf text.

## Testing against the real Tower

Production takes only a Cloudflare Access login, so curl cannot sign in. For an end-to-end test,
start a second instance from a temp directory on a host with SSH to Tower: an `[ssh]` block for
Tower, `[access] enabled = false`, `[password] enabled = true` with a hash from
`towerui hash-password`, `[zfs] auto_lock = false` and `[shares] repair = false` (production's
sweeps already run), a free port, and its own `TOWERUI_COOKIE_SECRET`. Sign in with `POST /login`
(`password=…`) and keep the cookie; a request from curl carries no `Origin`, so the cross-origin
check lets it through. Tower's lock serialises the two instances. Use throwaway VMs and datasets,
then stop the instance and delete its directory.

## Commits

The subject is `area: what changed` in 72 characters at most, with the areas the log uses (`web`,
`tower`, `policy`, `runner`, `scripts`, `deploy`, `docs`). The why and the details go in the body.
