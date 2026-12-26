package runner

import (
	"bufio"
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/ed25519"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/rsa"
	"encoding/binary"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"golang.org/x/crypto/ssh"
	"golang.org/x/crypto/ssh/knownhosts"
)

// testServer is an SSH server that answers every exec request by echoing the command line it received;
// a command line containing "fail" exits 3, and one containing "held" runs until held is closed.
// Like sshd, it keeps a session until its command ends, even once the client has closed the
// channel, and a "signal" request for KILL ends the command, unless the command line contains
// "stuck" (a process in uninterruptible sleep).
type testServer struct {
	addr      string
	hostKey   ssh.Signer
	keyPath   string
	knownPath string

	accepted  atomic.Int32 // TCP connections accepted: the dial counter
	conns     atomic.Int32 // SSH connections still open
	active    atomic.Int32
	maxActive atomic.Int32
	limit     int32       // when > 0, sessions beyond this many concurrent on one connection are rejected
	refuseAll atomic.Bool // every session open is rejected

	execs    atomic.Int32 // exec requests received
	failExec atomic.Int32 // the next exec request: execReject = refused, execDrop = connection closed on receipt, execClose = its channel closed on receipt
	signals  atomic.Int32 // signal requests received
	closed   atomic.Int32 // sessions whose channel the client closed (or whose connection went away)

	opens     atomic.Int32 // session opens received
	openDelay atomic.Int64 // when > 0, how long the server takes to answer a session open (a time.Duration)
	execDelay atomic.Int64 // when > 0, how long it takes to answer the exec of a command line containing "late"

	held chan struct{} // closed by the test: every "held" command ends then
}

const (
	execReject = 1
	execDrop   = 2
	execClose  = 3
)

func startServer(t *testing.T) *testServer { return startServerLimit(t, 0) }

// startServerLimit's server refuses a session past limit open ones, when limit is not 0, and has the host
// keys more besides its own Ed25519 one.
func startServerLimit(t *testing.T, limit int32, more ...ssh.Signer) *testServer {
	t.Helper()
	srv := &testServer{limit: limit, held: make(chan struct{})}
	_, hostPriv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	hostSigner, err := ssh.NewSignerFromKey(hostPriv)
	if err != nil {
		t.Fatal(err)
	}
	cliPub, cliPriv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	cliSSHPub, err := ssh.NewPublicKey(cliPub)
	if err != nil {
		t.Fatal(err)
	}

	conf := &ssh.ServerConfig{PublicKeyCallback: func(_ ssh.ConnMetadata, k ssh.PublicKey) (*ssh.Permissions, error) {
		if bytes.Equal(k.Marshal(), cliSSHPub.Marshal()) {
			return nil, nil
		}
		return nil, errors.New("denied")
	}}
	conf.AddHostKey(hostSigner)
	for _, k := range more {
		conf.AddHostKey(k)
	}

	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ln.Close() })
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			srv.accepted.Add(1)
			go srv.serveConn(c, conf)
		}
	}()

	dir := t.TempDir()
	block, err := ssh.MarshalPrivateKey(cliPriv, "")
	if err != nil {
		t.Fatal(err)
	}
	keyPath := filepath.Join(dir, "key")
	if err := os.WriteFile(keyPath, pem.EncodeToMemory(block), 0o600); err != nil {
		t.Fatal(err)
	}
	knownPath := filepath.Join(dir, "known_hosts")
	if err := os.WriteFile(knownPath, []byte(knownhosts.Line([]string{ln.Addr().String()}, hostSigner.PublicKey())+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	srv.addr, srv.hostKey, srv.keyPath, srv.knownPath = ln.Addr().String(), hostSigner, keyPath, knownPath
	return srv
}

func (srv *testServer) serveConn(c net.Conn, conf *ssh.ServerConfig) {
	_, chans, reqs, err := ssh.NewServerConn(c, conf)
	if err != nil {
		return
	}
	srv.conns.Add(1)
	defer srv.conns.Add(-1)
	go ssh.DiscardRequests(reqs)
	var sessions atomic.Int32 // this connection's: sshd's MaxSessions is per connection
	for nc := range chans {
		srv.opens.Add(1)
		if d := srv.openDelay.Load(); d > 0 {
			time.Sleep(time.Duration(d)) // this connection's opens wait behind it, as sshd's would
		}
		if nc.ChannelType() != "session" {
			nc.Reject(ssh.UnknownChannelType, "no")
			continue
		}
		if n := sessions.Add(1); srv.refuseAll.Load() || srv.limit > 0 && n > srv.limit {
			sessions.Add(-1)
			nc.Reject(ssh.Prohibited, "open failed")
			continue
		}
		n := srv.active.Add(1)
		for m := srv.maxActive.Load(); n > m && !srv.maxActive.CompareAndSwap(m, n); m = srv.maxActive.Load() {
		}
		end := func() {
			sessions.Add(-1)
			srv.active.Add(-1)
		}
		ch, creqs, err := nc.Accept()
		if err != nil {
			end()
			continue
		}
		go func() {
			defer srv.closed.Add(1)
			started := false
			kill := make(chan struct{})
			killed := false
			for req := range creqs {
				if req.Type == "signal" { // wants no reply
					srv.signals.Add(1)
					if bytes.Equal(req.Payload, killPayload) && !killed {
						killed = true
						close(kill)
					}
					continue
				}
				if req.Type != "exec" {
					req.Reply(false, nil)
					continue
				}
				var p struct{ Cmd string }
				ssh.Unmarshal(req.Payload, &p)
				fail := srv.failExec.Swap(0) // before the count: a test that saw this exec counted arms the next one
				srv.execs.Add(1)
				switch fail {
				case execReject:
					req.Reply(false, nil)
					continue
				case execDrop: // sshd got the command, then the link died before it answered
					c.Close()
					continue
				case execClose: // the session's channel ends with no answer; the link lives on
					ch.Close()
					continue
				}
				if strings.Contains(p.Cmd, "forky") {
					time.Sleep(150 * time.Millisecond) // slow to acknowledge the exec
				}
				if d := srv.execDelay.Load(); d > 0 && strings.Contains(p.Cmd, "late") {
					time.Sleep(time.Duration(d))
				}
				req.Reply(true, nil)
				started = true
				go runCommand(ch, p.Cmd, kill, srv.held, end)
			}
			if !started {
				end()
			}
		}()
	}
}

// killPayload is a "signal" request's payload for SIGKILL.
var killPayload = ssh.Marshal(struct{ Name string }{string(ssh.SIGKILL)})

// runCommand plays cmd on ch until it ends (a "held" one once held is closed) or kill is closed,
// then ends its session (end) and closes the channel.
func runCommand(ch ssh.Channel, cmd string, kill, held <-chan struct{}, end func()) {
	var d time.Duration
	switch {
	case strings.Contains(cmd, "held"):
		d = time.Hour // until held is closed
	case strings.Contains(cmd, "long"):
		d = 700 * time.Millisecond
	case strings.Contains(cmd, "hang"), strings.Contains(cmd, "stuck"):
		d = 3 * time.Second
	case strings.Contains(cmd, "slow"):
		d = 300 * time.Millisecond
	}
	if strings.Contains(cmd, "stuck") {
		kill = nil // uninterruptible sleep: a SIGKILL waits until it wakes
	}
	if !strings.Contains(cmd, "held") {
		held = nil
	}
	answer := func() {
		fmt.Fprint(ch, cmd)
		status := uint32(0)
		if strings.Contains(cmd, "fail") {
			status = 3
		}
		ch.SendRequest("exit-status", false, ssh.Marshal(struct{ S uint32 }{status}))
	}
	select {
	case <-time.After(d):
		answer()
	case <-held:
		answer()
	case <-kill:
	}
	end() // before the close, so a client that has seen the close never finds the session still counted
	ch.Close()
}

// eventually polls cond for up to a second.
func eventually(t *testing.T, what string, cond func() bool) {
	t.Helper()
	within(t, time.Second, what, cond)
}

// within polls cond for up to d.
func within(t *testing.T, d time.Duration, what string, cond func() bool) {
	t.Helper()
	for deadline := time.Now().Add(d); !cond(); time.Sleep(5 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatalf("still waiting for %s after %v", what, d)
		}
	}
}

