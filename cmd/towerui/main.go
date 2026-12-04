// towerui serves a small web UI for Tower (towerOS): VMs, ZFS pools, snapshots, updates and logs.
package main

import (
	"bufio"
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"log"
	"maps"
	"net"
	"net/http"
	"os"
	"os/signal"
	"slices"
	"strings"
	"syscall"
	"time"

	"golang.org/x/crypto/bcrypt"

	"github.com/gllera/towerui/internal/config"
	"github.com/gllera/towerui/internal/health"
	"github.com/gllera/towerui/internal/runner"
	"github.com/gllera/towerui/internal/tower"
	"github.com/gllera/towerui/internal/web"
)

var version = "dev"

func usage() {
	fmt.Fprintln(os.Stderr, "usage: towerui serve|check [--config PATH] | hash-password | version")
}

func main() {
	if len(os.Args) < 2 {
		usage()
		os.Exit(2)
	}
	var err error
	switch os.Args[1] {
	case "serve":
		err = serve(os.Args[2:])
	case "check":
		err = checkCmd(os.Args[2:])
	case "hash-password":
		err = hashPassword(os.Stdin, os.Stdout, 12)
	case "version":
		fmt.Println(version)
	default:
		usage()
		os.Exit(2)
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, "towerui:", err)
		os.Exit(1)
	}
}

func loadConfig(args []string, name string) (*config.Config, error) {
	fs := flag.NewFlagSet(name, flag.ExitOnError)
	home, _ := os.UserHomeDir()
	path := fs.String("config", home+"/.config/towerui/config.toml", "config file")
	_ = fs.Parse(args) // ExitOnError: a bad flag exits here
	return config.Load(*path, os.Getenv)
}

func newRunner(c *config.Config) (runner.Runner, error) {
	if c.Mode == "local" {
		return runner.Local{}, nil
	}
	return runner.NewSSH(runner.SSHConfig{Addr: c.SSH.Host, User: c.SSH.User, KeyPath: c.SSH.Key, KnownHostsPath: c.SSH.KnownHosts})
}

func serve(args []string) error {
	c, err := loadConfig(args, "serve")
	if err != nil {
		return err
	}
	r, err := newRunner(c)
	if err != nil {
		return err
	}
	home, _ := os.UserHomeDir()
	s, err := web.New(webOptions(c, r, home, version))
	if err != nil {
		return err
	}
	srv := &http.Server{
		Addr: c.Listen, Handler: s.Handler(),
		ReadHeaderTimeout: 10 * time.Second,
		ReadTimeout:       30 * time.Second,
		IdleTimeout:       120 * time.Second,
		// No WriteTimeout: mutations run up to 60 s.
	}
	ln, err := net.Listen("tcp", c.Listen)
	if err != nil {
		return err
	}
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	log.Printf("towerui %s listening on %s (mode %s)", version, c.Listen, c.Mode)
	if c.ZFS.AutoLock || c.Shares.Repair {
		go s.RunSweeps(ctx, web.RelockEvery)
	}
	return runServer(ctx, srv, ln, drainTimeout)
}

// webOptions is what the web server is started with from c: the only path by which the config's
// [vms] protected list, the relock and repair sweeps, the share files and the login methods
// reach it. home holds the state directory (deleted VMs' definitions).
func webOptions(c *config.Config, r runner.Runner, home, version string) web.Options {
	opt := web.Options{Runner: r, Secret: c.Secret, HealthReport: c.Health.Report, AutoLock: c.ZFS.AutoLock,
		Protected: c.VMs.Protected, ISODir: c.VMs.ISOs, StateDir: home + "/.local/state/towerui", Version: version,
		SharePaths: sharePaths(c), TowerAddr: towerAddr(c), ShareRepair: c.Shares.Repair}
	if c.Access.Enabled {
		opt.Access = web.NewAccessVerifier(c.Access.Team, c.Access.AUD, c.Access.Emails)
	}
	if c.Password.Enabled {
		opt.PasswordHash = []byte(c.Password.Hash)
	}
	if c.Mode == "local" {
		opt.HealthReport = "" // the report lives on the host that ssh mode runs on
	}
	return opt
}

// towerAddr is the address clients reach Tower's shares at: the host of [ssh] host, or, started
// on Tower itself, its own name.
// sharePaths are the share files c names.
func sharePaths(c *config.Config) tower.SharePaths {
	return tower.SharePaths{SMB: c.Shares.SMBConf, NFS: c.Shares.NFSExports}
}

