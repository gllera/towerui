package runner

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"runtime"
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

func startServerLimit(t *testing.T, limit int32) *testServer {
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
	r, err := NewSSH(SSHConfig{Addr: s.addr, User: "root", KeyPath: s.keyPath, KnownHostsPath: s.knownPath})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { r.Close() })
	return r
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

// A connection whose transport has ended is no longer handed out: once the runner has seen the end,
// the next Run dials a fresh connection. A Run that comes sooner opens on the dead connection, which
// fails at once or, sent as the transport ends, is given up as it ends, and then dials a fresh one.
// Either way the Run takes well under the open timer and dials once.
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

// lostConn is a connection whose transport has ended, or ends when end is called, and on which a
// session open is never answered: what x/crypto/ssh does with an open sent as its transport ends,
// whose channel is registered once the mux has dropped its channels and whose write does not fail
// yet. The opens left waiting end with the test.
type lostConn struct {
	ssh.Conn // nil: the runner and ssh.Client call only the methods below
	ended    chan struct{}
	endOnce  sync.Once
	opens    atomic.Int32
	cleanup  chan struct{}
}

func newLostConn(t *testing.T) *lostConn {
	l := &lostConn{ended: make(chan struct{}), cleanup: make(chan struct{})}
	t.Cleanup(func() { l.end(); close(l.cleanup) })
	return l
}

// client is l as ssh.NewClient makes a client of a connection just dialled.
func (l *lostConn) client() *ssh.Client {
	chans, reqs := make(chan ssh.NewChannel), make(chan *ssh.Request)
	close(chans)
	close(reqs)
	return ssh.NewClient(l, chans, reqs)
}

func (l *lostConn) end() { l.endOnce.Do(func() { close(l.ended) }) }

func (l *lostConn) OpenChannel(string, []byte) (ssh.Channel, <-chan *ssh.Request, error) {
	l.opens.Add(1)
	<-l.cleanup
	return nil, nil, io.EOF
}

func (l *lostConn) Wait() error {
	<-l.ended
	return io.EOF
}

func (l *lostConn) Close() error {
	l.end()
	return nil
}

// An open on a connection whose transport has ended may never be answered (lostConn), so the runner
// never waits for one: once the end is seen, nothing is opened on the connection, and an open
// already waiting on it is given up as the transport ends. Either way the command goes once, on a
// fresh connection, well under the open timer.
func TestSSHNeverWaitsOnAnOpenOnAConnectionWhoseTransportEnded(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		before bool // the transport ends before the Run, and the runner has seen it end
	}{
		{"ended before the open", true},
		{"ended during the open", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			s := startServer(t)
			r := newTestSSH(t, s)
			l := newLostConn(t)
			r.mu.Lock()
			c := r.newConn(l.client()) // as a dial hands it over
			r.client = c
			r.mu.Unlock()
			if tc.before {
				l.end()
				eventually(t, "the runner to stop handing out the connection whose transport ended", func() bool {
					r.mu.Lock()
					defer r.mu.Unlock()
					return r.client != c
				})
			}
			start := time.Now()
			errc := make(chan error, 1)
			var res Result
			go func() {
				var err error
				res, err = r.Run(context.Background(), []string{"after"}, nil)
				errc <- err
			}()
			if !tc.before {
				eventually(t, "the open to wait on the connection", func() bool { return l.opens.Load() == 1 })
				l.end()
			}
			if err := <-errc; err != nil || string(res.Stdout) != Join([]string{"after"}) {
				t.Fatalf("after: %+v, %v", res, err)
			}
			if d := time.Since(start); d > r.openTimeout/2 {
				t.Fatalf("the Run took %v: it waited on the open", d)
			}
			want := int32(1) // the open sent as the transport ended: x/crypto/ssh leaves it waiting
			if tc.before {
				want = 0 // nothing is opened on a connection seen dead, so nothing waits on it
			}
			if n := l.opens.Load(); n != want {
				t.Fatalf("%d opens on the dead connection, want %d", n, want)
			}
			if n, m := s.execs.Load(), s.accepted.Load(); n != 1 || m != 1 {
				t.Fatalf("%d exec requests and %d dials, want 1 and 1", n, m)
			}
			r.mu.Lock()
			n := c.open
			r.mu.Unlock()
			if n != 0 {
				t.Fatalf("%d sessions still counted on the dead connection, want 0", n)
			}
		})
	}
}