func newTestSSH(t *testing.T, s *testServer) *SSH {
	t.Helper()
	return newTestSSHWith(t, s, s.addr, 0, 0)
}

// newTestSSHWith is a runner for addr with s's client key and known_hosts, a DialTimeout of dial
// and an open timer of open (zero for NewSSH's defaults). The open timer is set apart so that a
// test can give an open up early while its dials keep a budget that load cannot overrun.
func newTestSSHWith(t *testing.T, s *testServer, addr string, dial, open time.Duration) *SSH {
	t.Helper()
	r, err := NewSSH(SSHConfig{Addr: addr, User: "root", KeyPath: s.keyPath, KnownHostsPath: s.knownPath, DialTimeout: dial})
	if err != nil {
		t.Fatal(err)
	}
	if open > 0 {
		r.openTimeout = open
	}
	t.Cleanup(func() { r.Close() })
	return r
}

// silentListener listens on a free port, accepts every connection and never answers on it: a peer
// that takes TCP but never speaks SSH. It returns the address. The listener and the connections
// it accepted close with the test.
func silentListener(t *testing.T) string {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	var mu sync.Mutex
	var conns []net.Conn
	t.Cleanup(func() {
		ln.Close()
		mu.Lock()
		for _, c := range conns {
			c.Close()
		}
		mu.Unlock()
	})
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			mu.Lock()
			conns = append(conns, c)
			mu.Unlock()
		}
	}()
	return ln.Addr().String()
}

// runGivenUp runs argv with a ctx, from parent, that ends as soon as the server has the command's
// exec request: the command reaches Tower and its caller then gives up on it, as a deadline that
// falls after the open would, however long the open takes (a session that opens once its caller has
// given up never sends its command). It returns Run's error.
func runGivenUp(t *testing.T, s *testServer, r *SSH, parent context.Context, argv ...string) error {
	t.Helper()
	ctx, cancel := context.WithCancel(parent)
	defer cancel()
	before := s.execs.Load()
	errc := make(chan error, 1)
	go func() {
		_, err := r.Run(ctx, argv, nil)
		errc <- err
	}()
	eventually(t, "the command to reach the server", func() bool { return s.execs.Load() > before })
	cancel()
	return <-errc
}

func TestSSHSendsQuotedCommandLine(t *testing.T) {
	t.Parallel()
	s := startServer(t)
	r := newTestSSH(t, s)
	argv := []string{"virsh", "start", "Desktop 11", "it's"}
	res, err := r.Run(context.Background(), argv, nil)
	if err != nil || res.Exit != 0 {
		t.Fatalf("run: %v %+v", err, res)
	}
	if string(res.Stdout) != Join(argv) {
		t.Fatalf("server saw %q, want %q", res.Stdout, Join(argv))
	}
}

func TestSSHExitStatus(t *testing.T) {
	t.Parallel()
	s := startServer(t)
	res, err := newTestSSH(t, s).Run(context.Background(), []string{"fail"}, nil)
	if err != nil || res.Exit != 3 {
		t.Fatalf("got %+v, %v", res, err)
	}
}

