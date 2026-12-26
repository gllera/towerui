// towerui serves a small web UI for Tower (towerOS): VMs, ZFS pools, snapshots, updates and logs.
package main

import (
	"bufio"
	"bytes"
	"context"
	"crypto/tls"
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
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"time"

	"golang.org/x/crypto/bcrypt"

	"github.com/gllera/towerui/internal/config"
	"github.com/gllera/towerui/internal/health"
	"github.com/gllera/towerui/internal/runner"
	"github.com/gllera/towerui/internal/tlscert"
	"github.com/gllera/towerui/internal/tower"
	"github.com/gllera/towerui/internal/web"
)

var version = "dev"

func usage() {
	fmt.Fprintln(os.Stderr, "usage: towerui serve|check|set-password [--config PATH] | hash-password | version")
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
	case "set-password":
		err = setPassword(os.Args[2:], os.Stdin, os.Stdout, 12)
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
	path := fs.String("config", defaultConfigPath(home, systemConfig), "config file")
	_ = fs.Parse(args) // ExitOnError: a bad flag exits here
	return config.Load(*path, os.Getenv)
}

// systemConfig is the config a towerOS host's module installs.
const systemConfig = "/etc/towerui/config.toml"

// defaultConfigPath is the config read without --config: the user's, or, when there is none, the
// system's, so set-password and check need no flag on a towerOS host; with neither, the user's,
// which the error then names.
func defaultConfigPath(home, system string) string {
	user := filepath.Join(home, ".config", "towerui", "config.toml")
	if _, err := os.Stat(user); err != nil {
		if _, err := os.Stat(system); err == nil {
			return system
		}
	}
	return user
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
	if err := fillSecret(c); err != nil {
		return err
	}
	r, err := newRunner(c)
	if err != nil {
		return err
	}
	s, err := web.New(webOptions(c, r, version))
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
	name, _ := os.Hostname()
	addrs, _ := net.InterfaceAddrs() // none: the certificate names the host's name only
	ln, fp, err := listen(c, time.Now(), name, addrs)
	if err != nil {
		return err
	}
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	scheme := "http"
	if fp != "" {
		scheme = "https"
	}
	log.Printf("towerui %s listening on %s://%s (mode %s)", version, scheme, c.Listen, c.Mode)
	if fp != "" {
		log.Printf("certificate SHA-256 fingerprint %s", fp)
	}
	if c.ZFS.AutoLock || c.Shares.Repair {
		go s.RunSweeps(ctx, web.RelockEvery)
	}
	return runServer(ctx, srv, ln, drainTimeout)
}

// webOptions is what the web server is started with from c: the only path by which the config's
// [vms] protected list, the relock and repair sweeps, the share files and the login methods
// reach it. The health report is the configured one in either mode: a missing file hides the
// panel.
func webOptions(c *config.Config, r runner.Runner, version string) web.Options {
	opt := web.Options{Runner: r, Secret: c.Secret, HealthReport: c.Health.Report, AutoLock: c.ZFS.AutoLock,
		Protected: c.VMs.Protected, ISODir: c.VMs.ISOs, StateDir: c.State.Dir, Version: version,
		SharePaths: sharePaths(c), TowerAddr: towerAddr(c), ShareRepair: c.Shares.Repair}
	if c.Access.Enabled {
		opt.Access = web.NewAccessVerifier(c.Access.Team, c.Access.AUD, c.Access.Emails)
	}
	switch {
	case c.Password.Enabled && c.Password.HashFile != "":
		opt.PasswordHashFile = c.Password.HashFile
	case c.Password.Enabled:
		opt.PasswordHash = []byte(c.Password.Hash)
	}
	return opt
}

// fillSecret gives c the state directory's cookie secret, made the first time, when
// TOWERUI_COOKIE_SECRET gave none.
func fillSecret(c *config.Config) error {
	if c.Secret != nil {
		return nil
	}
	s, err := config.ReadOrMakeSecret(c.State.Dir)
	if err != nil {
		return err
	}
	c.Secret = s
	return nil
}