func towerAddr(c *config.Config) string {
	if c.Mode == "local" {
		return "tower"
	}
	if host, _, err := net.SplitHostPort(c.SSH.Host); err == nil {
		return host
	}
	return c.SSH.Host
}

// drainTimeout is above the longest mutation (a VM delete's 180 s) and below the unit's
// TimeoutStopSec (200 s), so a restart from towerui-update never cuts an action short.
const drainTimeout = 185 * time.Second

// runServer serves on ln until ctx is done, then drains in-flight requests (up to drain)
// and returns only after Shutdown has finished.
func runServer(ctx context.Context, srv *http.Server, ln net.Listener, drain time.Duration) error {
	done := make(chan error, 1)
	go func() {
		<-ctx.Done()
		shut, cancel := context.WithTimeout(context.Background(), drain)
		defer cancel()
		done <- srv.Shutdown(shut)
	}()
	if err := srv.Serve(ln); !errors.Is(err, http.ErrServerClosed) {
		return err
	}
	return <-done
}

func checkCmd(args []string) error {
	c, err := loadConfig(args, "check")
	if err != nil {
		return err
	}
	r, err := newRunner(c)
	if err != nil {
		return err
	}
	return check(c, r, os.Stdout)
}

// check gathers Tower's state once through r and prints it to w: a read-only smoke test against
// the real Tower. It fails when Tower cannot be reached or a section of the state did not read.
func check(c *config.Config, r runner.Runner, w io.Writer) error {
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	st, err := tower.GatherWith(ctx, r, sharePaths(c), tower.All)
	if err != nil {
		return err
	}
	var b strings.Builder
	fmt.Fprintf(&b, "host  %s  free-for-VMs %s  uptime %s\n", st.Host.TowerOSID, tower.HumanBytes(st.Host.Headroom()), st.Host.Uptime)
	for _, p := range st.Pools {
		scan := p.Scan.Text
		if scan == "" {
			scan = "none" // never scrubbed or resilvered
		}
		fmt.Fprintf(&b, "pool  %-6s %-8s %s/%s  scan: %s\n", p.Name, p.Health, tower.HumanBytes(p.Alloc), tower.HumanBytes(p.Size), scan)
	}
	for _, v := range st.VMs {
		fmt.Fprintf(&b, "vm    %-12s %-9s %s  %d vCPU  hostdevs %v\n", v.Name, v.State, tower.HumanBytes(v.MemoryKiB*1024), v.VCPUs, v.Hostdevs)
	}
	nsnap := 0
	for _, d := range st.Datasets {
		nsnap += len(d.Snapshots)
	}
	fmt.Fprintf(&b, "zfs   %d datasets, %d snapshots\n", len(st.Datasets), nsnap)
	fmt.Fprintf(&b, "vms   protected=%v isos=%s\n", c.VMs.Protected, c.VMs.ISOs)
	for _, line := range web.ShareSummary(st, towerAddr(c)) {
		fmt.Fprintln(&b, line)
	}
	if j, err := tower.JobStatus(ctx, r); err == nil {
		fmt.Fprintf(&b, "job   none=%v done=%v rc=%d %s\n", j.None, j.Done, j.RC, j.Cmd)
	}
	if c.Health.Report != "" && c.Mode == "ssh" {
		if rep, err := health.Load(c.Health.Report); err != nil {
			fmt.Fprintf(&b, "health %v\n", err)
		} else {
			ok, reasons := rep.Verdict(time.Now())
			fmt.Fprintf(&b, "health ok=%v %s\n", ok, strings.Join(reasons, "; "))
		}
	}
	var failed error
	if len(st.Errors) > 0 {
		for _, k := range slices.Sorted(maps.Keys(st.Errors)) {
			fmt.Fprintf(&b, "ERROR %s: %s\n", k, st.Errors[k])
		}
		failed = fmt.Errorf("%d section(s) failed", len(st.Errors))
	}
	if _, err := io.WriteString(w, b.String()); err != nil {
		return err
	}
	return failed
}

func hashPassword(in io.Reader, out io.Writer, cost int) error {
	fmt.Fprint(os.Stderr, "password: ")
	line, err := bufio.NewReader(in).ReadString('\n')
	if err != nil && !errors.Is(err, io.EOF) {
		return err
	}
	pw := strings.TrimRight(line, "\r\n")
	if pw == "" {
		return errors.New("empty password")
	}
	h, err := bcrypt.GenerateFromPassword([]byte(pw), cost)
	if err != nil {
		return err
	}
	fmt.Fprintln(out, string(h))
	return nil
}
