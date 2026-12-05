// SPDX-License-Identifier: Apache-2.0

package connector

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"strconv"
	"strings"
	"sync"
	"time"

	"golang.org/x/crypto/ssh"
	"golang.org/x/crypto/ssh/knownhosts"

	"github.com/usareur-af/goatstuff/ops/herd-connector/internal/protocol"
)

// MaxPendingInput bounds the keystrokes a session holds that the device has
// not yet taken, including those that arrive before its shell is ready. Past
// it the session is ended with an error, never silently trimmed.
const MaxPendingInput = 1 << 20

// session is one SSH shell to one device.
type session struct {
	l   *link
	o   *protocol.Open
	log *slog.Logger

	ctx    context.Context
	cancel context.CancelFunc
	in     chan []byte

	mu      sync.Mutex
	pending int
	client  *ssh.Client
	ended   bool
}

func newSession(parent context.Context, l *link, o *protocol.Open, log *slog.Logger) *session {
	ctx, cancel := context.WithCancel(parent)
	return &session{l: l, o: o, log: log, ctx: ctx, cancel: cancel, in: make(chan []byte, 4096)}
}

// input queues keystrokes for the device. Before the shell is ready they wait
// in the queue and are written, in order, once it is.
func (s *session) input(p []byte) {
	if len(p) == 0 {
		return
	}
	s.mu.Lock()
	over := s.pending+len(p) > MaxPendingInput
	if !over {
		s.pending += len(p)
	}
	s.mu.Unlock()
	if !over {
		select {
		case s.in <- p:
			return
		case <-s.ctx.Done():
			return
		default:
		}
	}
	s.log.Warn("input backlog full; ending the session")
	s.l.fail(s.l.ctx, s.o.SessionID, protocol.CodeRefused,
		fmt.Sprintf("more than %d bytes of input waiting for the device", MaxPendingInput))
}

// end stops the session. Safe to call more than once.
func (s *session) end(why string) {
	s.mu.Lock()
	if s.ended {
		s.mu.Unlock()
		return
	}
	s.ended = true
	c := s.client
	s.mu.Unlock()
	s.cancel()
	if c != nil {
		c.Close()
	}
	s.log.Info("session ended", "why", why)
}

// failOpen reports a failure to the console, unless the session was already
// ended from the console's side.
func (s *session) failOpen(code, msg string) {
	if s.l.takeIf(s) {
		s.log.Warn("session failed", "code", code, "msg", msg)
		s.l.sendErr(s.l.ctx, s.o.SessionID, code, msg)
	}
	s.end(msg)
}

func (s *session) run() {
	cfg := s.l.c.cfg
	addr := net.JoinHostPort(s.o.Host, strconv.Itoa(s.o.Port))

	algos, ok := declaredAlgorithms(cfg.HostKeys, addr, s.o.Host, s.o.Port)
	if !ok {
		s.failOpen(protocol.CodeHostKeyMismatch, "no host key is declared for "+addr)
		return
	}
	var hostKeyErr error
	clientCfg := &ssh.ClientConfig{
		User:              s.o.Username,
		Auth:              cfg.SSHAuth,
		HostKeyAlgorithms: algos,
		Timeout:           cfg.DialTimeout,
		HostKeyCallback: func(h string, r net.Addr, k ssh.PublicKey) error {
			err := cfg.HostKeys(h, r, k)
			if err != nil {
				hostKeyErr = err
			}
			return err
		},
	}

	d := net.Dialer{Timeout: cfg.DialTimeout}
	conn, err := d.DialContext(s.ctx, "tcp", addr)
	if err != nil {
		s.failOpen(protocol.CodeUnreachable, err.Error())
		return
	}
	_ = conn.SetDeadline(time.Now().Add(cfg.DialTimeout))
	cc, chans, reqs, err := ssh.NewClientConn(conn, addr, clientCfg)
	if err != nil {
		conn.Close()
		switch {
		case hostKeyErr != nil:
			s.failOpen(protocol.CodeHostKeyMismatch, "the device's host key is not the one declared for "+addr)
		// x/crypto/ssh returns no typed error for a refused credential.
		case strings.Contains(err.Error(), "unable to authenticate"):
			s.failOpen(protocol.CodeAuthFailed, err.Error())
		default:
			s.failOpen(protocol.CodeUnreachable, err.Error())
		}
		return
	}
	_ = conn.SetDeadline(time.Time{})
	client := ssh.NewClient(cc, chans, reqs)

	s.mu.Lock()
	if s.ended {
		s.mu.Unlock()
		client.Close()
		return
	}
	s.client = client
	s.mu.Unlock()

	sess, stdin, outs, err := shell(client)
	if err != nil {
		s.failOpen(protocol.CodeInternal, err.Error())
		return
	}
	defer sess.Close()
	s.log.Info("session open")

	go s.write(stdin)
	var wg sync.WaitGroup
	for _, r := range outs {
		wg.Add(1)
		go func(r io.Reader) {
			defer wg.Done()
			s.pump(r)
		}(r)
	}
	wg.Wait()
	_ = sess.Wait()

	if s.l.takeIf(s) {
		if err := s.l.send(s.l.ctx, protocol.NewClose(s.o.SessionID, "the device closed the session")); err != nil {
			s.log.Warn("could not send close", "err", err)
		}
	}
	s.end("the device closed the session")
}

