// SPDX-License-Identifier: Apache-2.0

package stub

import (
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/coder/websocket"
	"github.com/spiffe/go-spiffe/v2/bundle/x509bundle"
	"github.com/spiffe/go-spiffe/v2/spiffeid"
	"github.com/spiffe/go-spiffe/v2/spiffetls/tlsconfig"
	"github.com/spiffe/go-spiffe/v2/svid/x509svid"

	"github.com/usareur-af/goatstuff/ops/herd-connector/internal/protocol"
)

// Path is where the console takes connectors, as herd's does.
const Path = "/ws/gear-connector"

// Console is a stand-in herd console: mutual TLS that accepts one connector
// SPIFFE ID, wire protocol v1, and calls a test drives.
type Console struct {
	ln       net.Listener
	srv      *http.Server
	accepted atomic.Int64
	hellos   atomic.Int64
	conns    chan *Conn
}

// NewConsole serves on ln with the console SVID of m, accepting only a client
// whose SVID is connectorID.
func NewConsole(m *Material, ln net.Listener, connectorID spiffeid.ID) (*Console, error) {
	svid, err := x509svid.Load(m.Path(ConsoleCertFile), m.Path(ConsoleKeyFile))
	if err != nil {
		return nil, err
	}
	bundle, err := x509bundle.Load(connectorID.TrustDomain(), m.Path(BundleFile))
	if err != nil {
		return nil, err
	}
	c := &Console{conns: make(chan *Conn, 64)}
	c.ln = &countingListener{Listener: ln, n: &c.accepted}
	mux := http.NewServeMux()
	mux.HandleFunc(Path, c.accept)
	c.srv = &http.Server{
		Handler:           mux,
		TLSConfig:         tlsconfig.MTLSServerConfig(svid, bundle, tlsconfig.AuthorizeID(connectorID)),
		ReadHeaderTimeout: 10 * time.Second,
		ErrorLog:          nil,
	}
	go c.srv.Serve(tls.NewListener(c.ln, c.srv.TLSConfig))
	return c, nil
}

// URL is the address a connector dials.
func (c *Console) URL() string { return "wss://" + c.ln.Addr().String() + Path }

// Accepted counts TCP connections, including those whose TLS failed.
func (c *Console) Accepted() int64 { return c.accepted.Load() }

// Hellos counts connectors that completed TLS and said hello.
func (c *Console) Hellos() int64 { return c.hellos.Load() }

// Next waits for the next connector to say hello.
func (c *Console) Next(ctx context.Context) (*Conn, error) {
	select {
	case conn := <-c.conns:
		return conn, nil
	case <-ctx.Done():
		return nil, fmt.Errorf("no connector said hello: %w", ctx.Err())
	}
}

// Close stops the console.
func (c *Console) Close() error { return c.srv.Close() }

func (c *Console) accept(w http.ResponseWriter, r *http.Request) {
	ws, err := websocket.Accept(w, r, nil)
	if err != nil {
		return
	}
	ws.SetReadLimit(protocol.MaxFrameBytes)
	ctx, cancel := context.WithTimeout(r.Context(), 10*time.Second)
	_, raw, err := ws.Read(ctx)
	cancel()
	if err != nil {
		ws.CloseNow()
		return
	}
	f, err := protocol.ParseConnector(raw)
	if err != nil || f.Hello == nil {
		ws.Close(websocket.StatusPolicyViolation, "the first frame must be hello")
		return
	}
	c.hellos.Add(1)
	conn := &Conn{ws: ws, Hello: *f.Hello, done: make(chan struct{}), queues: map[string]chan protocol.Frame{}}
	go conn.read()
	c.conns <- conn
	<-conn.done
}

// Conn is one connector's connection.
type Conn struct {
	ws    *websocket.Conn
	Hello protocol.Hello
	done  chan struct{}

	mu     sync.Mutex
	queues map[string]chan protocol.Frame
	err    error
}

func (c *Conn) queue(id string) chan protocol.Frame {
	c.mu.Lock()
	defer c.mu.Unlock()
	q, ok := c.queues[id]
	if !ok {
		q = make(chan protocol.Frame, 1024)
		c.queues[id] = q
	}
	return q
}

func (c *Conn) read() {
	defer close(c.done)
	for {
		_, raw, err := c.ws.Read(context.Background())
		if err != nil {
			c.mu.Lock()
			c.err = err
			c.mu.Unlock()
			return
		}
		f, err := protocol.ParseConnector(raw)
		if err != nil {
			continue
		}
		c.queue(f.SessionID()) <- f
	}
}

// Done is closed when the connection ends.
func (c *Conn) Done() <-chan struct{} { return c.done }

// Drop ends the connection from the console's side without a close frame.
func (c *Conn) Drop() { c.ws.CloseNow() }

func (c *Conn) send(v any) error {
	b, err := json.Marshal(v)
	if err != nil {
		return err
	}
	return c.Raw(b)
}

// Raw sends b as a text frame, as it is.
func (c *Conn) Raw(b []byte) error {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	return c.ws.Write(ctx, websocket.MessageText, b)
}

// Open asks the connector for a session.
func (c *Conn) Open(id, host string, port int, user, mode, actor string) error {
	return c.send(protocol.Open{Type: "open", SessionID: id, Host: host, Port: port, Username: user, Mode: mode, Actor: &actor})
}

// Data sends keystrokes for a session.
func (c *Conn) Data(id string, p []byte) error { return c.send(protocol.NewData(id, p)) }

// CloseSession ends a session from the console's side.
func (c *Conn) CloseSession(id string) error {
	return c.send(protocol.NewClose(id, "the console closed it"))
}

// Recv waits for the connector's next frame for a session.
func (c *Conn) Recv(ctx context.Context, id string) (protocol.Frame, error) {
	select {
	case f := <-c.queue(id):
		return f, nil
	case <-ctx.Done():
		return protocol.Frame{}, fmt.Errorf("session %s: no frame: %w", id, ctx.Err())
	}
}

// ErrSessionEnded is returned by Expect when the session closes or fails
// before the text arrives.
var ErrSessionEnded = errors.New("session ended")

// Expect reads a session's output until it contains want.
func (c *Conn) Expect(ctx context.Context, id, want string) (string, error) {
	var got strings.Builder
	for {
		f, err := c.Recv(ctx, id)
		if err != nil {
			return got.String(), err
		}
		switch {
		case f.Data != nil:
			got.Write(f.Payload)
			if strings.Contains(got.String(), want) {
				return got.String(), nil
			}
		case f.Error != nil:
			return got.String(), fmt.Errorf("%w: error %s: %s", ErrSessionEnded, f.Error.Code, f.Error.Message)
		case f.Close != nil:
			return got.String(), fmt.Errorf("%w: close: %s", ErrSessionEnded, f.Close.Reason)
		}
	}
}

// ExpectEnd reads a session's frames until its error or close, skipping data.
func (c *Conn) ExpectEnd(ctx context.Context, id string) (protocol.Frame, error) {
	for {
		f, err := c.Recv(ctx, id)
		if err != nil {
			return f, err
		}
		if f.Error != nil || f.Close != nil {
			return f, nil
		}
	}
}

type countingListener struct {
	net.Listener
	n *atomic.Int64
}

func (l *countingListener) Accept() (net.Conn, error) {
	c, err := l.Listener.Accept()
	if err == nil {
		l.n.Add(1)
	}
	return c, err
}
