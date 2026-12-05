// SPDX-License-Identifier: Apache-2.0

// Package connector dials the herd console and carries SSH sessions to
// network gear when the console asks (goatcore ADR 1131).
//
// It dials out and listens on nothing. It does not authorize: the console has
// checked the person and their entitlement before it sends an open, and the
// actor on the wire is recorded for attribution only.
package connector

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"math/rand/v2"
	"net/http"
	"sync"
	"time"

	"github.com/coder/websocket"
	"github.com/spiffe/go-spiffe/v2/spiffeid"
	"golang.org/x/crypto/ssh"

	"github.com/usareur-af/goatstuff/ops/herd-connector/internal/protocol"
)

// Config is everything the connector needs. Zero durations take the defaults.
type Config struct {
	ConsoleURL string
	// ConsoleID is the one SPIFFE ID the console must present.
	ConsoleID spiffeid.ID
	Site      string
	// ClaimedID, when set, must equal the ID in the connector's own SVID.
	ClaimedID     string
	Identity      Identity
	VersionString string

	// SSHAuth signs the connector into gear.
	SSHAuth []ssh.AuthMethod
	// HostKeys answers for each device's declared host key (known_hosts).
	HostKeys ssh.HostKeyCallback

	BackoffMin, BackoffMax time.Duration
	// StableAfter: a connection that lasted this long resets the backoff.
	StableAfter  time.Duration
	DialTimeout  time.Duration
	PingInterval time.Duration
	Log          *slog.Logger
}

func (c *Config) defaults() {
	if c.BackoffMin == 0 {
		c.BackoffMin = time.Second
	}
	if c.BackoffMax == 0 {
		c.BackoffMax = time.Minute
	}
	if c.StableAfter == 0 {
		c.StableAfter = 30 * time.Second
	}
	if c.DialTimeout == 0 {
		c.DialTimeout = 15 * time.Second
	}
	if c.PingInterval == 0 {
		c.PingInterval = 30 * time.Second
	}
	if c.Log == nil {
		c.Log = slog.Default()
	}
}

// Connector holds one console connection at a time.
type Connector struct {
	cfg Config
}

// New checks cfg and returns a connector.
func New(cfg Config) (*Connector, error) {
	cfg.defaults()
	switch {
	case cfg.ConsoleURL == "":
		return nil, errors.New("console URL is required")
	case cfg.ConsoleID.IsZero():
		return nil, errors.New("console SPIFFE ID is required")
	case cfg.Site == "":
		return nil, errors.New("site is required")
	case cfg.Identity == nil:
		return nil, errors.New("an SVID source is required")
	case len(cfg.SSHAuth) == 0:
		return nil, errors.New("an SSH credential is required")
	case cfg.HostKeys == nil:
		return nil, errors.New("declared host keys are required")
	case cfg.BackoffMax < cfg.BackoffMin:
		return nil, errors.New("backoff maximum is below its minimum")
	}
	return &Connector{cfg: cfg}, nil
}

// Run keeps one connection to the console until ctx ends. It is the only
// reconnect loop: a connection that ends for any reason is followed by one
// wait and one new dial.
func (c *Connector) Run(ctx context.Context) error {
	attempt := 0
	for {
		start := time.Now()
		connected, err := c.runOnce(ctx)
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if connected && time.Since(start) >= c.cfg.StableAfter {
			attempt = 0
		}
		wait := c.backoff(attempt)
		attempt++
		c.cfg.Log.Warn("console connection ended", "err", err, "connected", connected, "retry_in", wait.String())
		t := time.NewTimer(wait)
		select {
		case <-ctx.Done():
			t.Stop()
			return ctx.Err()
		case <-t.C:
		}
	}
}

// backoff is exponential from BackoffMin, capped at BackoffMax, with jitter
// over its upper half so many connectors do not dial in step.
func (c *Connector) backoff(attempt int) time.Duration {
	d := c.cfg.BackoffMin
	for i := 0; i < attempt && d < c.cfg.BackoffMax; i++ {
		d *= 2
	}
	if d > c.cfg.BackoffMax {
		d = c.cfg.BackoffMax
	}
	half := d / 2
	return half + rand.N(half+1)
}

// runOnce dials, says hello, and serves frames until the connection ends.
// connected reports whether the WebSocket was established.
func (c *Connector) runOnce(ctx context.Context) (connected bool, err error) {
	tlsCfg, self, err := clientTLS(ctx, c.cfg.Identity, c.cfg.ConsoleID)
	if err != nil {
		return false, err
	}
	if c.cfg.ClaimedID != "" && c.cfg.ClaimedID != self.String() {
		return false, fmt.Errorf("configured SPIFFE ID %s is not the SVID's %s", c.cfg.ClaimedID, self)
	}
	client := &http.Client{Transport: &http.Transport{TLSClientConfig: tlsCfg, Proxy: nil}}
	defer client.CloseIdleConnections()

	dialCtx, cancel := context.WithTimeout(ctx, c.cfg.DialTimeout)
	ws, _, err := websocket.Dial(dialCtx, c.cfg.ConsoleURL, &websocket.DialOptions{HTTPClient: client})
	cancel()
	if err != nil {
		return false, fmt.Errorf("dial %s: %w", c.cfg.ConsoleURL, err)
	}
	ws.SetReadLimit(protocol.MaxFrameBytes)

	connCtx, stop := context.WithCancel(ctx)
	l := &link{c: c, ws: ws, ctx: connCtx, log: c.cfg.Log, sessions: map[string]*session{}}
	defer func() {
		stop()
		l.endAll("the connector lost the console")
		ws.CloseNow()
	}()

	hello := protocol.Hello{Type: "hello", Version: protocol.Version, SpiffeID: self.String(),
		Site: c.cfg.Site, VersionString: c.cfg.VersionString}
	if err := l.send(connCtx, hello); err != nil {
		return true, fmt.Errorf("send hello: %w", err)
	}
	c.cfg.Log.Info("connected to the console", "url", c.cfg.ConsoleURL, "spiffe_id", self.String(), "site", c.cfg.Site)

	go l.keepalive(connCtx, stop)
	for {
		typ, raw, err := ws.Read(connCtx)
		if err != nil {
			return true, err
		}
		if typ != websocket.MessageText {
			c.cfg.Log.Warn("ignored a binary frame from the console")
			continue
		}
		l.handle(connCtx, raw)
	}
}