func TestSSHUnknownHostKeyIsTransport(t *testing.T) {
	t.Parallel()
	s := startServer(t)
	_, otherPriv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	other, err := ssh.NewSignerFromKey(otherPriv)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(s.knownPath, []byte(knownhosts.Line([]string{s.addr}, other.PublicKey())+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	_, err = newTestSSH(t, s).Run(context.Background(), []string{"true"}, nil)
	if !errors.Is(err, ErrTransport) {
		t.Fatalf("got %v, want ErrTransport", err)
	}
}

// Tower has a host key of each type (RSA, ECDSA and Ed25519), and known_hosts may hold one of them: a
// single ssh connection leaves it the Ed25519 one alone. Tower is asked for a key of a type the file
// has for its address, however the line names it, and a key it does not hold is refused all the same.
func TestSSHAsksForAHostKeyKnownHostsHas(t *testing.T) {
	t.Parallel()
	signer := func(key any, err error) ssh.Signer {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
		s, err := ssh.NewSignerFromKey(key)
		if err != nil {
			t.Fatal(err)
		}
		return s
	}
	ec := signer(ecdsa.GenerateKey(elliptic.P256(), rand.Reader))
	rs := signer(rsa.GenerateKey(rand.Reader, 2048))
	stale := signer(rsa.GenerateKey(rand.Reader, 2048))
	_, caKey, err := ed25519.GenerateKey(rand.Reader)
	ca := signer(caKey, err)
	cert := &ssh.Certificate{Key: ec.PublicKey(), CertType: ssh.HostCert, ValidPrincipals: []string{"127.0.0.1"}, ValidBefore: ssh.CertTimeInfinity}
	if err := cert.SignCert(rand.Reader, ca); err != nil {
		t.Fatal(err)
	}
	certified, err := ssh.NewCertSigner(cert, ec)
	if err != nil {
		t.Fatal(err)
	}
	plain, withCert := startServerLimit(t, 0, ec, rs), startServerLimit(t, 0, ec, rs, certified)
	line := func(k ssh.PublicKey, hosts ...string) string { return knownhosts.Line(hosts, k) + "\n" }
	for _, tc := range []struct {
		name  string
		s     *testServer
		known func(addr, port string, own ssh.PublicKey) string
		want  string // the refusal; "" is a run that works
	}{
		{"Ed25519 alone", plain, func(addr, _ string, own ssh.PublicKey) string { return line(own, addr) }, ""},
		{"RSA alone", plain, func(addr, _ string, _ ssh.PublicKey) string { return line(rs.PublicKey(), addr) }, ""},
		{"ECDSA alone", plain, func(addr, _ string, _ ssh.PublicKey) string { return line(ec.PublicKey(), addr) }, ""},
		{"all three", plain, func(addr, _ string, own ssh.PublicKey) string {
			return line(rs.PublicKey(), addr) + line(ec.PublicKey(), addr) + line(own, addr)
		}, ""},
		{"ECDSA beside a stale RSA key", plain, func(addr, _ string, _ ssh.PublicKey) string {
			return line(stale.PublicKey(), addr) + line(ec.PublicKey(), addr)
		}, ""},
		{"ECDSA beside an RSA authority", plain, func(addr, _ string, _ ssh.PublicKey) string {
			return "@cert-authority " + line(stale.PublicKey(), addr) + line(ec.PublicKey(), addr)
		}, ""},
		{"ECDSA beside a revoked RSA key", plain, func(addr, _ string, _ ssh.PublicKey) string {
			return "@revoked " + line(rs.PublicKey(), "*") + line(rs.PublicKey(), addr) + line(ec.PublicKey(), addr)
		}, ""},
		{"a hashed name", plain, func(addr, _ string, own ssh.PublicKey) string {
			return line(own, knownhosts.HashHostname(knownhosts.Normalize(addr)))
		}, ""},
		{"a pattern", plain, func(_, port string, own ssh.PublicKey) string { return line(own, "[127.0.0.*]:"+port) }, ""},
		{"an ECDSA key of another port", plain, func(addr, _ string, own ssh.PublicKey) string {
			return line(ec.PublicKey(), "[127.0.0.1]:1") + line(own, addr)
		}, ""},
		{"a certificate's authority", withCert, func(addr, _ string, _ ssh.PublicKey) string {
			return "@cert-authority " + line(ca.PublicKey(), addr)
		}, ""},
		{"another Ed25519 key", plain, func(addr, _ string, _ ssh.PublicKey) string { return line(ca.PublicKey(), addr) }, "key mismatch"},
		{"a revoked key", plain, func(addr, _ string, own ssh.PublicKey) string {
			return line(own, addr) + "@revoked " + line(own, "*")
		}, "key is revoked"},
		{"no line of its address", plain, func(_, _ string, own ssh.PublicKey) string { return line(own, "[127.0.0.1]:1") }, "key is unknown"},
	} {
		_, port, err := net.SplitHostPort(tc.s.addr)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(tc.s.knownPath, []byte(tc.known(tc.s.addr, port, tc.s.hostKey.PublicKey())), 0o600); err != nil {
			t.Fatal(err)
		}
		r := newTestSSH(t, tc.s)
		_, err = r.Run(context.Background(), []string{"quick"}, nil)
		switch {
		case tc.want == "" && err != nil:
			t.Errorf("%s: %v", tc.name, err)
		case tc.want != "" && (!errors.Is(err, ErrTransport) || !strings.Contains(err.Error(), tc.want)):
			t.Errorf("%s: got %v, want %q", tc.name, err, tc.want)
		}
	}
}

// Within the types known_hosts holds, and within the rest, Tower is asked in x/crypto's own order, so a
// file whose first match there was right is never refused for another line of it. x/crypto does not
// export that order: it is read off the wire, from a client whose file has no line of the address.
func TestSSHKeepsTheLibrarysHostKeyOrder(t *testing.T) {
	t.Parallel()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ln.Close() })
	s := startServer(t)
	offered := func(known ...string) []string {
		t.Helper()
		if err := os.WriteFile(s.knownPath, []byte(strings.Join(known, "\n")+"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		r := newTestSSHWith(t, s, ln.Addr().String(), 5*time.Second, 0)
		go r.Run(context.Background(), []string{"x"}, nil)
		c, err := ln.Accept()
		if err != nil {
			t.Fatal(err)
		}
		defer c.Close()
		if _, err := c.Write([]byte("SSH-2.0-test\r\n")); err != nil {
			t.Fatal(err)
		}
		in := bufio.NewReader(c)
		if _, err := in.ReadString('\n'); err != nil {
			t.Fatal(err)
		}
		head := make([]byte, 5) // the packet's length and its padding's
		if _, err := io.ReadFull(in, head); err != nil {
			t.Fatal(err)
		}
		packet := make([]byte, binary.BigEndian.Uint32(head)-1)
		if _, err := io.ReadFull(in, packet); err != nil {
			t.Fatal(err)
		}
		var kexInit struct {
			Cookie   [16]byte `sshtype:"20"`
			Kex      []string
			HostKeys []string
			Rest     []byte `ssh:"rest"`
		}
		if err := ssh.Unmarshal(packet[:len(packet)-int(head[4])], &kexInit); err != nil {
			t.Fatal(err)
		}
		return kexInit.HostKeys
	}
	line := func(key any, err error) string {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
		k, err := ssh.NewSignerFromKey(key)
		if err != nil {
			t.Fatal(err)
		}
		return knownhosts.Line([]string{ln.Addr().String()}, k.PublicKey())
	}
	own := offered(knownhosts.Line([]string{"[127.0.0.1]:1"}, s.hostKey.PublicKey()))
	_, ed, err := ed25519.GenerateKey(rand.Reader)
	every := []string{line(ed, err), line(rsa.GenerateKey(rand.Reader, 2048))}
	for _, c := range []elliptic.Curve{elliptic.P256(), elliptic.P384(), elliptic.P521()} {
		every = append(every, line(ecdsa.GenerateKey(c, rand.Reader)))
	}
	if got := offered(every...); !slices.Equal(got, own) {
		t.Errorf("with a key of each type known:\n%q\nx/crypto's own:\n%q", got, own)
	}
	first := slices.DeleteFunc(slices.Clone(own), func(a string) bool { return !strings.Contains(a, "-cert") && a != ssh.KeyAlgoED25519 })
	rest := slices.DeleteFunc(slices.Clone(own), func(a string) bool { return slices.Contains(first, a) })
	if got, want := offered(every[0]), slices.Concat(first, rest); !slices.Equal(got, want) {
		t.Errorf("with an Ed25519 key known:\n%q\nwant:\n%q", got, want)
	}
}

// A connection whose transport has ended is no longer handed out: once the runner has seen the end,
// the next Run dials a fresh connection. A Run that comes sooner opens on the dead connection, which
// x/crypto/ssh fails at once, even for an open sent as the transport ends, and then dials a fresh
// one. Either way the Run takes well under the open timer and dials once.
func TestSSHReconnectsAfterDrop(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		noticed bool // the Run waits until the runner has stopped handing the dead connection out
	}{
		{"noticed first", true},
		{"at once", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			s := startServer(t)
			r := newTestSSH(t, s)
			if _, err := r.Run(context.Background(), []string{"one"}, nil); err != nil {
				t.Fatal(err)
			}
			r.mu.Lock()
			c := r.client
			r.mu.Unlock()
			c.Close() // the connection dies under us, as when Tower reboots
			if tc.noticed {
				eventually(t, "the runner to stop handing out the dead connection", func() bool {
					r.mu.Lock()
					defer r.mu.Unlock()
					return r.client != c
				})
			}
			start := time.Now()
			res, err := r.Run(context.Background(), []string{"two"}, nil)
			if err != nil || string(res.Stdout) != Join([]string{"two"}) {
				t.Fatalf("after drop: %+v, %v", res, err)
			}
			if d := time.Since(start); d > r.openTimeout/2 {
				t.Fatalf("the Run took %v: it waited on the dead connection", d)
			}
			if n := s.accepted.Load(); n != 2 {
				t.Fatalf("dialed %d times, want 2", n)
			}
		})
	}
}

