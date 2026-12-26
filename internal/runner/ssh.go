package runner

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"golang.org/x/crypto/ssh"
	"golang.org/x/crypto/ssh/knownhosts"
)

type SSHConfig struct {
	Addr           string // host:port
	User           string
	KeyPath        string
	KnownHostsPath string // Tower's host key must be in it: no trust on first use
	DialTimeout    time.Duration
}

// SSH runs commands on Tower over one persistent connection, one session per command.
type SSH struct {
	addr        string
	conf        *ssh.ClientConfig
	dialTimeout time.Duration
	openTimeout time.Duration // start's timer: DialTimeout, as for the dial (the tests set it apart)

	sem chan struct{} // caps in-flight sessions; Tower's sshd allows MaxSessions 10 per connection

	mu       sync.Mutex
	client   *conn
	dialing  *dialState
	gen      uint64 // bumped by Close so a dial finishing after it is discarded
	redialed bool   // client replaced one after a refusal and has opened no session yet (refused)
}

const maxInFlight = 8

// sshdMaxSessions is the sessions Tower's sshd allows on one connection (MaxSessions, which
// towerOS leaves at its default).
const sshdMaxSessions = 10

// conn is one connection to Tower and the sessions this runner has open on it.
type conn struct {
	*ssh.Client
	open    int  // sessions counted from getClient until their open fails or is given up, or Run closes them; under SSH.mu
	retired bool // no longer handed out (refused, retire, watch): closed once open drops to zero
}

func NewSSH(cfg SSHConfig) (*SSH, error) {
	key, err := os.ReadFile(cfg.KeyPath)
	if err != nil {
		return nil, fmt.Errorf("ssh key: %w", err)
	}
	signer, err := ssh.ParsePrivateKey(key)
	if err != nil {
		return nil, fmt.Errorf("ssh key %s: %w", cfg.KeyPath, err)
	}
	hostKeys, err := knownhosts.New(cfg.KnownHostsPath)
	if err != nil {
		return nil, fmt.Errorf("known_hosts: %w", err)
	}
	if cfg.DialTimeout == 0 {
		cfg.DialTimeout = 5 * time.Second
	}
	return &SSH{addr: cfg.Addr, dialTimeout: cfg.DialTimeout, openTimeout: cfg.DialTimeout, sem: make(chan struct{}, maxInFlight), conf: &ssh.ClientConfig{
		User:              cfg.User,
		Auth:              []ssh.AuthMethod{ssh.PublicKeys(signer)},
		HostKeyCallback:   hostKeys,
		HostKeyAlgorithms: hostKeyAlgorithms(hostKeys, cfg.Addr),
	}}, nil
}

// hostKeyOrder is x/crypto's own order of the host key algorithms (its defaultHostKeyAlgos), which it does
// not export. The others it supports come after these there: the certificates' after the certificates',
// the keys' at the end.
var hostKeyOrder = []string{
	ssh.CertAlgoRSASHA256v01, ssh.CertAlgoRSASHA512v01, ssh.CertAlgoRSAv01,
	ssh.CertAlgoECDSA256v01, ssh.CertAlgoECDSA384v01, ssh.CertAlgoECDSA521v01, ssh.CertAlgoED25519v01,
	ssh.KeyAlgoECDSA256, ssh.KeyAlgoECDSA384, ssh.KeyAlgoECDSA521,
	ssh.KeyAlgoRSASHA256, ssh.KeyAlgoRSASHA512, ssh.KeyAlgoRSA, ssh.KeyAlgoED25519,
}