// certHosts are the names a self-signed certificate is made for: the listen address's host, or,
// when that is unspecified, every address of the host but loopback and link-local ones; then the
// host's name.
func certHosts(listen, hostname string, addrs []net.Addr) []string {
	host, _, err := net.SplitHostPort(listen)
	if err != nil {
		host = listen
	}
	var hosts []string
	if ip := net.ParseIP(host); host != "" && (ip == nil || !ip.IsUnspecified()) {
		hosts = append(hosts, host)
	} else {
		for _, a := range addrs {
			var ip net.IP
			switch a := a.(type) {
			case *net.IPNet:
				ip = a.IP
			case *net.IPAddr:
				ip = a.IP
			}
			if ip != nil && !ip.IsLoopback() && !ip.IsLinkLocalUnicast() {
				hosts = append(hosts, ip.String())
			}
		}
	}
	if hostname != "" && !slices.Contains(hosts, hostname) {
		hosts = append(hosts, hostname)
	}
	return hosts
}

// listen opens c's listen address. With [tls] it speaks TLS with its pair, made or made again
// first when self_signed (tlscert.Ensure, for certHosts), and returns the certificate's
// fingerprint; without, plain TCP and "".
func listen(c *config.Config, now time.Time, hostname string, addrs []net.Addr) (net.Listener, string, error) {
	if !c.TLS.Enabled() {
		ln, err := net.Listen("tcp", c.Listen)
		return ln, "", err
	}
	var cert tls.Certificate
	var err error
	if c.TLS.SelfSigned {
		hosts := certHosts(c.Listen, hostname, addrs)
		var made bool
		cert, made, err = tlscert.Ensure(c.TLS.Cert, c.TLS.Key, hosts, now)
		if made {
			log.Printf("made a self-signed certificate for %s in %s", strings.Join(hosts, ", "), c.TLS.Cert)
		}
	} else {
		cert, err = tlscert.Load(c.TLS.Cert, c.TLS.Key)
	}
	if err != nil {
		return nil, "", err
	}
	ln, err := net.Listen("tcp", c.Listen)
	if err != nil {
		return nil, "", err
	}
	return tls.NewListener(ln, &tls.Config{Certificates: []tls.Certificate{cert}, MinVersion: tls.VersionTLS12}),
		tlscert.Fingerprint(cert), nil
}

// sharePaths are the share files c names.
func sharePaths(c *config.Config) tower.SharePaths {
	return tower.SharePaths{SMB: c.Shares.SMBConf, NFS: c.Shares.NFSExports}
}

// towerAddr is the address clients reach Tower's shares at: the host of [ssh] host, or, started
// on Tower itself, its own name ("tower" when that cannot be read).
func towerAddr(c *config.Config) string {
	if c.Mode == "local" {
		if name, err := os.Hostname(); err == nil && name != "" {
			return name
		}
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
	// Ctrl-C ends the reads too: in local mode each is a process group of its own, which the terminal's
	// signal does not reach.
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	return check(ctx, c, r, os.Stdout)
}

// check gathers Tower's state once through r and prints it to w: a read-only smoke test against
// the real Tower. It fails when Tower cannot be reached or a section of the state did not read.
func check(ctx context.Context, c *config.Config, r runner.Runner, w io.Writer) error {
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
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

// setPassword is set-password: the bcrypt hash of one line of in, written to the config's
// [password] hash_file through a temporary file (0600) and a rename. The file's directory must
// exist: on a towerOS host it is the dataset, there only while it is mounted (the module's init
// script removes the mount point), and making it would put the hash on the RAM root. The server
// reads the file at each sign-in, so no restart is needed.
func setPassword(args []string, in io.Reader, out io.Writer, cost int) error {
	c, err := loadConfig(args, "set-password")
	if err != nil {
		return err
	}
	if c.Password.HashFile == "" {
		return errors.New("set-password needs [password] hash_file in the config; with [password] hash, use hash-password")
	}
	var h bytes.Buffer
	if err := hashPassword(in, &h, cost); err != nil {
		return err
	}
	if err := writeSecretFile(c.Password.HashFile, h.Bytes()); err != nil {
		return err
	}
	_, err = fmt.Fprintf(out, "password set in %s\n", c.Password.HashFile)
	return err
}

// writeSecretFile replaces name with b: a 0600 temporary file beside it, synced, then renamed.
func writeSecretFile(name string, b []byte) error {
	f, err := os.CreateTemp(filepath.Dir(name), "."+filepath.Base(name)+".*") // 0600
	if err != nil {
		return err
	}
	tmp := f.Name()
	defer func() { _ = os.Remove(tmp) }() // a no-op once renamed
	if _, err := f.Write(b); err != nil {
		_ = f.Close()
		return err
	}
	if err := f.Sync(); err != nil {
		_ = f.Close()
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	return os.Rename(tmp, name)
}