// link is one console connection and the sessions riding on it.
type link struct {
	c   *Connector
	ws  *websocket.Conn
	ctx context.Context // ends with the connection
	log *slog.Logger

	mu       sync.Mutex
	sessions map[string]*session
}

// send writes one frame. The WebSocket serializes concurrent writers.
func (l *link) send(ctx context.Context, v any) error {
	b, err := json.Marshal(v)
	if err != nil {
		return err
	}
	wctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	return l.ws.Write(wctx, websocket.MessageText, b)
}

// keepalive pings the console so a dead path ends the connection.
func (l *link) keepalive(ctx context.Context, stop context.CancelFunc) {
	t := time.NewTicker(l.c.cfg.PingInterval)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			pctx, cancel := context.WithTimeout(ctx, l.c.cfg.PingInterval)
			err := l.ws.Ping(pctx)
			cancel()
			if err != nil && ctx.Err() == nil {
				l.log.Warn("the console did not answer a ping", "err", err)
				stop()
				return
			}
		}
	}
}

// handle acts on one frame. A frame that fails validation ends only the
// session it names; one that names no valid session is logged and dropped.
func (l *link) handle(ctx context.Context, raw []byte) {
	f, err := protocol.ParseConsole(raw)
	if err != nil {
		var fe *protocol.FrameError
		if errors.As(err, &fe) && fe.SessionID != "" {
			l.log.Warn("bad frame; ending its session", "session", fe.SessionID, "reason", fe.Reason)
			l.fail(ctx, fe.SessionID, protocol.CodeRefused, fe.Reason)
			return
		}
		l.log.Warn("bad frame with no session; dropped", "err", err)
		return
	}
	switch {
	case f.Open != nil:
		l.open(ctx, f.Open)
	case f.Data != nil:
		s := l.get(f.Data.SessionID)
		if s == nil {
			l.log.Warn("data for no open session", "session", f.Data.SessionID)
			return
		}
		s.input(f.Payload)
	case f.Close != nil:
		if s := l.take(f.Close.SessionID); s != nil {
			s.end("the console closed it")
		}
	}
}

func (l *link) open(ctx context.Context, o *protocol.Open) {
	actor := ""
	if o.Actor != nil {
		actor = *o.Actor
	}
	log := l.log.With("session", o.SessionID, "host", o.Host, "port", o.Port, "username", o.Username, "mode", o.Mode, "actor", actor)
	if l.get(o.SessionID) != nil {
		log.Warn("open for a session already open; ending both")
		l.fail(ctx, o.SessionID, protocol.CodeRefused, "session id is already open")
		return
	}
	if o.Mode != protocol.ModeSSH {
		log.Warn("refused: mode not supported")
		l.sendErr(ctx, o.SessionID, protocol.CodeRefused, fmt.Sprintf("mode not supported: %s", o.Mode))
		return
	}
	s := newSession(ctx, l, o, log)
	l.mu.Lock()
	l.sessions[o.SessionID] = s
	l.mu.Unlock()
	log.Info("session opening")
	go s.run()
}

func (l *link) get(id string) *session {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.sessions[id]
}

// take removes a session from the link and returns it.
func (l *link) take(id string) *session {
	l.mu.Lock()
	defer l.mu.Unlock()
	s := l.sessions[id]
	delete(l.sessions, id)
	return s
}

// takeIf removes s from the link if it is still the session under its id.
// It reports whether it did: false means another path already ended it.
func (l *link) takeIf(s *session) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.sessions[s.o.SessionID] != s {
		return false
	}
	delete(l.sessions, s.o.SessionID)
	return true
}

// fail ends a session, if one is open, and tells the console why.
func (l *link) fail(ctx context.Context, id, code, msg string) {
	if s := l.take(id); s != nil {
		s.end(msg)
	}
	l.sendErr(ctx, id, code, msg)
}

func (l *link) sendErr(ctx context.Context, id, code, msg string) {
	if err := l.send(ctx, protocol.NewError(id, code, msg)); err != nil {
		l.log.Warn("could not send an error to the console", "session", id, "err", err)
	}
}

func (l *link) endAll(why string) {
	l.mu.Lock()
	all := l.sessions
	l.sessions = map[string]*session{}
	l.mu.Unlock()
	for _, s := range all {
		s.end(why)
	}
}