// blackholeProxy forwards TCP to target until blackhole() is called, after which it keeps both
// connections open but moves no more bytes: a peer that silently stopped answering.
type blackholeProxy struct {
	addr string
	mu   sync.Mutex
	gen  int // bumped by blackhole(); connections made before it are dead, later ones are fine
}

func (p *blackholeProxy) blackhole() {
	p.mu.Lock()
	p.gen++
	p.mu.Unlock()
}

func (p *blackholeProxy) isDead(born int) bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	return born < p.gen
}

func startBlackholeProxy(t *testing.T, target string) *blackholeProxy {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	p := &blackholeProxy{addr: ln.Addr().String()}
	var conns []net.Conn
	var cmu sync.Mutex
	t.Cleanup(func() {
		ln.Close()
		cmu.Lock()
		for _, c := range conns {
			c.Close()
		}
		cmu.Unlock()
	})
	pipe := func(dst, src net.Conn, born int) {
		buf := make([]byte, 4096)
		for {
			n, err := src.Read(buf)
			if n > 0 {
				if p.isDead(born) {
					continue // swallow
				}
				if _, werr := dst.Write(buf[:n]); werr != nil {
					return
				}
			}
			if err != nil {
				return
			}
		}
	}
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			u, err := net.Dial("tcp", target)
			if err != nil {
				c.Close()
				continue
			}
			p.mu.Lock()
			born := p.gen
			p.mu.Unlock()
			cmu.Lock()
			conns = append(conns, c, u)
			cmu.Unlock()
			go pipe(u, c, born)
			go pipe(c, u, born)
		}
	}()
	return p
}

func TestSSHBlackholedConnectionTimesOutAndRecovers(t *testing.T) {
	t.Parallel()
	// Recovery depends on the open/start timer (here 400ms), not on the caller's ctx: a caller whose
	// ctx ends first leaves the timer running, and it drops the silent link and gives the open's
	// count back on its own, with no later Run needed. The dials get 10 s, so that a loaded machine
	// cannot make one overrun its timeout.
	for _, tc := range []struct {
		name   string
		ctx    time.Duration
		retry  int // further Runs allowed to fail before one must succeed
		maxDur time.Duration
	}{
		{"ctx outlives timer", time.Second, 0, 900 * time.Millisecond},
		{"ctx ends first", 150 * time.Millisecond, 2, 350 * time.Millisecond},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := startServer(t)
			p := startBlackholeProxy(t, s.addr)
			if err := os.WriteFile(s.knownPath, []byte(knownhosts.Line([]string{p.addr}, s.hostKey.PublicKey())+"\n"), 0o600); err != nil {
				t.Fatal(err)
			}
			r := newTestSSHWith(t, s, p.addr, 10*time.Second, 400*time.Millisecond)
			if _, err := r.Run(context.Background(), []string{"one"}, nil); err != nil {
				t.Fatal(err)
			}
			r.mu.Lock()
			c := r.client
			r.mu.Unlock()
			p.blackhole() // only the existing connection dies; a new one works
			ctx, cancel := context.WithTimeout(context.Background(), tc.ctx)
			defer cancel()
			start := time.Now()
			_, err := r.Run(ctx, []string{"two"}, nil)
			if !errors.Is(err, ErrTransport) {
				t.Fatalf("got %v, want ErrTransport", err)
			}
			if d := time.Since(start); d > tc.maxDur {
				t.Fatalf("Run took %v, want <= %v", d, tc.maxDur)
			}
			within(t, 2*time.Second, "the open timer to drop the silent link its caller left", func() bool {
				r.mu.Lock()
				defer r.mu.Unlock()
				return r.client != c && c.open == 0
			})
			for i := 0; ; i++ {
				res, err := r.Run(context.Background(), []string{"three"}, nil)
				if err == nil {
					if string(res.Stdout) != Join([]string{"three"}) {
						t.Fatalf("got %+v", res)
					}
					break
				}
				if i >= tc.retry {
					t.Fatalf("no recovery after %d further runs: %v", i+1, err)
				}
			}
			if n := s.accepted.Load(); n != 2 {
				t.Fatalf("accepted %d connections, want 2 (one reconnect)", n)
			}
		})
	}
}

func TestSSHSilentPeerHandshakeTimesOut(t *testing.T) {
	t.Parallel()
	r := newTestSSHWith(t, startServer(t), silentListener(t), 500*time.Millisecond, 0)
	start := time.Now()
	_, err := r.Run(context.Background(), []string{"x"}, nil)
	if !errors.Is(err, ErrTransport) {
		t.Fatalf("got %v, want ErrTransport", err)
	}
	if d := time.Since(start); d > 2*time.Second {
		t.Fatalf("handshake took %v with a 500ms DialTimeout", d)
	}
}