// hostKeyAlgorithms is what Tower is asked to show its host key as: the types known_hosts holds for
// addr first. x/crypto's own order has Ed25519 last, and a host with a key of each type, as towerOS is,
// then shows one that a known_hosts with the Ed25519 key alone, which a single ssh connection leaves,
// refuses as a mismatch.
// The file's own reader says which lines are addr's (names hashed or not, patterns, ports), asked
// about a key no host has. It does not tell an @cert-authority line, whose key is the authority's, from
// a host's, so certificates stay first, as in x/crypto's order; an @revoked line it does not list, and
// refuses at the handshake. Every other type stays in, last: a host whose key is now of another type is
// refused as a mismatch still. nil, x/crypto's order, when no line is addr's.
// Within the certificates, the types held and the rest, the order is x/crypto's: a host whose first key
// there is a right one is asked for that key, whatever else the file holds for it (a stale key of
// another type, a revoked one, an authority's).
func hostKeyAlgorithms(hostKeys ssh.HostKeyCallback, addr string) []string {
	nobody, err := ssh.NewPublicKey(make(ed25519.PublicKey, ed25519.PublicKeySize))
	if err != nil {
		return nil
	}
	var known *knownhosts.KeyError
	if !errors.As(hostKeys(addr, &net.TCPAddr{}, nobody), &known) || len(known.Want) == 0 {
		return nil
	}
	rank := func(algo string) int {
		if strings.Contains(algo, "-cert") {
			return 0
		}
		if algo == ssh.KeyAlgoRSASHA256 || algo == ssh.KeyAlgoRSASHA512 { // what an ssh-rsa key signs with
			algo = ssh.KeyAlgoRSA
		}
		if slices.ContainsFunc(known.Want, func(k knownhosts.KnownKey) bool { return k.Key.Type() == algo }) {
			return 1
		}
		return 2
	}
	algos := slices.Clone(hostKeyOrder)
	for _, a := range ssh.SupportedAlgorithms().HostKeys {
		if !slices.Contains(algos, a) {
			algos = append(algos, a)
		}
	}
	slices.SortStableFunc(algos, func(a, b string) int { return rank(a) - rank(b) })
	return algos
}

// dial connects and handshakes within DialTimeout (or ctx's deadline if sooner): a Tower that
// accepts TCP but never speaks SSH must fail fast too, not only one that refuses the connect.
func (s *SSH) dial(ctx context.Context) (*ssh.Client, error) {
	d := net.Dialer{Timeout: s.dialTimeout}
	conn, err := d.DialContext(ctx, "tcp", s.addr)
	if err != nil {
		return nil, err
	}
	deadline := time.Now().Add(s.dialTimeout)
	if dl, ok := ctx.Deadline(); ok && dl.Before(deadline) {
		deadline = dl
	}
	if err := conn.SetDeadline(deadline); err != nil {
		conn.Close()
		return nil, err
	}
	stop := context.AfterFunc(ctx, func() { conn.Close() }) // cancellation without a deadline
	cc, chans, reqs, err := ssh.NewClientConn(conn, s.addr, s.conf)
	if !stop() && err == nil {
		err = ctx.Err()
	}
	if err != nil {
		conn.Close()
		return nil, err
	}
	if err := conn.SetDeadline(time.Time{}); err != nil {
		conn.Close()
		return nil, err
	}
	return ssh.NewClient(cc, chans, reqs), nil
}

// dialState is one in-flight dial shared by every Run that needs a client.
type dialState struct {
	done chan struct{}
	err  error // valid once done is closed
}

