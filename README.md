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
the shares file (REN-1), and an NFS server (towerOS R149 and later). The safety rules below are
the rules in force.

## Safety rules (enforced by towerui, not by Tower)

Each rule below has an ID that stays with it: a new rule takes the next free number of its section,
wherever it is placed, and a removed rule's ID is not used again. Each `policy.Can*` function names,
in a `// README:` comment, the IDs of the rules it checks (`// README: [VM-1] …`), or says it has no
rule of its own. `internal/policy/readme_test.go` fails on a rule without an ID, an ID used twice, a
`Can*` function without the comment, and a comment naming an ID that is not below.

### VMs

- **VM-1** A PCI device passed through (a hostdev) runs in one VM at a time: a VM is not started while another VM that is not shut off passes through the same device or another function of the same card (one card's functions share an IOMMU group), nor, if it passes through any, while another VM could not be read (that one may hold it); a VM starts only if MemAvailable + (ARC − c_min) ≥ its memory + 0.5 GiB. A VM whose disk is locked is not started.
- **VM-2** Autostart can be switched on only for a VM whose disk is not encrypted (the key is never loaded at boot) and, for a VM that passes through a PCI device, only while no other VM that passes through the same device (or another function of its card) autostarts and every other VM could be read (one that could not may autostart with it).
- **VM-3** Force off (`virsh destroy`) needs the VM's name typed back and takes a VM in any state but shut off, so a paused, suspended or crashed VM, which takes no ACPI shutdown and, unless it autostarts, blocks Restart and Power off, can always be stopped from its panel.
- **VM-4** A new VM is towerui's own generic recipe (UEFI, virtio disk on a fresh sparse zvol `nvme/vms/<name>/disk0`, `br0`, VGA console on localhost VNC, vTPM, no passthrough, no pinning), previewed and editable before `virsh define`; it is defined, never started. On a fresh towerOS the first VM also makes `nvme/vms` (`canmount=off`, so each VM's dataset mounts at `/mnt/nvme/vms/<name>`) and `/etc/libvirt/qemu/nvram`, which stay if that VM is undone. Attaching a passthrough device is an XML edit afterwards. The previewed XML, edited or not, passes the same checks as the XML editor. It may carry a `<uuid>`, to bring a VM back with the one it had (its vTPM state, `/var/lib/libvirt/swtpm/<uuid>`, is filed under it), only when no VM on Tower has it, and every VM was read; without one libvirt assigns one. A create that is undone, by its own script or because towerui cannot read the definition back, never removes TPM state.
- **VM-5** A copy of a shut-off VM is a `zfs clone` of a new `ui-*` snapshot of its disk, with its own name, UUID, MAC and a copy of its NVRAM and TPM state; hostdevs and pins are kept, and its previewed XML passes the same checks as a new VM's. An encrypted disk must be unlocked to copy and the copy shares its key.
- **VM-6** The XML editor redefines only a shut-off VM; the name must stay; the previous definition is kept as `/mnt/nvme/vms/<vm>/towerui-<stamp>.xml` and restored if libvirt or towerui cannot read the new one, or if libvirt's reading of it (its dumpxml once defined) breaks a rule below. In the new definition:
  - **VM-6.1** only the elements, attributes and values towerui knows may appear: those of Tower's own VMs, towerui's recipe and its copies, as libvirt writes them back. That is the name, UUID, description, memory and vCPUs with their pins, the firmware (a `readonly='yes'` pflash `<loader>` and an `<nvram>` template under `/usr/share/OVMF/`, the firmware towerOS ships), the ACPI, APIC and Hyper-V features, the host-passthrough CPU and the clock; and as devices, towerOS's own QEMU as the one emulator, raw file or block disks and ISO CD-ROMs, PCI, USB, IDE, SATA and virtio-serial controllers, an interface on the `br0` bridge, a pty serial and console, the guest agent's unix channel with no socket path (libvirt places it), an emulated mouse, keyboard or tablet, a VNC console and VGA video, an emulated TPM with no state path, no audio, no balloon, the iTCO watchdog and PCI passthrough (`mode='subsystem' type='pci'`, its option ROM's BAR on or off). Anything else is refused, naming the element, attribute or value, and is to be edited on Tower with virsh: a `<filesystem>`, a kernel, a ROM file or an interface's `<rom>`, an `<rng>`, a `<sysinfo>`, a `<varstore>`, another interface, character device or audio type, an attribute towerui does not know, an element a later libvirt adds;
  - **VM-6.2** the VNC console listens on 127.0.0.1, ::1 or localhost, or on no address (left to qemu.conf, which towerOS keeps at 127.0.0.1), never 0.0.0.0, another address, a socket or a libvirt network;
  - **VM-6.3** every `<disk>` is a disk or a CD-ROM with at most one `<source>`, never one with both file and dev;
  - **VM-6.4** each disk is a file or block disk whose path (file for a file disk, dev for a block disk, as libvirt reads it) is on a dataset towerui knows, none on the replica (a /dev/zdN or /dev/disk/by-id path, a relative path, or a volume, network or dir disk is refused);
  - **VM-6.5** a CD-ROM is an ISO file on a dataset towerui knows (the replica's included, as a CD-ROM is read-only), never a `/dev` path or a file elsewhere on Tower;
  - **VM-6.6** a disk or CD-ROM path is placed after cleaning it (.., ., //); a symlink on the way is not followed, so a path reached through one is placed by the link's own path;
  - **VM-6.7** a definition with an element in libvirt's QEMU namespace (`qemu:commandline`, `qemu:override`, …, whatever its prefix, or none) is refused, since libvirt hands it to QEMU past these rules;
  - **VM-6.8** a definition libvirt would read otherwise than towerui is refused: a `<!DOCTYPE>`; an attribute written twice under different prefixes, or a namespace declaration named like an attribute towerui reads (such as `xmlns:device`); an element towerui reads (`<name>`, `<uuid>`, `<memory>`, `<vcpu>`, `<os>`, `<loader>`, `<nvram>`, `<kernel>`, `<initrd>`, `<dtb>`, ACPI tables, sysinfo entries, the disks, filesystems, consoles, character devices, interfaces, audio, memory, input and TPM devices, hostdevs and vCPU pins and what it reads in them) in a namespace, which libvirt does not read; a second of one it reads once (`<name>`, `<uuid>`, `<memory>`, `<vcpu>`, `<os>`, `<loader>`, `<nvram>`, `<kernel>`, `<initrd>`, `<dtb>`, a disk's or filesystem's `<target>`, an rng's or a TPM's `<backend>`, a hostdev's `<source>` and the `<address>` in it), of which libvirt reads the first and towerui the last; and an element inside one whose text towerui reads, whose text libvirt reads too;
  - **VM-6.9** no attribute may sit under a namespace prefix outside the `<metadata>` (libvirt reads some attributes only unprefixed, such as a disk's `type`, `device`, `file` and `dev`, `<memory unit>` or a console's `listen`), and no element may be in a namespace there.
- **VM-7** Delete needs the name typed back, the VM shut off, every disk in its own tree (`nvme/vms/<name>`), no other VM using that tree (a disk, a hand-defined VM's lun or floppy, a shared folder or a boot file in it) and none with a disk or path towerui cannot place, which could be the very zvol, and removes the definition, NVRAM, TPM state and everything under `nvme/vms/<name>`, protected snapshots included; a clone made from the VM is promoted first and the older snapshots that land on it are destroyed too (the clone keeps the one it was made from); the removal then checks again on Tower, under Tower's lock, that the VM is shut off (`virsh domstate`) and refuses otherwise. The definition is saved first under `deleted/` in towerui's `[state] dir` on its host (`~/.local/state/towerui` by default, `/var/lib/towerui` on a towerOS host).
- **VM-8** `[vms] protected` (default `["gateway"]`) names VMs that are never deleted or redefined from the UI.
- **VM-9** Restore disk brings a VM disk back from its nightly copy, the zvol towerOS's `tower-vm-backup` keeps under `hdd/backups` (`hdd/backups/vms/<vm>/disk0`): its newest `bk-` snapshot is received raw into `nvme/vms/<name>/disk0`, for a name free as in VM-4 (so `Windows 11` comes back as `Windows-11`), only when nvme has room for it, as the job, and refused while the nightly backup runs (it holds `/run/toweros/vm-backup.lock`). The copy is never changed. An encrypted disk stays encrypted under its own key (Unlock loads it), and the received `bk-` snapshot lets the next nightly run continue incrementally. A restore that fails is undone. The VM itself is then made by New VM on that disk (VM-10).
- **VM-10** New VM may define the VM on the disk already at `nvme/vms/<name>/disk0`, the one Restore made, instead of a new one: only when no VM has that name, no VM uses that disk, every VM was read, and `nvme/vms/<name>` holds nothing else (deleting the VM destroys its whole tree). The disk keeps its own size and encryption, so Encrypt is refused with it; a locked disk is defined as it is and unlocked before the VM starts. A create on it that is undone keeps the disk.

### Snapshots & rollback

- **SNAP-1** Only `ui-*` snapshots can be destroyed; `@p0`, `@pre`, `@cutover`, `@cutover-prev` and everything under `hdd/backups/` are read-only.
- **SNAP-2** Rollback only for a shut-off VM's own dataset, only when every newer snapshot is a `ui-*` one, and only while no other VM has a path on the dataset (a hand-defined VM's lun or floppy, a shared folder or a boot file; a copy that only takes its key from it does not count) or a disk or path towerui cannot place, which could be on it; the rollback job checks again on Tower, under Tower's lock, that the VM is shut off (`virsh domstate`) and refuses otherwise.

### Datasets & keys

- **DS-1** Unlock only for an encryption root whose key is not loaded, and a filesystem only while no dataset above it is locked (zfs would make its mount point in the plain directory the locked one later mounts over, hiding it): unlock first the encryption root of the nearest locked dataset above it (that dataset itself, or the one it takes its key from), which the refusal names. The passphrase goes to zfs on stdin and is never logged. A volume (a VM's disk) has its key loaded (`zfs load-key`); a filesystem has its key loaded and is then mounted with every filesystem below it (`zfs load-key`, then `zfs mount -R`, which leaves out one below it with a key of its own, still locked, or one that does not mount on its own).
- **DS-2** Lock only while every VM that uses the dataset (a disk, a hand-defined VM's lun or floppy, a folder it shares or one holding where the dataset mounts, or a boot file, on it or keyed on it) is shut off, and every VM with a disk or path towerui cannot place (a /dev/zdN or /dev/disk/by-id path, a relative path, a volume disk, a folder off the datasets), which could use any dataset (a filesystem has a share rule too, under Shares). A filesystem is unmounted with every filesystem below it and its key unloaded, and so is the key of any filesystem below it with a key of its own, mounted or not, and of any volume below it with one (`zfs unmount -u` on it, or, when it is not mounted, on each top-most filesystem mounted below it, never forced: while anything on Tower holds a file open there zfs refuses and changes nothing there, and the lock stops before any other key is unloaded, saying which is busy and which filesystem below was unmounted before it; then `zfs unload-key` for each of those keys still loaded, and one zfs refuses fails the lock, naming that dataset and why); a volume has its key unloaded (`zfs unload-key`). With `[zfs] auto_lock` (the default) a sweep every minute relocks a VM's disk (a zvol, or the encrypted filesystem holding its disk image) on its own once the VM has stopped: as soon as the VM has run since the unlock, or 10 minutes after the unlock if it never started.
  - **DS-2.1** While a background job holds Tower's lock the sweep waits (it reads the job's status and skips its locked re-read) and relocks within a minute of the job ending; a disk that has waited 10 minutes on a job is tried all the same, and every 10 minutes after, in case the job ended without recording it.
  - **DS-2.2** A relock refused because Tower's lock is held is retried without an audit line; a failed relock is logged on Tower the first time, then retried every minute and logged only by towerui until it succeeds or the VM runs again.
- **DS-3** A new dataset is a filesystem under a parent that is itself a filesystem with its key loaded, outside `nvme/vms` (the VMs' tree), `hdd/backups` and `nvme/sys` (towerOS's own state); with a passphrase (typed twice, 8 characters at least, on stdin only) it is its own encryption root, without one it inherits its parent's encryption. Its compression (lz4, zstd or off) and record size (16K, 64K, 128K or 1M) may be set, or left to inherit the parent's; no other property. Never a zvol. It is refused while the datasets, the mounts or the shares could not be read completely: where it would mount, and the shares it must not serve or cover, are read from them.
- **DS-4** A dataset is deleted (`zfs destroy -r`, its own snapshots included) only with its full name typed back, and only when it is not a pool, not under `hdd/backups`, `nvme/vms` or `nvme/sys` (towerOS's own state, which it mounts itself: libvirt's with the vTPMs, the VM definitions, the logs, Samba's and NFS's), no VM boots from it (a disk) or uses it through a hand-defined VM's lun or floppy, shares a folder from it (or one holding where it mounts) or boots a file from it, or keys one of those on it, no VM has a disk or path towerui cannot place (it could be on this dataset), it has no child datasets, none of its snapshots is protected and none has a clone.
- **DS-5** "Keep its files" is offered when both the dataset and its parent are mounted, it sits at its name under the parent's mountpoint, both are under the same encryption and the parent has room. It moves the files into the parent first, as block clones where the pool allows, checks the copy, unmounts the dataset (a busy one stops the delete there, with nothing deleted), destroys the snapshots and then the dataset alone (never `-r`), and leaves the files at the dataset's old path.
  - **DS-5.1** It runs as the background job; any failure before the snapshots' destroy puts things back (the copy removed, the dataset mounted again), and a failure after it says the snapshots are destroyed and the dataset and its files stay; once the dataset itself is destroyed, a failure says where its files are (`.towerui-merge-<name>` in the parent).

### Shares

How the files are written, checked and repaired is under [How shares are rendered and repaired](#how-shares-are-rendered-and-repaired).

- **SH-1** A share is a folder and a name, made on the Shares tab (Storage has no share UI). It is recorded as the ZFS user property `towerui:share:<key>` (the name in lower case; the pool is the record) on the dataset that holds the folder, its path relative to the dataset's mount point.
- **SH-2** A share's SMB part (`smb=guest-rw|guest-ro|users`, `users=`, `readers=`, `comment=`, `browseable=no`) and its NFS part (`nfs=ro|rw`, `clients=`) are both optional but one is needed.
- **SH-3** The folder is an absolute path under `/mnt/hdd` or `/mnt/nvme` typed in the form, and a missing one is created (each missing component, as the share's owner and its primary group, mode 0775).
- **SH-4** The holder must be a mounted, unencrypted filesystem outside `nvme/vms`, `nvme/sys` and `hdd/backups`, and the folder may not be at or below those trees' mount points, at or below where another dataset mounts, or would mount, under its holder (the share would be on that dataset, or hidden by it, once it mounts), contain another filesystem (a pool root, a parent of a dataset) or be one another share has. The script on Tower resolves it first and refuses a symlink on the way or a path that leaves the holder.
- **SH-5** Shares on one dataset are not walled off from each other: a share's access holds at its own entrance.
- **SH-6** A dataset holding a share is not deleted until it is unshared, an encrypted filesystem is not locked while a towerui share is on it, on a dataset below it or on one keyed on it (its record there, or its folder where one of them mounts), and a new dataset is refused where a share's folder would serve it, or where it would mount over the path to a share's folder (the folder would then be on it).
- **SH-7** SMB sharing is refused while smb.conf lacks the include, NFS sharing while Tower's NFS server is not running (no nfs-utils, or nfsd down); unsharing is allowed whatever state the share is in (an unreadable record can only be unshared).
- **SH-8** Names never collide with Samba's own (`global`, `homes`, `printers`), a section of towerOS's smb.conf, or each other (without case).
- **SH-9** An SMB share's users (who write) and readers (who only read, with "only the users below") must exist in Samba's passdb; NFS clients are IPv4 addresses, networks, hostnames (`*` and `?` wildcards) or `*`.
- **SH-10** Every write through a share lands as its owner, one per share for both protocols: `nobody:users` by default, or a Tower login account (uid 1000 or above, its name lowercase letters, digits, `_` and `-`; others are not offered) whose primary group has a name in `/etc/group`, in that group (`force user`/`force group`; `all_squash,anonuid,anongid`).
- **SH-11** A writable share makes its folder 0777, keeping the mode it had in the holder's property `towerui:sharemode:<key>`; making it read-only or unsharing it puts that mode back, but an unshare that cannot reach the folder (an unreadable record, its holder not mounted, the folder missing or on another dataset now) drops the kept mode and says so.
- **SH-12** A share left out of the files is marked on its row and can still be unshared: its owner is no account on Tower, its holder is not mounted, its folder is missing (editing it then makes the folder again), or its folder now contains another filesystem or sits on another dataset than the one carrying the record (these two, like a holder not mounted, allow nothing but Unshare).
- **SH-13** The tab lists each account's Samba password (set or none) and sets one (`smbpasswd -s -a`, the passphrase typed twice, 8 characters at least, on stdin only, never logged) or removes one (`smbpasswd -x`).
- **SH-14** A Samba password is set only for a Tower login account, and never set or removed for `nobody` (the guests' account); a removal never takes a name outside the account shape (a machine account is listed without a Remove button), and never removes towerOS's own users (those its smb.conf names) or anyone a share's users or readers name.
- **SH-15** Every action that reads the shares (a share, a password change, a repair's locked re-read) decides on its own read of them, the shares probe included; a share change or the sweep is refused while the datasets, the mounts or the shares (the records, the folders round, the probe) could not be read completely.
- **SH-16** With `[shares] repair` (the default) a sweep every minute rewrites a rendered file that no longer matches the records, for a protocol Tower can serve.

### Tower power & updates

- **PWR-1** `tower-update` only for a staged version that is not the booted one: the version is staged, not booted, and Tower's own `tower-update` checks it (towerOS has no update gate). Never `--untested`; it never reboots. Its own refusals, which the job's log shows, include a pending trial or live switch (`tower-config switch`), a twin on the stick (two names a power cut left on one file's data, which only a repair on another computer removes) and an install that would keep a trial bless marked failed (towerOS R177, R178).
- **PWR-2** Restart and Power off (the power button on the Overview's host line) need `tower` typed back and run towerOS's own `reboot` or `poweroff`, whose shutdown gives each running VM an ACPI shutdown and up to 180 s before forcing it off.
- **PWR-3** Both are refused while a VM that does not autostart is in any state but shut off — running, paused, pmsuspended, crashed or shutting down (it may be in use, and a paused or suspended guest keeps its work in memory: shut it down, or force it off from its panel; gateway autostarts and comes back after a restart) — and while any VM could not be read.
- **PWR-4** Both are refused while towerui's lock is held (another action or the job, a `tower-update` included), and while towerOS's `/run/toweros/stick.lock` is held exclusively: while `tower-update`, `tower-config`'s `edit`, `boot` or `confirm`, or bless writes the boot stick, and while `tower-config switch` checks and applies its change to the running Tower (a switch then waiting to be confirmed holds no lock: PWR-6).
- **PWR-5** Once `reboot` or `poweroff` has returned, towerui's lock stays held until Tower is down (a detached holder, 15 minutes at most, and the marker `/run/towerui/going-down`), so every later action, a job included, is refused as "Tower is restarting" or "Tower is powering off".
- **PWR-6** Encrypted disks come back locked; a powered-off Tower stays off until its power button is pressed. A live switch still pending (applied by `tower-config switch`, not yet confirmed) is undone: the reboot is that switch's own undo, as its timer's would be, so Tower comes back without the change, which stays in the stick's `site/` for a later switch or `tower-config boot`. Neither action looks for one (towerOS R177).

### Every action

- **ACT-1** Every rule fails closed: it refuses when a part of Tower's state it reads could not be read, or was not read for that page.
- **ACT-2** Every action runs every command that changes Tower under `flock /run/towerui.lock`, and every action, whether it succeeds, fails or is refused (for a field of the wrong shape, such as a name with a space or a line break, too), is logged as one line, `<user> <action> <target> -> <result>`, on Tower (`logger -t towerui`) and in towerui's own log; one that found Tower unreachable decided nothing and is not logged. A field that holds a control character (a line break in a command's error, say) or a byte that is not UTF-8 is written quoted, Go-style (`"…\n…"`), so no field splits the line or passes for another line; any other field is written as it is. A refused field longer than 256 bytes is cut there in that line, quoted, with the number of bytes left out; the page shows it whole. Creates, copies, redefinitions and deletes also append to `/var/log/toweros/vm-zvol.log`, failures included (a delete's from its undefine on). A sweep's retries are logged on Tower the first time they fail, and a relock that Tower's lock refused is not logged there: it did not run.

### How shares are rendered and repaired

- **REN-1** towerui renders every share into `/var/lib/samba/shares.conf` (which towerOS's smb.conf must `include`) and `/var/lib/nfs/shares.exports` (on `nvme/sys/nfs`, which towerOS's nfs service mounts at `/var/lib/nfs` and links from `/etc/exports.d`), checks the Samba one with `testparm`, and reloads smbd / runs `exportfs -ra`. The two names are towerOS's since its public base (R173); a towerOS from before it used `towerui-shares.conf` and `towerui.exports`, so set `[shares]` to those there.
- **REN-2** The exports file is never removed, since `exportfs` fails on a dangling link: an `exportfs` that rejects a render puts the previous file back, or the header alone when there was none. Neither path may be set inside `/etc/exports.d`.
- **REN-3** The shares probe reads smb.conf, the passdb, the accounts and both rendered files; the folders round checks, from each holder's mount point, which shares' folders are there.
- **REN-4** While nfsd is down (no nfsd threads: `/proc/fs/nfsd/threads` is absent or 0; towerOS's nfs service unmounts `/var/lib/nfs` when it stops), NFS reads "not running" and a share change (an unshare, say) writes the record and the mode but not the exports file, which the sweep writes once nfsd is back.
- **REN-5** A rendered file stops matching the records after a hand edit, a deleted dataset, a missing folder or an `exportfs` that rejected the last render; the repair sweep then rewrites it.
- **REN-6** A render Tower rejected (`testparm`, `exportfs -ra`) is written again every 10 minutes rather than every minute, and at once when the records change it; a write whose answer towerui never got (Tower's lock was held, or the link failed or timed out before the share script answered) is retried the next minute. A failure is logged on Tower the first time and then only by towerui, until a write succeeds or the file matches the records.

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