func TestSSHTimeoutOfOneRunDoesNotKillSiblings(t *testing.T) {
	t.Parallel()
	s := startServer(t)
	r := newTestSSH(t, s)
	if _, err := r.Run(context.Background(), []string{"warm"}, nil); err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
		defer cancel()
		if _, err := r.Run(ctx, []string{"hang"}, nil); !errors.Is(err, ErrTransport) {
			t.Errorf("hang: got %v, want ErrTransport", err)
		}
	}()
	time.Sleep(50 * time.Millisecond)
	res, err := r.Run(context.Background(), []string{"slow"}, nil) // spans the other's deadline
	wg.Wait()
	if err != nil || res.Exit != 0 || string(res.Stdout) != Join([]string{"slow"}) {
		t.Fatalf("sibling: %+v, %v", res, err)
	}
	if n := s.accepted.Load(); n != 1 {
		t.Fatalf("dialed %d times, want 1", n)
	}
}

func TestSSHPreCancelledRunLeavesClientAlone(t *testing.T) {
	t.Parallel()
	s := startServer(t)
	r := newTestSSH(t, s)
	if _, err := r.Run(context.Background(), []string{"one"}, nil); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := r.Run(ctx, []string{"two"}, nil); !errors.Is(err, ErrTransport) {
		t.Fatalf("got %v, want ErrTransport", err)
	}
	if _, err := r.Run(context.Background(), []string{"three"}, nil); err != nil {
		t.Fatal(err)
	}
	if n := s.accepted.Load(); n != 1 {
		t.Fatalf("dialed %d times, want 1", n)
	}
}

func TestSSHCapsInFlightSessions(t *testing.T) {
	t.Parallel()
	s := startServerLimit(t, 10) // like sshd MaxSessions 10
	r := newTestSSH(t, s)
	var wg sync.WaitGroup
	for i := 0; i < 13; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if res, err := r.Run(context.Background(), []string{"slow"}, nil); err != nil || res.Exit != 0 {
				t.Errorf("run: %+v, %v", res, err)
			}
		}()
	}
	wg.Wait()
	if m := s.maxActive.Load(); m > maxInFlight {
		t.Fatalf("server saw %d concurrent sessions, cap is %d", m, maxInFlight)
	}
	if n := s.accepted.Load(); n != 1 {
		t.Fatalf("dialed %d times, want 1", n)
	}
}

// A redial retires the old connection, not the commands on it: the sessions in flight there run to
// their end, and it is closed after the last of them.
func TestSSHRedialLeavesSessionsInFlightAlone(t *testing.T) {
	t.Parallel()
	s := startServerLimit(t, 2)
	r := newTestSSH(t, s)
	var wg sync.WaitGroup
	for i := 0; i < 2; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if res, err := r.Run(context.Background(), []string{"long"}, nil); err != nil || res.Exit != 0 {
				t.Errorf("long: %+v, %v", res, err)
			}
		}()
	}
	eventually(t, "both long sessions to open", func() bool { return s.active.Load() == 2 })
	if res, err := r.Run(context.Background(), []string{"after"}, nil); err != nil || res.Exit != 0 {
		t.Fatalf("after: %+v, %v", res, err)
	}
	if n := s.accepted.Load(); n != 2 {
		t.Fatalf("dialed %d times, want 2 (one redial)", n)
	}
	if n := s.conns.Load(); n != 2 {
		t.Fatalf("%d connections open, want 2: the old one carries two sessions still running", n)
	}
	wg.Wait()
	eventually(t, "the old connection to close after its last session", func() bool { return s.conns.Load() == 1 })
}

// Reads stuck in uninterruptible sleep outlive their deadline and the SIGKILL, and sshd keeps their
// sessions: the connection's slots fill although this runner has nothing open on it. The next open
// is refused, and Run moves to a fresh connection, with a fresh budget, instead of failing.
func TestSSHRedialsOnceOnARefusalItDidNotCause(t *testing.T) {
	t.Parallel()
	s := startServerLimit(t, 2)
	r := newTestSSH(t, s)
	if _, err := r.Run(context.Background(), []string{"warm"}, nil); err != nil { // the dial is not the reads' budget
		t.Fatal(err)
	}
	for i := 0; i < 2; i++ {
		if err := runGivenUp(t, s, r, WithRead(context.Background()), "stuck"); !errors.Is(err, ErrTransport) {
			t.Fatalf("stuck: got %v, want ErrTransport", err)
		}
	}
	eventually(t, "the server to hold both stuck sessions, closed by the client", func() bool {
		return s.closed.Load() == 3 && s.active.Load() == 2
	})
	res, err := r.Run(context.Background(), []string{"after"}, nil)
	if err != nil || string(res.Stdout) != Join([]string{"after"}) {
		t.Fatalf("after: %+v, %v", res, err)
	}
	if n := s.accepted.Load(); n != 2 {
		t.Fatalf("dialed %d times, want 2 (one redial)", n)
	}
	eventually(t, "the old connection, with nothing of ours on it, to close", func() bool { return s.conns.Load() == 1 })
}

// An sshd that refuses every session gets one redial for the whole burst of refusals, never one per
// refusal: the connection dialled for it is kept while it refuses too. Once a session opens, the
// next refusal starts a new burst.
func TestSSHRefusalRedialsOncePerBurst(t *testing.T) {
	t.Parallel()
	s := startServer(t)
	s.refuseAll.Store(true)
	r := newTestSSH(t, s)
	var wg sync.WaitGroup
	for i := 0; i < 5; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if _, err := r.Run(context.Background(), []string{"refused"}, nil); !errors.Is(err, ErrTransport) {
				t.Errorf("got %v, want ErrTransport", err)
			}
		}()
	}
	wg.Wait()
	for i := 0; i < 3; i++ {
		if _, err := r.Run(context.Background(), []string{"refused"}, nil); !errors.Is(err, ErrTransport) {
			t.Fatalf("got %v, want ErrTransport", err)
		}
	}
	if n := s.accepted.Load(); n != 2 {
		t.Fatalf("dialed %d times, want 2 (one redial for the burst)", n)
	}
	s.refuseAll.Store(false)
	if _, err := r.Run(context.Background(), []string{"opens"}, nil); err != nil {
		t.Fatal(err)
	}
	s.refuseAll.Store(true)
	if _, err := r.Run(context.Background(), []string{"refused"}, nil); !errors.Is(err, ErrTransport) {
		t.Fatalf("got %v, want ErrTransport", err)
	}
	if n := s.accepted.Load(); n != 3 {
		t.Fatalf("dialed %d times, want 3 (one redial for the second burst)", n)
	}
}