// getClient returns the live client, or waits for the single in-flight dial (starting it if none).
// The dial runs detached from any caller, bounded by DialTimeout, so each waiter obeys its own ctx
// and a failed dial is reported to everyone queued behind it instead of being redialled serially.
// The client comes with the caller's session counted on it (conn.open), under the lock that hands
// it out, so that a refusal retiring it meanwhile does not close it under the coming open; start
// gives the count back for an open that fails or is given up, Run's end for a session.
func (s *SSH) getClient(ctx context.Context) (*conn, error) {
	s.mu.Lock()
	if c := s.client; c != nil {
		c.open++
		s.mu.Unlock()
		return c, nil
	}
	st := s.dialing
	if st == nil {
		st = &dialState{done: make(chan struct{})}
		s.dialing = st
		gen := s.gen
		go s.runDial(st, gen)
	}
	s.mu.Unlock()
	select {
	case <-st.done:
	case <-ctx.Done():
		return nil, ctx.Err()
	}
	if st.err != nil {
		return nil, st.err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	c := s.client
	if c == nil {
		return nil, errors.New("connection dropped during dial")
	}
	c.open++
	return c, nil
}

func (s *SSH) runDial(st *dialState, gen uint64) {
	ctx, cancel := context.WithTimeout(context.Background(), s.dialTimeout)
	defer cancel()
	c, err := s.dial(ctx)
	s.mu.Lock()
	if err == nil && s.gen != gen { // Close ran meanwhile
		c.Close()
		err = errors.New("ssh closed")
	}
	if err == nil {
		s.client = s.newConn(c)
	}
	st.err = err
	s.dialing = nil
	s.mu.Unlock()
	close(st.done)
}

// newConn makes the conn of a client just dialled, watched (watch) until its transport ends.
func (s *SSH) newConn(cl *ssh.Client) *conn {
	c := &conn{Client: cl}
	go s.watch(c)
	return c
}

// watch waits for c's transport to end, however it ends (the link reset or closed, c closed here;
// a link that goes silent is caught by the open timer, not here), and retires c then: it is no
// longer handed out, so the next Run dials a fresh connection at once instead of failing an open on
// c first. The sessions open on c ended with the transport. watch ends with c.
func (s *SSH) watch(c *conn) {
	_ = c.Wait()
	s.mu.Lock()
	if s.client == c {
		s.client = nil
	}
	c.retired = true
	s.mu.Unlock()
}

// drop forgets c if it is still the current client, so the next Run dials again.
func (s *SSH) drop(c *conn) {
	s.mu.Lock()
	if s.client == c {
		s.client = nil
	} else {
		c = nil
	}
	s.mu.Unlock()
	if c != nil {
		c.Close()
	}
}

func (s *SSH) Close() error {
	s.mu.Lock()
	c := s.client
	s.client = nil
	s.gen++
	s.mu.Unlock()
	if c == nil {
		return nil
	}
	return c.Close()
}

// retire stops handing c out and closes it once no session is open on it: the sessions in flight
// there run to their end.
func (s *SSH) retire(c *conn) {
	s.mu.Lock()
	if s.client == c {
		s.client = nil
	}
	idle := !c.retired && c.open == 0 // a connection retired before is closed already, or will be
	c.retired = true
	s.mu.Unlock()
	if idle {
		c.Close()
	}
}

// endBurst ends a burst of refusals (refused): c has opened a session, so if it is the current
// connection, the next refusal may redial again.
func (s *SSH) endBurst(c *conn) {
	s.mu.Lock()
	if s.client == c {
		s.redialed = false
	}
	s.mu.Unlock()
}

// release uncounts a session getClient counted, once its open failed or was given up or Run has
// closed it, and closes a retired connection after its last session.
func (s *SSH) release(c *conn) {
	s.mu.Lock()
	c.open--
	idle := c.retired && c.open == 0
	s.mu.Unlock()
	if idle {
		c.Close()
	}
}

// end closes a session Run is done with (shut) and uncounts it.
func (s *SSH) end(c *conn, sess *ssh.Session, kill bool) {
	shut(sess, kill)
	s.release(c)
}

// shut closes sess. kill, for a read abandoned at its deadline, sends SIGKILL first: sshd frees a
// session without a pty only once its command exits, so a hung read left running would keep one
// of the connection's MaxSessions slots until it ended on its own. sshd (OpenSSH 7.9 and later)
// signals the command's process group, which ends the session unless a process in it is in
// uninterruptible sleep.
func shut(sess *ssh.Session, kill bool) {
	if kill {
		_ = sess.Signal(ssh.SIGKILL) // best effort: Close follows either way
	}
	sess.Close()
}

// refused is told that sshd refused to open a session on c, and reports whether Run should try once
// more. While this runner has fewer than sshdMaxSessions sessions open on c, the slots are held by
// sessions it closed but sshd keeps because their commands still run (a read in uninterruptible
// sleep survives its SIGKILL): c is retired and the retry dials a fresh connection, with a fresh
// budget. A retired connection carries the sessions open on it to their end and is closed after
// the last. c is kept when this runner filled it itself, and when it replaced one after a refusal
// and has opened no session since: one redial per burst of refusals, never a loop.
func (s *SSH) refused(c *conn) bool {
	s.mu.Lock()
	if c.retired { // by another Run's refusal: try the connection that replaces it
		s.mu.Unlock()
		return true
	}
	if s.client != c || s.redialed || c.open >= sshdMaxSessions {
		s.mu.Unlock()
		return false
	}
	s.client, c.retired, s.redialed = nil, true, true
	idle := c.open == 0
	s.mu.Unlock()
	if idle {
		c.Close()
	}
	return true
}

// errOpenTimeout means Tower did not answer a session open or start within openTimeout.
var errOpenTimeout = errors.New("session open timed out")

// start opens a session on c, whose count getClient took, and starts the command. Whether the link
// is dead is decided by its own timer (openTimeout, independent of the caller's budget, which
// queueing may have eaten): only when that fires is the client dropped, which unblocks the opener
// and makes the next Run reconnect. If the caller's ctx ends first the caller is released at once
// and a goroutine finishes the job: close a late session (killing a read's, as Run does), or drop
// the client if the timer wins.
// Once the timer has fired, the open is given up: its count is given back at once, so a retired
// connection is not kept open by an open sshd may never answer (closing it fails the open), and a
// session that still opens later is closed as soon as it does.
// A session that opens once the timer or the ctx has given its open up is closed unused, its
// command never sent: Run has reported that command as not run. Which comes first, the session
// opening or the open given up, is settled once (settle), so exactly one of the two happens: the
// command is sent, or the session is closed unused. A command already sent when the timer or the
// ctx ends is a start given up, and its session is closed when the start is answered.
// When c's transport ends before the session has opened, x/crypto/ssh fails the open at once
// (io.EOF, or the transport's write error), an open sent as it ends included: the command was never
// sent, and Run tries it on a fresh connection. A command on its way when the transport ends is
// answered at once, its channel gone with the transport.
// sent reports a failure once the exec request was on its way, which sshd may have received: the
// command may be running on Tower, so it must not be sent again.
func (s *SSH) start(ctx context.Context, c *conn, cmd string, stdin []byte, out, errb *bytes.Buffer) (sess *ssh.Session, sent bool, err error) {
	type opened struct {
		sess *ssh.Session
		sent bool
		err  error
	}
	release := sync.OnceFunc(func() { s.release(c) }) // this open's count, until the session is Run's
	var settled atomic.Bool
	settle := func() bool { return settled.CompareAndSwap(false, true) } // true for the first caller only
	ch := make(chan opened, 1)
	timer := time.NewTimer(s.openTimeout)
	go func() {
		sess, err := c.NewSession()
		if err != nil {
			release()
			ch <- opened{err: err}
			return
		}
		s.endBurst(c)
		if !settle() { // the open was given up first
			shut(sess, false)
			release()
			ch <- opened{}
			return
		}
		sess.Stdout, sess.Stderr = out, errb
		if stdin != nil {
			sess.Stdin = bytes.NewReader(stdin)
		}
		if err := sess.Start(cmd); err != nil {
			shut(sess, false)
			release()
			ch <- opened{sent: true, err: err}
			return
		}
		ch <- opened{sess: sess}
	}()
	late := func(o opened) { // what the open brings once nobody waits for it
		if o.sess != nil {
			shut(o.sess, IsRead(ctx))
			release()
		}
	}
	giveUp := func() { // the timer fired: the link is dead, or the open is left to end on its own
		s.drop(c)
		release()
	}
	// Once the open is given up first (settle), a session that still opens is closed by the opener
	// itself, so nothing needs to wait for the opener.
	select {
	case o := <-ch:
		timer.Stop()
		return o.sess, o.sent, o.err
	case <-timer.C:
		sent := !settle()
		if sent { // the command is on its way: close its session once the start is answered
			go func() { late(<-ch) }()
		}
		giveUp()
		return nil, sent, errOpenTimeout
	case <-ctx.Done():
		gaveUp := settle() // as at the timer
		go func() {
			defer timer.Stop()
			select {
			case o := <-ch:
				late(o)
			case <-timer.C:
				giveUp()
				if !gaveUp {
					late(<-ch)
				}
			}
		}()
		return nil, !gaveUp, ctx.Err()
	}
}

func (s *SSH) Run(ctx context.Context, argv []string, stdin []byte) (Result, error) {
	if len(argv) == 0 {
		return Result{}, errors.New("runner: empty argv")
	}
	if err := ctx.Err(); err != nil {
		return Result{}, transport(err)
	}
	select { // at most maxInFlight sessions, so sshd's MaxSessions is never hit by us alone
	case s.sem <- struct{}{}:
		defer func() { <-s.sem }()
	case <-ctx.Done():
		return Result{}, transport(ctx.Err())
	}
	cmd := Join(argv)
	var (
		sess      *ssh.Session
		c         *conn
		out, errb bytes.Buffer
	)
	for attempt := 0; ; attempt++ {
		var err error
		if c, err = s.getClient(ctx); err != nil {
			return Result{}, transport(err)
		}
		out.Reset()
		errb.Reset()
		if err := ctx.Err(); err != nil { // queueing may have used the whole budget: not the link's fault
			s.release(c)
			return Result{}, transport(err)
		}
		var sent bool
		if sess, sent, err = s.start(ctx, c, cmd, stdin, &out, &errb); err == nil {
			break
		}
		// An exec request lost with its channel (EOF) most likely went with the link: c is retired,
		// so the next Run dials a fresh connection instead of trying this one first, and any session
		// still in flight there runs to its end.
		if sent && errors.Is(err, io.EOF) {
			s.retire(c)
		}
		// Never resend a failed exec request (sent): sshd may have run it. Only a session that
		// never opened is retried.
		if sent {
			return Result{}, unseen(ctx, err)
		}
		if ctx.Err() != nil || errors.Is(err, errOpenTimeout) {
			return Result{}, transport(err)
		}
		var oce *ssh.OpenChannelError
		if errors.As(err, &oce) { // a healthy link: kept, unless sshd's slots are held by something else
			if attempt == 1 || !s.refused(c) {
				return Result{}, transport(err)
			}
			continue
		}
		s.drop(c) // the command never reached Tower; a dead connection fails here: dial once more
		if attempt == 1 {
			return Result{}, transport(err)
		}
	}
	done := make(chan error, 1)
	go func() { done <- sess.Wait() }()
	select {
	case <-ctx.Done():
		// Only this session: other commands share the connection. A read is killed; anything else,
		// a mutation past its deadline included, keeps running on Tower, under the lock.
		s.end(c, sess, IsRead(ctx))
		return Result{}, unseen(ctx, ctx.Err())
	case err := <-done:
		s.end(c, sess, false)
		res := Result{Stdout: out.Bytes(), Stderr: errb.Bytes()}
		var ee *ssh.ExitError
		switch {
		case err == nil:
		case errors.As(err, &ee):
			res.Exit = ee.ExitStatus()
		default: // the session ended with no exit status: the link went, most likely
			return res, unseen(ctx, err)
		}
		return res, nil
	}
}