// An open its caller gave up on before the transport ended is not waited on either: its count is
// given back as the transport ends, not at the open timer, though x/crypto/ssh never answers it.
func TestSSHAnOpenItsCallerGaveUpEndsWithTheTransport(t *testing.T) {
	t.Parallel()
	s := startServer(t)
	r := newTestSSH(t, s)
	l := newLostConn(t)
	r.mu.Lock()
	c := r.newConn(l.client())
	r.client = c
	r.mu.Unlock()
	ctx, cancel := context.WithCancel(context.Background())
	errc := make(chan error, 1)
	go func() {
		_, err := r.Run(ctx, []string{"never"}, nil)
		errc <- err
	}()
	eventually(t, "the open to wait on the connection", func() bool { return l.opens.Load() == 1 })
	cancel()
	if err := <-errc; !errors.Is(err, ErrTransport) || !strings.Contains(err.Error(), context.Canceled.Error()) {
		t.Fatalf("got %v, want the caller's cancellation", err)
	}
	l.end()
	eventually(t, "the given-up open's count to be given back", func() bool {
		r.mu.Lock()
		defer r.mu.Unlock()
		return c.open == 0
	})
	if n := s.accepted.Load(); n != 0 {
		t.Fatalf("dialed %d times, want 0", n)
	}
}

// startGoroutines returns the stacks of the goroutines that run start or one of its closures, but
// for an opener blocked in an open that is never answered (lostConn's, or x/crypto/ssh's own when
// the open is sent as the transport ends), which nothing in the runner can end.
func startGoroutines() []string {
	buf := make([]byte, 1<<20)
	for {
		n := runtime.Stack(buf, true)
		if n < len(buf) {
			buf = buf[:n]
			break
		}
		buf = make([]byte, 2*len(buf))
	}
	var left []string
	for _, g := range strings.Split(string(buf), "\n\n") {
		if strings.Contains(g, "runner.(*SSH).start") && !strings.Contains(g, "(*lostConn).OpenChannel") && !strings.Contains(g, "ssh.(*mux).openChannel") {
			left = append(left, g)
		}
	}
	return left
}

// Once start has given an open up, at its timer, as the transport ends, or after the caller's ctx
// and then either, none of its goroutines waits on: the opener closes a session that still opens
// itself, and an open that is never answered (lostConn) is left only to its opener. While the open
// waits, the Run is in start's select, which startGoroutines must find: a match that no longer
// matches start fails the test. Not parallel: it reads every goroutine's stack, which the parallel
// tests, paused while it runs, leave alone.
func TestSSHStartLeavesNoGoroutineWaitingOnAnOpenItGaveUp(t *testing.T) {
	for _, tc := range []struct {
		name   string
		cancel bool // the caller gives up while the open waits
		end    bool // the transport ends then; otherwise the 500 ms timer fires
	}{
		{"transport ends", false, true},
		{"timer", false, false},
		{"ctx, then the transport ends", true, true},
		{"ctx, then the timer", true, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := startServer(t)
			r := newTestSSH(t, s)
			if !tc.end {
				r.openTimeout = 500 * time.Millisecond
			}
			l := newLostConn(t)
			r.mu.Lock()
			r.client = r.newConn(l.client())
			r.mu.Unlock()
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			done := make(chan struct{})
			defer close(done)
			checked := make(chan struct{})
			var waiting []string // start's goroutines while the open waits

			go func() { // once the open waits, the caller gives up or the transport ends
				defer close(checked)
				for l.opens.Load() == 0 {
					select {
					case <-done:
						return
					case <-time.After(time.Millisecond):
					}
				}
				waiting = startGoroutines() // before the give-up, so the Run is still in start
				if tc.cancel {
					cancel()
				} else if tc.end {
					l.end()
				}
			}()
			_, err := r.Run(ctx, []string{"after"}, nil)
			if l.opens.Load() == 0 {
				t.Fatal("the open never reached the connection")
			}
			<-checked
			if len(waiting) == 0 {
				t.Fatal("startGoroutines found nothing while the open waited in start: it no longer matches start")
			}
			switch {
			case tc.cancel:
				if !errors.Is(err, ErrTransport) || !strings.Contains(err.Error(), context.Canceled.Error()) {
					t.Fatalf("got %v, want the caller's cancellation", err)
				}
				if tc.end {
					l.end()
				}
			case tc.end:
				if err != nil {
					t.Fatalf("got %v, want the command run on a fresh connection", err)
				}
			default:
				if !errors.Is(err, ErrTransport) || !strings.Contains(err.Error(), errOpenTimeout.Error()) {
					t.Fatalf("got %v, want the open to time out", err)
				}
			}
			var left []string
			for deadline := time.Now().Add(2 * time.Second); ; time.Sleep(5 * time.Millisecond) {
				if left = startGoroutines(); len(left) == 0 {
					break
				}
				if time.Now().After(deadline) {
					t.Fatalf("start left %d goroutines waiting after 2s:\n\n%s", len(left), strings.Join(left, "\n\n"))
				}
			}
		})
	}
}