// A refusal while this runner itself has sshd's MaxSessions open on the connection is its own
// doing, not a stale session's: the connection is kept.
func TestSSHRefusalAtItsOwnLimitKeepsConnection(t *testing.T) {
	t.Parallel()
	s := startServer(t)
	r := newTestSSH(t, s)
	if _, err := r.Run(context.Background(), []string{"warm"}, nil); err != nil {
		t.Fatal(err)
	}
	r.mu.Lock()
	r.client.open = sshdMaxSessions // as if every slot held one of this runner's sessions
	r.mu.Unlock()
	s.refuseAll.Store(true)
	if _, err := r.Run(context.Background(), []string{"refused"}, nil); !errors.Is(err, ErrTransport) {
		t.Fatalf("got %v, want ErrTransport", err)
	}
	if n := s.accepted.Load(); n != 1 {
		t.Fatalf("dialed %d times, want 1", n)
	}
}

// A read still running at its deadline is killed (a "signal" request for KILL before the close), so
// sshd frees its session instead of keeping it until the command ends on its own.
func TestSSHKillsATimedOutRead(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct{ name, cmd string }{
		{"running", "hang"},
		{"started after its deadline", "forky hang"}, // the exec is acknowledged 150ms in, after the ctx ends
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := startServer(t)
			r := newTestSSH(t, s)
			if _, err := r.Run(context.Background(), []string{"warm"}, nil); err != nil { // the dial is not the read's budget
				t.Fatal(err)
			}
			if err := runGivenUp(t, s, r, WithRead(context.Background()), tc.cmd); !errors.Is(err, ErrTransport) {
				t.Fatalf("got %v, want ErrTransport", err)
			}
			eventually(t, "the server to free the read's session", func() bool { return s.active.Load() == 0 })
			if n := s.signals.Load(); n != 1 {
				t.Fatalf("server got %d signal requests, want 1", n)
			}
		})
	}
}

// A command not marked as a read is never signalled: a mutation past its deadline keeps running on
// Tower, under the lock. Nor is a read that ends in time.
func TestSSHNeverSignalsAnUnmarkedCommand(t *testing.T) {
	t.Parallel()
	s := startServer(t)
	r := newTestSSH(t, s)
	if _, err := r.Run(context.Background(), []string{"warm"}, nil); err != nil { // the dial is not the command's budget
		t.Fatal(err)
	}
	if err := runGivenUp(t, s, r, context.Background(), "hang"); !errors.Is(err, ErrStillRunning) || !errors.Is(err, ErrTransport) {
		t.Fatalf("got %v, want ErrStillRunning, an ErrTransport", err)
	}
	if res, err := r.Run(WithRead(context.Background()), []string{"quick"}, nil); err != nil || res.Exit != 0 {
		t.Fatalf("quick: %+v, %v", res, err)
	}
	// A signal would reach the server before its session's close.
	eventually(t, "the client to close all three sessions", func() bool { return s.closed.Load() == 3 })
	if n := s.signals.Load(); n != 0 {
		t.Fatalf("server got %d signal requests, want none", n)
	}
	if n := s.active.Load(); n != 1 {
		t.Fatalf("server holds %d sessions, want 1: the timed-out command is still running", n)
	}
}

func TestSSHWaiterObeysOwnContextDuringDial(t *testing.T) {
	t.Parallel()
	r := newTestSSHWith(t, startServer(t), silentListener(t), time.Second, 0)
	first := make(chan error, 1)
	go func() { _, err := r.Run(context.Background(), []string{"x"}, nil); first <- err }()
	time.Sleep(100 * time.Millisecond) // first Run is now dialing against the silent peer
	ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
	defer cancel()
	start := time.Now()
	_, err := r.Run(ctx, []string{"y"}, nil)
	if !errors.Is(err, ErrTransport) {
		t.Fatalf("got %v, want ErrTransport", err)
	}
	if d := time.Since(start); d > 600*time.Millisecond { // a waiter on the 1s dial would take ~0.9s
		t.Fatalf("waiter took %v, its own deadline was 200ms", d)
	}
	closed := make(chan struct{})
	go func() { r.Close(); close(closed) }()
	select {
	case <-closed:
	case <-time.After(time.Second):
		t.Fatal("Close blocked behind a dial")
	}
	select { // the queued dial's failure reaches the first Run
	case err := <-first:
		if !errors.Is(err, ErrTransport) {
			t.Fatalf("first: %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("first Run never returned")
	}
}

// A Run whose budget queueing has eaten ends with its own ctx, and the link it was opening a
// session on stays: forky waits for one of the 8 slots, gets it with 100 ms of its 400 ms at most,
// and the exec reply takes 150 ms.
func TestSSHQueueingDoesNotMakeTheLinkSuspect(t *testing.T) {
	t.Parallel()
	s := startServer(t)
	r := newTestSSH(t, s)
	var wg sync.WaitGroup
	release := sync.OnceFunc(func() { close(s.held) })
	defer func() { release(); wg.Wait() }() // the held runs report through t: none outlives the test
	for range maxInFlight {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if res, err := r.Run(context.Background(), []string{"held"}, nil); err != nil || res.Exit != 0 {
				t.Errorf("held: %+v, %v", res, err)
			}
		}()
	}
	eventually(t, "the 8 runs to take every slot", func() bool { return s.active.Load() == maxInFlight })
	ctx, cancel := context.WithTimeout(context.Background(), 400*time.Millisecond)
	defer cancel()
	time.AfterFunc(300*time.Millisecond, release) // the slots free up 300 ms into forky's budget
	if _, err := r.Run(ctx, []string{"forky"}, nil); !errors.Is(err, ErrTransport) {
		t.Errorf("forky: got %v, want ErrTransport", err)
	}
	wg.Wait()
	if n := s.accepted.Load(); n != 1 {
		t.Fatalf("dialed %d times, want 1 (a queued Run's expiry must not drop the link)", n)
	}
}

// A command is never run twice: when the exec request fails after it may have reached sshd (refused,
// or the link died before the reply), Run reports the error instead of redialling and resending it.
func TestSSHNeverResendsAFailedExec(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		mode  int32
		dials int32 // connections after the failed Run and one more: a refusal keeps the link
	}{
		{"refused", execReject, 1},
		{"link dropped", execDrop, 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := startServer(t)
			r := newTestSSH(t, s)
			s.failExec.Store(tc.mode)
			if _, err := r.Run(context.Background(), []string{"once"}, nil); !errors.Is(err, ErrTransport) {
				t.Fatalf("got %v, want ErrTransport", err)
			}
			if n := s.execs.Load(); n != 1 {
				t.Fatalf("server saw %d exec requests for one Run, want 1", n)
			}
			if res, err := r.Run(context.Background(), []string{"after"}, nil); err != nil || string(res.Stdout) != Join([]string{"after"}) {
				t.Fatalf("after: %+v, %v", res, err)
			}
			if n := s.accepted.Load(); n != tc.dials {
				t.Fatalf("dialed %d times, want %d", n, tc.dials)
			}
		})
	}
}