// shell opens an interactive shell with a terminal, as an operator's console
// session to network gear needs.
func shell(c *ssh.Client) (*ssh.Session, io.WriteCloser, []io.Reader, error) {
	sess, err := c.NewSession()
	if err != nil {
		return nil, nil, nil, fmt.Errorf("new session: %w", err)
	}
	stdin, err := sess.StdinPipe()
	if err != nil {
		sess.Close()
		return nil, nil, nil, err
	}
	stdout, err := sess.StdoutPipe()
	if err != nil {
		sess.Close()
		return nil, nil, nil, err
	}
	stderr, err := sess.StderrPipe()
	if err != nil {
		sess.Close()
		return nil, nil, nil, err
	}
	modes := ssh.TerminalModes{ssh.ECHO: 1, ssh.TTY_OP_ISPEED: 38400, ssh.TTY_OP_OSPEED: 38400}
	if err := sess.RequestPty("xterm", 24, 80, modes); err != nil {
		sess.Close()
		return nil, nil, nil, fmt.Errorf("request a terminal: %w", err)
	}
	if err := sess.Shell(); err != nil {
		sess.Close()
		return nil, nil, nil, fmt.Errorf("start a shell: %w", err)
	}
	return sess, stdin, []io.Reader{stdout, stderr}, nil
}

// write hands queued keystrokes to the device in order.
func (s *session) write(w io.Writer) {
	for {
		select {
		case <-s.ctx.Done():
			return
		case p := <-s.in:
			if _, err := w.Write(p); err != nil {
				return
			}
			s.mu.Lock()
			s.pending -= len(p)
			s.mu.Unlock()
		}
	}
}

// pump sends the device's output to the console.
func (s *session) pump(r io.Reader) {
	buf := make([]byte, 32<<10)
	for {
		n, err := r.Read(buf)
		if n > 0 {
			if serr := s.l.send(s.ctx, protocol.NewData(s.o.SessionID, buf[:n])); serr != nil {
				return
			}
		}
		if err != nil {
			return
		}
	}
}

// probeKey is a key no device has, offered to the host-key callback to learn
// which keys are declared for an address.
var probeKey = func() ssh.PublicKey {
	pub, _, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		panic(err)
	}
	k, err := ssh.NewPublicKey(pub)
	if err != nil {
		panic(err)
	}
	return k
}()

// declaredAlgorithms asks the known_hosts callback which keys are declared for
// addr and returns the host-key algorithms that can present them, so the
// handshake asks the device for the declared key and not another of its keys.
// ok is false when no key is declared.
func declaredAlgorithms(cb ssh.HostKeyCallback, addr, host string, port int) ([]string, bool) {
	ip := net.ParseIP(host)
	if ip == nil {
		ip = net.IPv4zero
	}
	err := cb(addr, &net.TCPAddr{IP: ip, Port: port}, probeKey)
	var ke *knownhosts.KeyError
	if !errors.As(err, &ke) || len(ke.Want) == 0 {
		return nil, false
	}
	var algos []string
	seen := map[string]bool{}
	add := func(a string) {
		if !seen[a] {
			seen[a] = true
			algos = append(algos, a)
		}
	}
	for _, k := range ke.Want {
		if t := k.Key.Type(); t == ssh.KeyAlgoRSA {
			add(ssh.KeyAlgoRSASHA512)
			add(ssh.KeyAlgoRSASHA256)
			add(ssh.KeyAlgoRSA)
		} else {
			add(t)
		}
	}
	return algos, true
}