// A command already on its way when its connection's transport ends is not an open to give up: Run
// reports what its start brings and never sends it again, and when its caller has given up first,
// its session is still closed once the start is answered, a read's killed. The test signals the
// transport's end itself (dead) while the exec's answer is still due, so that the end surely comes
// first.
func TestSSHACommandOnItsWayIsNotGivenUpWithTheTransport(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		cmd    string
		cancel bool // the caller gives up once the server has the exec, before the transport ends
	}{
		{"caller waiting", "late", false},
		{"caller gone", "late held", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			s := startServer(t)
			r := newTestSSH(t, s)
			if _, err := r.Run(context.Background(), []string{"warm"}, nil); err != nil {
				t.Fatal(err)
			}
			s.execDelay.Store(int64(time.Second))
			r.mu.Lock()
			c := &conn{Client: r.client.Client, dead: make(chan struct{})} // its end told by the test, not watch
			r.client = c
			r.mu.Unlock()
			ctx, cancel := context.WithCancel(WithRead(context.Background()))
			defer cancel()
			errc := make(chan error, 1)
			var res Result
			go func() {
				var err error
				res, err = r.Run(ctx, []string{tc.cmd}, nil)
				errc <- err
			}()
			eventually(t, "the command to reach the server", func() bool { return s.execs.Load() == 2 })
			if tc.cancel {
				cancel()
				if err := <-errc; !errors.Is(err, ErrTransport) {
					t.Fatalf("got %v, want ErrTransport", err)
				}
			}
			close(c.dead)
			if tc.cancel {
				within(t, 3*time.Second, "the read's session to be killed once its start is answered", func() bool {
					return s.signals.Load() == 1 && s.active.Load() == 0
				})
			} else if err := <-errc; err != nil || string(res.Stdout) != Join([]string{tc.cmd}) {
				t.Fatalf("%s: %+v, %v", tc.cmd, res, err)
			}
			if n := s.execs.Load(); n != 2 {
				t.Fatalf("server got %d exec requests, want 2 (warm and %s): the command was sent again", n, tc.cmd)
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
	// Recovery depends on the open/start timer (here 400ms), not on the caller's ctx. The dials get
	// 10 s, so that a loaded machine cannot make one overrun its timeout.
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
			r, err := NewSSH(SSHConfig{Addr: p.addr, User: "root", KeyPath: s.keyPath, KnownHostsPath: s.knownPath, DialTimeout: 10 * time.Second})
			if err != nil {
				t.Fatal(err)
			}
			r.openTimeout = 400 * time.Millisecond
			t.Cleanup(func() { r.Close() })
			if _, err := r.Run(context.Background(), []string{"one"}, nil); err != nil {
				t.Fatal(err)
			}
			p.blackhole() // only the existing connection dies; a new one works
			ctx, cancel := context.WithTimeout(context.Background(), tc.ctx)
			defer cancel()
			start := time.Now()
			_, err = r.Run(ctx, []string{"two"}, nil)
			if !errors.Is(err, ErrTransport) {
				t.Fatalf("got %v, want ErrTransport", err)
			}
			if d := time.Since(start); d > tc.maxDur {
				t.Fatalf("Run took %v, want <= %v", d, tc.maxDur)
			}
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
	go func() { // accepts and never speaks SSH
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
	s := startServer(t)
	r, err := NewSSH(SSHConfig{Addr: ln.Addr().String(), User: "root", KeyPath: s.keyPath, KnownHostsPath: s.knownPath, DialTimeout: 500 * time.Millisecond})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { r.Close() })
	start := time.Now()
	_, err = r.Run(context.Background(), []string{"x"}, nil)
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
	if err := runGivenUp(t, s, r, context.Background(), "hang"); !errors.Is(err, ErrTransport) {
		t.Fatalf("got %v, want ErrTransport", err)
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
	s := startServer(t)
	r, err := NewSSH(SSHConfig{Addr: ln.Addr().String(), User: "root", KeyPath: s.keyPath, KnownHostsPath: s.knownPath, DialTimeout: time.Second})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { r.Close() })
	first := make(chan error, 1)
	go func() { _, err := r.Run(context.Background(), []string{"x"}, nil); first <- err }()
	time.Sleep(100 * time.Millisecond) // first Run is now dialing against the silent peer
	ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
	defer cancel()
	start := time.Now()
	_, err = r.Run(ctx, []string{"y"}, nil)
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
// next Run dials a fresh one at once, rather than opening a session on a link x/crypto/ssh is still
// tearing down, which only the open timer would end, DialTimeout later. Nothing is resent.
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
	r.mu.Lock()
	if r.client == c {
		r.client = nil
	}
	c.retired = true
	r.mu.Unlock()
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
	r, err := NewSSH(SSHConfig{Addr: s.addr, User: "root", KeyPath: s.keyPath, KnownHostsPath: s.knownPath, DialTimeout: 10 * time.Second})
	if err != nil {
		t.Fatal(err)
	}
	r.openTimeout = tc.timer // the dial keeps 10 s, which load cannot overrun
	t.Cleanup(func() { r.Close() })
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
	r.mu.Lock()
	if r.client == c {
		r.client = nil
	}
	c.retired = true
	r.mu.Unlock()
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
// killed. The connection, retired meanwhile, still closes after its last session.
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

// A session that opens only after start gave it up, by its timer or by the caller's ctx, never
// sends its command: Run has reported it as not run (ErrTransport), so a mutation must not then
// run on Tower. The session is closed unused, and the server sees only the sibling's exec.
func TestSSHSendsNoCommandOnASessionThatOpensAfterStartGaveItUp(t *testing.T) {
	t.Parallel()
	for _, tc := range lateCases(false) {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			s, _, err := giveUpLate(t, tc, false, "late held")
			if !errors.Is(err, tc.want) {
				t.Fatalf("start: got %v, want %v", err, tc.want)
			}
			within(t, 3*time.Second, "the session that opened after start gave it up to be closed", func() bool { return s.closed.Load() == 1 })
			if n := s.execs.Load(); n != 1 {
				t.Fatalf("server got %d exec requests, want 1 (the sibling's): the late session sent its command", n)
			}
			if n := s.active.Load(); n != 1 {
				t.Fatalf("server holds %d sessions, want 1 (the sibling's)", n)
			}
		})
	}
}

// An open Run gave up on when its timer fired no longer keeps a retired connection open, even when
// sshd never answers it: the connection closes after its last session, which fails the open.
func TestSSHAnOpenItsTimerGaveUpOnKeepsNoConnectionOpen(t *testing.T) {
	t.Parallel()
	s := startServer(t)
	r, err := NewSSH(SSHConfig{Addr: s.addr, User: "root", KeyPath: s.keyPath, KnownHostsPath: s.knownPath, DialTimeout: 10 * time.Second})
	if err != nil {
		t.Fatal(err)
	}
	r.openTimeout = 500 * time.Millisecond // the dial keeps 10 s, which load cannot overrun
	t.Cleanup(func() { r.Close() })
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