// An exec request lost with the link (Session.Start returns io.EOF) retires the connection: the
// next Run dials a fresh one at once, rather than trying the dead link first. Nothing is resent.
func TestSSHRetiresTheConnectionAnExecWasLostWith(t *testing.T) {
	t.Parallel()
	s := startServer(t)
	r := newTestSSH(t, s)
	s.failExec.Store(execDrop)
	if _, err := r.Run(context.Background(), []string{"once"}, nil); !errors.Is(err, ErrTransport) {
		t.Fatalf("got %v, want ErrTransport", err)
	}
	r.mu.Lock()
	c := r.client
	r.mu.Unlock()
	if c != nil {
		t.Fatal("the connection the exec was lost with is still handed out")
	}
	start := time.Now()
	if res, err := r.Run(context.Background(), []string{"after"}, nil); err != nil || string(res.Stdout) != Join([]string{"after"}) {
		t.Fatalf("after: %+v, %v", res, err)
	}
	if d := time.Since(start); d > 2*time.Second {
		t.Fatalf("the next Run took %v: it waited on the dead link", d)
	}
	if n, m := s.execs.Load(), s.accepted.Load(); n != 2 || m != 2 {
		t.Fatalf("%d exec requests and %d dials, want 2 and 2", n, m)
	}
}

// A changing command that was sent, and whose end was not seen, is an Unseen: it may have run. One that
// never left, and a read, which changes nothing, are plain transport failures.
func TestSSHSaysWhenACommandMayHaveRun(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		cmd    string
		read   bool
		prep   func(s *testServer, r *SSH)
		unseen bool
	}{
		{"the link lost before the exec's answer", "once", false, func(s *testServer, _ *SSH) { s.failExec.Store(execDrop) }, true},
		{"the same, a read", "once", true, func(s *testServer, _ *SSH) { s.failExec.Store(execDrop) }, false},
		{"the exec unanswered at the open timer", "late", false, func(s *testServer, r *SSH) {
			s.execDelay.Store(int64(time.Second))
			r.openTimeout = 300 * time.Millisecond
		}, true},
		{"the link lost while it ran", "hang", false, func(s *testServer, r *SSH) {
			go func() {
				for s.execs.Load() < 2 {
					time.Sleep(5 * time.Millisecond)
				}
				time.Sleep(50 * time.Millisecond) // the exec is answered, and the command runs
				r.Close()
			}()
		}, true},
		{"never sent", "once", false, func(s *testServer, _ *SSH) { s.refuseAll.Store(true) }, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			s := startServer(t)
			r := newTestSSH(t, s)
			ctx := context.Background()
			if _, err := r.Run(ctx, []string{"warm"}, nil); err != nil {
				t.Fatal(err)
			}
			tc.prep(s, r)
			if tc.read {
				ctx = WithRead(ctx)
			}
			if _, err := r.Run(ctx, []string{tc.cmd}, nil); !errors.Is(err, ErrTransport) || isUnseen(err) != tc.unseen {
				t.Fatalf("got %v, want an ErrTransport, Unseen: %v", err, tc.unseen)
			}
		})
	}
}

// The connection is retired, not dropped: an exec whose session ends with no answer on a link that
// lives on (an EOF too) leaves the sessions in flight there to their end, and the connection closes
// after the last of them.
func TestSSHAnExecLostOnALiveLinkLeavesItsSiblingsAlone(t *testing.T) {
	t.Parallel()
	s := startServer(t)
	r := newTestSSH(t, s)
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		if res, err := r.Run(context.Background(), []string{"long"}, nil); err != nil || res.Exit != 0 {
			t.Errorf("long: %+v, %v", res, err)
		}
	}()
	eventually(t, "the long command to start", func() bool { return s.execs.Load() == 1 })
	s.failExec.Store(execClose)
	if _, err := r.Run(context.Background(), []string{"once"}, nil); !errors.Is(err, ErrTransport) {
		t.Fatalf("got %v, want ErrTransport", err)
	}
	if res, err := r.Run(context.Background(), []string{"after"}, nil); err != nil || res.Exit != 0 {
		t.Fatalf("after: %+v, %v", res, err)
	}
	if n := s.accepted.Load(); n != 2 {
		t.Fatalf("dialed %d times, want 2: the next Run takes a fresh connection", n)
	}
	wg.Wait()
	eventually(t, "the retired connection to close after its last session", func() bool { return s.conns.Load() == 1 })
}

// lateOpen starts a long command on r's connection, then a Run whose session open the server
// answers only after delay, and retires the connection while that open is in flight, as another
// Run's refusal would: the open timer's drop then leaves the connection alone. It returns the
// retired connection and the late Run's error, once the long command has ended.
func lateOpen(t *testing.T, s *testServer, r *SSH, delay time.Duration) (*conn, error) {
	t.Helper()
	if _, err := r.Run(context.Background(), []string{"warm"}, nil); err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		if res, err := r.Run(context.Background(), []string{"long"}, nil); err != nil || res.Exit != 0 {
			t.Errorf("long: %+v, %v", res, err)
		}
	}()
	eventually(t, "the long session to open", func() bool { return s.active.Load() == 1 })
	s.openDelay.Store(int64(delay))
	r.mu.Lock()
	c := r.client
	r.mu.Unlock()
	late := make(chan error, 1)
	go func() {
		_, err := r.Run(context.Background(), []string{"late"}, nil)
		late <- err
	}()
	eventually(t, "the late open to reach the server", func() bool { return s.opens.Load() == 3 })
	r.retire(c) // the late open is counted on c, so retire does not close it
	err := <-late
	wg.Wait()
	return c, err
}

