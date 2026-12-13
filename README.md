# towerui

A small, mobile-friendly web UI for **Tower** (towerOS): VM power, making, copying, editing and
deleting VMs, ZFS pools and scrubs, snapshots and rollback, making, unlocking and deleting
datasets, sharing folders over SMB and NFS from the Shares tab, staged towerOS updates, restarting or powering off Tower, and logs. One Go binary; it drives Tower by
running existing commands (`virsh`, `zfs`, `zpool`, `tower-update`…) over SSH, or locally
when started on Tower itself (towerui's towerOS module, for a site with no other host: see
[On a towerOS host](#on-a-toweros-host)). Its actions install nothing on Tower.

towerui is written for towerOS, an Alpine-based image that is not published, and its layout:
the pool `nvme`, with towerOS's state on `nvme/sys` and the VMs under `nvme/vms/<name>`, and the
pool `hdd`, with the replica on `hdd/backups`, the ISOs and the staged towerOS versions. It is
published as it runs on the machine it was written for, and it also manages a towerOS as it first
boots (see [A fresh towerOS](#a-fresh-toweros)). What it asks of towerOS: smb.conf includes
the shares file (REN-1), and an NFS server (towerOS R149 and later).

## Safety rules

towerui refuses an action the rules in [docs/SAFETY.md](docs/SAFETY.md) forbid, whatever the page
sends. Each rule has an ID (`VM-1`, `REN-1`…), which the rest of this file and the code cite.

## A fresh towerOS

towerui manages a towerOS that has only what it needs to boot: the pool `nvme` and towerOS's state
on `nvme/sys`, with no VM, share or `hdd` pool yet. It makes no pool and no partition: a pool is
made on Tower, and towerui shows it at its next read.

- **What towerOS provides:** the pool `nvme` (towerOS does not boot without it) and `nvme/sys`; the
  bridge `br0` a new VM joins; the OVMF firmware and swtpm a new VM uses; root SSH with the key in
  `[ssh]`.
- **What towerui makes:** the first VM makes `nvme/vms` (`canmount=off`, so each VM's dataset
  mounts at `/mnt/nvme/vms/<name>`) and libvirt's `/etc/libvirt/qemu/nvram` (VM-4). The share sweep
  writes Samba's include file, the header alone, the first time it finds it missing (REN-5).
- **Without `hdd`:** Storage shows `nvme` alone; Updates has nothing staged, as `tower-update`
  takes versions from `/mnt/hdd/backups/toweros`; the New VM form has no ISO to offer and names
  the directory to put one in (`[vms] isos`, `/mnt/hdd/isos` by default). Shares may be folders on
  `nvme` outside `nvme/vms` and `nvme/sys` (SH-3, SH-4), but towerOS starts Samba and nfsd only
  once `hdd` is imported: until then a share is recorded and rendered, the Shares tab says NFS is
  not running, and Samba serves the share when it starts.
- **Without the health report** (`[health] report`, written by a watchdog on the host): the
  overview has no health panel, and `towerui check` prints why and still passes.
- **`[vms] protected`** defaults to `["gateway"]`, a VM of the machine towerui was written for; on
  a Tower without one it protects nothing. Set it to the VMs that must never be deleted or
  redefined from the UI.

`towerui check` is the first thing to run against a new Tower: it reads everything the pages read,
changes nothing, and fails only on a read that failed.

## Install

The host that runs towerui needs no clone of this repo: everything comes from its GitHub
releases, so `gh` must be logged in (`gh auth login`). towerui runs as a systemd user unit, so
that host needs systemd, and SSH to Tower as root with a key.

    gh release download -R gllera/towerui -p towerui-update -D ~/.local/bin --clobber && chmod +x ~/.local/bin/towerui-update
    towerui-update
    mkdir -p ~/.config/towerui ~/.config/systemd/user
    gh release download -R gllera/towerui -p towerui.service -p config.example.toml -D ~/.config/towerui --clobber
    cp ~/.config/towerui/config.example.toml ~/.config/towerui/config.toml   # then edit it ([vms] protected defaults to ["gateway"])
    towerui hash-password            # paste the hash into [password]
    (umask 077; echo "TOWERUI_COOKIE_SECRET=$(openssl rand -hex 32)" > ~/.config/towerui/env)
    set -a; . ~/.config/towerui/env; set +a; towerui check    # read-only smoke test against Tower
    cp ~/.config/towerui/towerui.service ~/.config/systemd/user/ && systemctl --user daemon-reload && systemctl --user enable --now towerui

Without a TAG, `towerui-update` installs the latest release only when it is not older than the
installed build. It prints both versions and refuses a downgrade. A dev-box build past a tag,
such as `v0.6.14-1-gabc1234` or `v0.6.14-dirty`, counts as newer than `v0.6.14`.
`towerui-update TAG` installs that release whatever is installed. Each install keeps the build
it replaces as `~/.local/bin/towerui.prev`, and the unit that build ran under as
`~/.config/systemd/user/towerui.service.prev`. `towerui-update --rollback` puts both back
(with `daemon-reload` when the unit differs) and restarts.

The unit runs with seccomp and address-family filters (`SystemCallFilter=@system-service`,
`RestrictAddressFamilies=AF_INET AF_INET6 AF_UNIX`, `MemoryDenyWriteExecute`, `LockPersonality`,
`RestrictRealtime`, `SystemCallArchitectures=native`) and `UMask=0077`. It also runs on a
read-only file system but for `~/.local/state/towerui`, without which the unit does not start
(`towerui-update` makes it), and with a private `/tmp` (`ProtectSystem=strict`,
`ProtectHome=read-only`, `ReadWritePaths=`, `PrivateTmp=yes`), which a user unit gets only where
unprivileged user namespaces are allowed.

## On a towerOS host

A site with no other host runs towerui on the towerOS host itself, in local mode, from towerui's
towerOS module. Each release attaches `toweros-module-towerui.tar.gz`, a towerOS site module whose
`[fetch]` pins that release's amd64 binary by checksum (`SHA256SUMS` lists the tarball too). It
needs towerOS's site layer: modules in `sites/<name>/modules/`, options in the site's `system.conf`.

    zfs create -o mountpoint=legacy nvme/sys/towerui                        # on the host, once: towerui's state
    tar -xzf toweros-module-towerui.tar.gz -C sites/<name>/modules          # in the towerOS tree
    # then in sites/<name>/system.conf, and build, stage and install the image as towerOS does:
    [module towerui]
    port = 8443                      # the default
    isos = /mnt/hdd/isos             # the default
    protected = my-router            # a VM never deleted or redefined from the UI; repeat for more

After the reboot, run `towerui set-password` on the host, then sign in at
`https://<the host's address>:8443/`.

- **HTTPS:** towerui makes a self-signed certificate on its first start, for the host's address
  and name, and logs its SHA-256 fingerprint to the system log (`grep towerui /var/log/messages`):
  check the browser's warning against it once. It is made again at a start within 30 days of its
  end, or when the host's address is no longer in it. A certificate of your own (`[tls] cert` and
  `key`) is used as it is and never replaced. There is no plain HTTP unless `tls = off`, which
  only a loopback `listen` takes (behind a tunnel, below).
- **Sign-in:** a password (unless `password = off`, below), its bcrypt hash in
  `/var/lib/towerui/password.hash`, read at each sign-in. Until `towerui set-password` has written
  it the sign-in page says to run it; run it again to change the password, with no restart. The
  cookie secret is made on the dataset at the first start.
- **State:** `nvme/sys/towerui`, which towerui's service mounts at `/var/lib/towerui` itself (as a
  `[dataset]`, a missing one would make towerOS roll back the host's other state mounts); without
  it the service refuses to start rather than keep the password and the key on the RAM root.
- **Health:** root's crontab runs `tower-health once` every minute into
  `/run/towerui/tower-health.report`, so the overview has its health panel. It reads SMART no more
  often than `tower-health stream` does, every 30 minutes, into `/run/towerui/smart`, and each
  minute's report carries those lines: a SMART read of an idle disk loads its heads, so one every
  minute would keep a disk that spins down from ever reaching standby. `smart = off` (default `on`)
  drops the SMART read and its cache: the report carries none, for a host whose SMART another
  monitor reads.
- **Address:** towerui listens on `[host] ip4`, at `port`; on a DHCP host, on every address, and
  the certificate names the addresses the host had when it was made. `listen` (an address and a
  port, such as `127.0.0.1:8095`) replaces both, and `port` is then ignored.
- **Updates:** towerui is part of the image, so a new towerui version is a new tarball, an image
  build and a reboot. The Updates tab installs any staged version but the booted one (PWR-1).
- `towerui check` and `towerui set-password` read `/etc/towerui/config.toml` when the user has no
  `~/.config/towerui/config.toml`.

### Behind a tunnel the host runs

A host that runs its own tunnel (cloudflared, say) can serve towerui on loopback and leave the
login to Cloudflare Access: no certificate, no password. The tunnel's ingress points at
`http://127.0.0.1:8095`; the Access application's team, audience tag and allowed emails go in the
module's options:

    [module towerui]
    listen = 127.0.0.1:8095
    tls = off                        # plain HTTP, only on a loopback listen
    password = off
    access-team = my-team
    access-aud = <the application's 64 hex digit audience tag>
    access-emails = me@example.com   # repeat for more

The build refuses `tls = off` with a `listen` outside `127.0.0.0/8` (or with none), `password = off`
without the access options, access options given only in part, and an `access-aud` that is not 64
lowercase hex digits. A site that gives none of these options renders the same config as before.
`password` and `tls` stay on by default.

## Deploy from a dev box

A GitHub release can take minutes to build and come back down, so the usual path is to ship
straight from here: run the gate, `scripts/check.sh`, cross-build for the host, install through the
same `towerui-update --from DIR` the release path uses, and verify. A build that does not serve is
rolled back at once with `towerui-update --rollback`, and deploy.sh says which build it went back
to. A build does not serve when the service is not active, the login page at the config's `listen`
address does not answer 200 (over HTTPS, then HTTP), or another version is installed. An install that fails once the new build is in place (the updater
cannot install itself, the build cannot report its version, or the unit's update, its reload or the
restart fails) is rolled back the same way. towerui-update prints
`towerui-update: the new build is in place` right after the swap, and deploy.sh goes by that line
rather than by comparing builds, since a redeploy of the installed build matches it before the swap
too. An install that fails before the line leaves the installed build alone, and when ssh itself
fails (exit 255), or deploy.sh's own copy of the output (its `tee`) fails, without the line,
deploy.sh says it cannot tell and how to check. A failed read-only check does not roll back,
because it fails on Tower's state (a reboot, one VM that cannot be read) as readily as on the
build's. Instead it prints the check's ERROR lines and leaves the build installed, and
`ssh HOST .local/bin/towerui-update --rollback` puts the previous build back. When the gate
fails, nothing is shipped and deploy.sh shows what failed. It warns when the commit is on no
remote branch, as of the last fetch (nothing is fetched).

    scripts/deploy.sh HOST           # the working tree, versioned git describe --tags --dirty;
                                     # HOST is an ssh destination
    scripts/deploy.sh --ref v0.6.12 HOST  # exactly that tag, as it is in git
    git push origin main vX          # the tag afterwards, for the release record

A pushed tag builds the GitHub release (`.github/workflows/release.yml`), which runs the same
`scripts/check.sh` and also `govulncheck`. That is after the build has shipped, so
`.github/workflows/vuln.yml` runs `govulncheck` on `main` every Monday as well. `towerui-update [TAG]`
on the host still installs a published release (without a TAG, never an older one than is
installed), and `towerui-update --rollback` puts back the build and unit that the last install
replaced.

## Develop

    scripts/check.sh                 # the gate deploy.sh and the release run
    go test ./...
    go test ./internal/web -update   # rewrite the golden pages (internal/web/testdata/pages) after a markup change
    scripts/test-toweros.sh          # the tower, web and runner tests under Tower's userland, in docker
    scripts/capture-real.sh          # from a box with SSH to Tower: record Tower's real output for the replay tests
    go build -o dist/towerui ./cmd/towerui

`scripts/check.sh` runs golangci-lint with the committed `.golangci.yml` (at zero issues; go vet's
analyzers are among its linters), `go test -race ./...`, and, when docker is available, `scripts/test-toweros.sh` at the same
time as the race tests.
golangci-lint should be the version `.github/workflows/release.yml` pins: another version can
report other issues, and check.sh warns when it is not.

`scripts/test-toweros.sh` runs the tower, web and runner tests as static binaries under Tower's
own userland: Alpine 3.24.2 with BusyBox 1.37.0 and coreutils 9.11, as root, with no network.
The shell those packages send to Tower is meant for that userland, not this box's dash and GNU
tools. The first run builds a local image from `scripts/toweros-test.Dockerfile`, which needs
the network for apk. Later runs are offline and take a few seconds. Move the Dockerfile's pins
when towerOS moves.

`scripts/capture-real.sh` runs from a box with SSH to Tower and records Tower's real output with towerui's own
reads into `internal/tower/testdata/real/calls.json`, which the replay tests gather and render
from. Read it before committing: it holds account names, share names, smb.conf text and NFS
clients.

The web tests run every handler through a guard runner (`internal/web/guard_test.go`): a command
under Tower's lock while the action lock is free, or any command outside Tower's lock that is not
on its read allowlist, fails the test, so a new read command must be added to that list. Every
POST route but `/logout` needs a row in `routes_test.go`'s `postRoutes`, and every route is
walked for login and for a cross-origin POST, which is refused.

## License

MIT: see `LICENSE`. The Barlow fonts in `internal/web/static/fonts` are under the SIL Open
Font License 1.1, in that folder's `LICENSE.txt`.
