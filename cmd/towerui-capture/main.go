// towerui-capture records Tower's real output for the replay tests: it runs towerui's own read
// commands (the whole state read, the job status, the boot stick, and the updates and ISO listings)
// over SSH and writes what came back to DIR/calls.json. It runs from a box with SSH to Tower through
// scripts/capture-real.sh, needs no towerui config, and is not shipped. Nothing it runs changes
// Tower, and no read asks virsh for --security-info, so no VNC password is written.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/gllera/towerui/internal/runner"
	"github.com/gllera/towerui/internal/tower"
)

func main() {
	fs := flag.NewFlagSet("towerui-capture", flag.ExitOnError)
	addr := fs.String("addr", "tower:22", "Tower's SSH address")
	user := fs.String("user", "root", "SSH user on Tower")
	key := fs.String("key", "~/.ssh/id_ed25519", "SSH private key")
	known := fs.String("known-hosts", "~/.ssh/known_hosts", "known_hosts file holding Tower's host key")
	out := fs.String("out", "internal/tower/testdata/real", "directory to write calls.json into")
	smb := fs.String("smb-conf", tower.DefaultSMBFile, "towerui's Samba include on Tower ([shares] smb_conf)")
	nfs := fs.String("nfs-exports", tower.DefaultNFSFile, "towerui's NFS exports file on Tower ([shares] nfs_exports)")
	isos := fs.String("isos", "/mnt/hdd/isos", "the ISO directory on Tower ([vms] isos)")
	_ = fs.Parse(os.Args[1:]) // ExitOnError: a bad flag exits here
	if err := run(*addr, *user, tilde(*key), tilde(*known), *out, tower.SharePaths{SMB: *smb, NFS: *nfs}, *isos); err != nil {
		fmt.Fprintln(os.Stderr, "towerui-capture:", err)
		os.Exit(1)
	}
}

// tilde expands a leading ~/ to the home directory.
func tilde(p string) string {
	if rest, ok := strings.CutPrefix(p, "~/"); ok {
		if home, err := os.UserHomeDir(); err == nil {
			return filepath.Join(home, rest)
		}
	}
	return p
}

func run(addr, user, key, known, dir string, paths tower.SharePaths, isoDir string) error {
	r, err := runner.NewSSH(runner.SSHConfig{Addr: addr, User: user, KeyPath: key, KnownHostsPath: known})
	if err != nil {
		return err
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	return capture(ctx, r, filepath.Join(dir, "calls.json"), paths, isoDir, os.Stdout)
}

// capture runs the reads through a Recorder on r and writes what came back to path. A read that
// failed on Tower is written too, since its output is what a parser has to learn, and reported
// in the error; when Tower cannot be reached nothing is written.
func capture(ctx context.Context, r runner.Runner, path string, paths tower.SharePaths, isoDir string, w io.Writer) error {
	rec := &runner.Recorder{R: r}
	st, err := tower.GatherWith(ctx, rec, paths, tower.All)
	if err != nil {
		return err
	}
	failed := maps.Clone(st.Errors) // section → what went wrong, as check prints them
	if _, err := tower.JobStatus(ctx, rec); errors.Is(err, runner.ErrTransport) {
		return err
	} else if err != nil {
		failed["job"] = err.Error()
	}
	if _, err := tower.ListUpdates(ctx, rec, st.Host.TowerOSID); errors.Is(err, runner.ErrTransport) {
		return err
	} else if err != nil {
		failed["updates"] = err.Error()
	}
	if _, err := tower.ReadStick(ctx, rec); errors.Is(err, runner.ErrTransport) {
		return err
	} else if err != nil {
		failed["stick"] = err.Error()
	}
	// The New VM form lists this; a missing directory is an empty list there, not a failure.
	if _, err := rec.Run(ctx, tower.ArgvListISOs(isoDir), nil); err != nil {
		return err
	}
	calls := rec.Calls()
	if err := runner.WriteCalls(path, calls); err != nil {
		return err
	}
	var b strings.Builder
	fmt.Fprintf(&b, "%d runs recorded in %s\n", len(calls), path)
	for _, k := range slices.Sorted(maps.Keys(failed)) {
		fmt.Fprintf(&b, "ERROR %s: %s\n", k, failed[k])
	}
	if _, err := io.WriteString(w, b.String()); err != nil {
		return err
	}
	if len(failed) > 0 {
		return fmt.Errorf("%d section(s) failed; the replay tests fail until what Tower printed parses", len(failed))
	}
	return nil
}