// lateCase is a session the server answers only after start has given it up: its open, or with exec
// the exec of its command, is answered delay in, and start's timer (openTimeout) is timer. With
// cancel the caller's ctx ends first: before start when the open is late, or once the server has
// the exec when the exec is.
type lateCase struct {
	name         string
	exec         bool
	timer, delay time.Duration
	cancel       bool
	want         error // start's error
}

// lateCases gives the session up by its timer, by the caller's ctx and then the timer, and by the
// ctx alone, with the answer still due before the timer.
func lateCases(exec bool) []lateCase {
	return []lateCase{
		{"timer", exec, 500 * time.Millisecond, time.Second, false, errOpenTimeout},
		{"ctx, then timer", exec, 500 * time.Millisecond, time.Second, true, context.Canceled},
		{"ctx", exec, 3 * time.Second, time.Second, true, context.Canceled},
	}
}

// giveUpLate opens a session for cmd as Run does (getClient, then start) on a connection that a
// "held" sibling keeps open, with the server answering as tc says, and returns the server, a func
// that ends the sibling (the test's cleanup does too) and start's error. The connection is retired
// before the open, as another Run's refusal would retire it, so the timer's drop leaves it to the
// sibling.
func giveUpLate(t *testing.T, tc lateCase, read bool, cmd string) (*testServer, func(), error) {
	t.Helper()
	s := startServer(t)
	r := newTestSSHWith(t, s, s.addr, 10*time.Second, tc.timer)
	var wg sync.WaitGroup
	release := sync.OnceFunc(func() { close(s.held); wg.Wait() })
	t.Cleanup(release) // the sibling reports through t: it never outlives the test
	wg.Add(1)
	go func() {
		defer wg.Done()
		if res, err := r.Run(context.Background(), []string{"held"}, nil); err != nil || res.Exit != 0 {
			t.Errorf("held: %+v, %v", res, err)
		}
	}()
	eventually(t, "the held sibling to start", func() bool { return s.execs.Load() == 1 })
	if tc.exec {
		s.execDelay.Store(int64(tc.delay))
	} else {
		s.openDelay.Store(int64(tc.delay))
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	if read {
		ctx = WithRead(ctx)
	}
	if tc.cancel && !tc.exec {
		cancel()
	}
	c, err := r.getClient(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	r.retire(c) // the open getClient counted keeps c from being closed here
	done := make(chan error, 1)
	go func() {
		var out, errb bytes.Buffer
		sess, _, err := r.start(ctx, c, cmd, nil, &out, &errb)
		if sess != nil {
			r.end(c, sess, read)
			err = errors.New("start returned the session before it was given up")
		}
		done <- err
	}()
	if tc.cancel && tc.exec {
		eventually(t, "the late exec to reach the server", func() bool { return s.execs.Load() == 2 })
		cancel()
	}
	return s, release, <-done
}

// A session answered only after start gave it up, by its timer, by the caller's ctx and then its
// timer, or by the ctx alone, is closed as soon as it comes, while the sibling it shares the
// connection with runs on: one whose open came late, and one whose exec came late, a read's
// killed. A session that opens late never sends its command: Run has reported it as not run
// (ErrTransport), so a mutation must not then run on Tower, and the server sees only the sibling's
// exec. The connection, retired meanwhile, still closes after its last session.
func TestSSHClosesASessionAnsweredAfterStartGaveItUp(t *testing.T) {
	t.Parallel()
	for _, tc := range append(lateCases(false), lateCases(true)...) {
		what := "open"
		if tc.exec {
			what = "exec"
		}
		t.Run(what+" late, "+tc.name, func(t *testing.T) {
			t.Parallel()
			s, release, err := giveUpLate(t, tc, tc.exec, "late held")
			if !errors.Is(err, tc.want) {
				t.Fatalf("start: got %v, want %v", err, tc.want)
			}
			within(t, 3*time.Second, "the session answered after start gave it up to be closed", func() bool { return s.closed.Load() == 1 })
			if !tc.exec {
				if n := s.execs.Load(); n != 1 {
					t.Fatalf("server got %d exec requests, want 1 (the sibling's): the late session sent its command", n)
				}
				if n := s.active.Load(); n != 1 {
					t.Fatalf("server holds %d sessions, want 1 (the sibling's)", n)
				}
			}
			if n := s.conns.Load(); n != 1 {
				t.Fatalf("%d connections open, want 1: the held sibling's", n)
			}
			want := int32(0) // a late open's command is a mutation, never signalled
			if tc.exec {
				want = 1 // a late exec's is a read, killed
			}
			if n := s.signals.Load(); n != want {
				t.Fatalf("server got %d signal requests, want %d", n, want)
			}
			release()
			eventually(t, "the retired connection to close after its last session", func() bool { return s.conns.Load() == 0 })
		})
	}
}

// An open Run gave up on when its timer fired no longer keeps a retired connection open, even when
// sshd never answers it: the connection closes after its last session, which fails the open.
func TestSSHAnOpenItsTimerGaveUpOnKeepsNoConnectionOpen(t *testing.T) {
	t.Parallel()
	s := startServer(t)
	r := newTestSSHWith(t, s, s.addr, 10*time.Second, 500*time.Millisecond)
	c, err := lateOpen(t, s, r, 5*time.Second) // past the test: the server never answers it here
	if !errors.Is(err, ErrTransport) || !strings.Contains(err.Error(), errOpenTimeout.Error()) {
		t.Fatalf("late: got %v, want the open to time out", err)
	}
	closed := make(chan struct{})
	go func() { _ = c.Wait(); close(closed) }()
	select {
	case <-closed:
	case <-time.After(time.Second):
		t.Fatal("the retired connection is still open after its last session")
	}
}

// getClient hands the connection out with the coming session already counted on it, under the lock
// that hands it out: a refusal that retires it before the open does not close it under the open.
func TestSSHAClientHandedOutStaysOpenForItsOpen(t *testing.T) {
	t.Parallel()
	s := startServer(t)
	r := newTestSSH(t, s)
	if _, err := r.Run(context.Background(), []string{"warm"}, nil); err != nil {
		t.Fatal(err)
	}
	c, err := r.getClient(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if !r.refused(c) {
		t.Fatal("a refusal this runner did not cause kept the connection")
	}
	sess, err := c.NewSession()
	if err != nil {
		t.Fatalf("the retired connection was closed under the coming open: %v", err)
	}
	sess.Close()
	r.release(c)
	eventually(t, "the retired connection to close after its last session", func() bool { return s.conns.Load() == 0 })
}
