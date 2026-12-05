// SPDX-License-Identifier: Apache-2.0

package connector_test

import (
	"context"
	"errors"
	"log/slog"
	"net"
	"strings"
	"testing"
	"time"

	"github.com/spiffe/go-spiffe/v2/spiffeid"

	"github.com/usareur-af/goatstuff/ops/herd-connector/internal/connector"
	"github.com/usareur-af/goatstuff/ops/herd-connector/internal/protocol"
	"github.com/usareur-af/goatstuff/ops/herd-connector/internal/stub"
)

var (
	consoleID   = spiffeid.RequireFromString("spiffe://zagros.example.org/herd/console")
	connectorID = spiffeid.RequireFromString("spiffe://zagros.example.org/herd/connector/zagros")
)

type opts struct {
	trustConsole   spiffeid.ID // the console ID the connector accepts; zero = consoleID
	wrongHostKey   bool        // the device presents a host key other than the declared one
	wrongClientKey bool        // the device accepts a key other than the connector's
	shellDelay     time.Duration
}

type rig struct {
	console *stub.Console
	target  *stub.Target
	host    string
	port    int
}

type testWriter struct{ t *testing.T }

func (w testWriter) Write(p []byte) (int, error) {
	w.t.Log(strings.TrimRight(string(p), "\n"))
	return len(p), nil
}

func setup(t *testing.T, o opts) *rig {
	t.Helper()
	tln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	m, err := stub.Generate(t.TempDir(), consoleID, connectorID, tln.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	other, err := stub.Generate(t.TempDir(), consoleID, connectorID, tln.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	hostKey, authorized := m.Path(stub.HostKeyFile), m.Path(stub.AuthorizedKeyFile)
	if o.wrongHostKey {
		hostKey = other.Path(stub.HostKeyFile)
	}
	if o.wrongClientKey {
		authorized = other.Path(stub.AuthorizedKeyFile)
	}
	target, err := stub.NewTarget(tln, hostKey, authorized, o.shellDelay)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { target.Close() })

	cln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	console, err := stub.NewConsole(m, cln, connectorID)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { console.Close() })

	auth, hostKeys, err := connector.SSHCredentials(m.Path(stub.ClientKeyFile), "", m.Path(stub.KnownHostsFile))
	if err != nil {
		t.Fatal(err)
	}
	trust := o.trustConsole
	if trust.IsZero() {
		trust = consoleID
	}
	c, err := connector.New(connector.Config{
		ConsoleURL: console.URL(),
		ConsoleID:  trust,
		Site:       "zagros",
		Identity: connector.FileIdentity{
			CertFile: m.Path(stub.ConnectorCertFile), KeyFile: m.Path(stub.ConnectorKeyFile),
			BundleFile: m.Path(stub.BundleFile), TrustDomain: trust.TrustDomain(),
		},
		VersionString: "test",
		SSHAuth:       auth,
		HostKeys:      hostKeys,
		BackoffMin:    50 * time.Millisecond,
		BackoffMax:    200 * time.Millisecond,
		StableAfter:   10 * time.Second,
		DialTimeout:   5 * time.Second,
		Log:           slog.New(slog.NewTextHandler(testWriter{t}, nil)),
	})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { c.Run(ctx); close(done) }()
	t.Cleanup(func() { cancel(); <-done })

	host, port, _ := net.SplitHostPort(tln.Addr().String())
	p, _ := net.LookupPort("tcp", port)
	return &rig{console: console, target: target, host: host, port: p}
}

func timeout(t *testing.T) context.Context {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	t.Cleanup(cancel)
	return ctx
}

func next(t *testing.T, r *rig) *stub.Conn {
	t.Helper()
	conn, err := r.console.Next(timeout(t))
	if err != nil {
		t.Fatal(err)
	}
	return conn
}

func TestHello(t *testing.T) {
	r := setup(t, opts{})
	conn := next(t, r)
	h := conn.Hello
	if h.Version != protocol.Version || h.Site != "zagros" || h.SpiffeID != connectorID.String() || h.VersionString != "test" {
		t.Fatalf("hello %+v", h)
	}
}

// Open, data both ways, close from the console, and close from the device.
// Keystrokes sent before the device's shell is ready reach it.
func TestRoundTrip(t *testing.T) {
	r := setup(t, opts{shellDelay: 300 * time.Millisecond})
	conn := next(t, r)
	ctx := timeout(t)

	if err := conn.Open("s1", r.host, r.port, "netops", "ssh", "operator@example.org"); err != nil {
		t.Fatal(err)
	}
	if err := conn.Data("s1", []byte("typed-before-ready\n")); err != nil {
		t.Fatal(err)
	}
	if out, err := conn.Expect(ctx, "s1", "typed-before-ready"); err != nil {
		t.Fatalf("early keystrokes lost: %v (output %q)", err, out)
	}
	if err := conn.Data("s1", []byte("exit\n")); err != nil {
		t.Fatal(err)
	}
	f, err := conn.ExpectEnd(ctx, "s1")
	if err != nil || f.Close == nil {
		t.Fatalf("the device's exit did not close the session: %+v %v", f, err)
	}

	if err := conn.Open("s2", r.host, r.port, "netops", "ssh", ""); err != nil {
		t.Fatal(err)
	}
	if _, err := conn.Expect(ctx, "s2", stub.Ready); err != nil {
		t.Fatal(err)
	}
	if err := conn.CloseSession("s2"); err != nil {
		t.Fatal(err)
	}
	// The id is free again once the console closed it.
	if err := conn.Open("s2", r.host, r.port, "netops", "ssh", ""); err != nil {
		t.Fatal(err)
	}
	if _, err := conn.Expect(ctx, "s2", stub.Ready); err != nil {
		t.Fatalf("reopen after console close: %v", err)
	}
}

func expectError(t *testing.T, conn *stub.Conn, id, code, says string) {
	t.Helper()
	f, err := conn.ExpectEnd(timeout(t), id)
	if err != nil {
		t.Fatal(err)
	}
	if f.Error == nil {
		t.Fatalf("session %s: got %+v, want error %s", id, f, code)
	}
	if f.Error.Code != code || !strings.Contains(f.Error.Message, says) {
		t.Fatalf("session %s: error %s %q, want %s saying %q", id, f.Error.Code, f.Error.Message, code, says)
	}
}

func TestHostKeyMismatchRefused(t *testing.T) {
	r := setup(t, opts{wrongHostKey: true})
	conn := next(t, r)
	if err := conn.Open("s1", r.host, r.port, "netops", "ssh", ""); err != nil {
		t.Fatal(err)
	}
	expectError(t, conn, "s1", protocol.CodeHostKeyMismatch, "not the one declared")
}

func TestUndeclaredHostRefused(t *testing.T) {
	r := setup(t, opts{})
	conn := next(t, r)
	if err := conn.Open("s1", "192.0.2.9", 22, "netops", "ssh", ""); err != nil {
		t.Fatal(err)
	}
	expectError(t, conn, "s1", protocol.CodeHostKeyMismatch, "no host key is declared")
}

func TestAuthFailed(t *testing.T) {
	r := setup(t, opts{wrongClientKey: true})
	conn := next(t, r)
	if err := conn.Open("s1", r.host, r.port, "netops", "ssh", ""); err != nil {
		t.Fatal(err)
	}
	expectError(t, conn, "s1", protocol.CodeAuthFailed, "unable to authenticate")
}

// A console whose SVID is not the configured ID is refused at TLS: it sees
// connections, and never a hello.
func TestWrongConsoleIDRefused(t *testing.T) {
	r := setup(t, opts{trustConsole: spiffeid.RequireFromString("spiffe://zagros.example.org/herd/another-console")})
	deadline := time.Now().Add(5 * time.Second)
	for r.console.Accepted() < 2 && time.Now().Before(deadline) {
		time.Sleep(20 * time.Millisecond)
	}
	if r.console.Accepted() < 2 {
		t.Fatalf("the connector dialled %d times; it should keep retrying", r.console.Accepted())
	}
	if n := r.console.Hellos(); n != 0 {
		t.Fatalf("%d hellos reached a console with the wrong ID", n)
	}
}

// One drop, one new connection: never two loops dialling.
func TestReconnectMakesOneConnection(t *testing.T) {
	r := setup(t, opts{})
	first := next(t, r)
	first.Drop()
	second := next(t, r)
	// Backoff is at most 200ms here, so a second loop would have dialled
	// several times over in this wait.
	time.Sleep(1500 * time.Millisecond)
	if a, h := r.console.Accepted(), r.console.Hellos(); a != 2 || h != 2 {
		t.Fatalf("after one drop: %d connections, %d hellos; want 2 and 2", a, h)
	}
	select {
	case <-second.Done():
		t.Fatal("the new connection ended")
	default:
	}
}

func TestUnsupportedModeRefused(t *testing.T) {
	r := setup(t, opts{})
	conn := next(t, r)
	for _, mode := range []string{"rdp", "kernel", "cli", "powershell"} {
		if err := conn.Open("m-"+mode, r.host, r.port, "netops", mode, ""); err != nil {
			t.Fatal(err)
		}
		expectError(t, conn, "m-"+mode, protocol.CodeRefused, "mode not supported: "+mode)
	}
}

// A bad frame ends the session it names and nothing else.
func TestMalformedFrameEndsOnlyItsSession(t *testing.T) {
	r := setup(t, opts{})
	conn := next(t, r)
	ctx := timeout(t)
	for _, id := range []string{"a", "b"} {
		if err := conn.Open(id, r.host, r.port, "netops", "ssh", ""); err != nil {
			t.Fatal(err)
		}
		if _, err := conn.Expect(ctx, id, stub.Ready); err != nil {
			t.Fatal(err)
		}
	}
	if err := conn.Raw([]byte(`{"type":"data","sessionId":"a","b64":"%%%"}`)); err != nil {
		t.Fatal(err)
	}
	expectError(t, conn, "a", protocol.CodeRefused, "not standard base64")
	// Frames with no usable session are dropped; the connection stays.
	for _, raw := range []string{`not json`, `{"type":"exec"}`, `{"type":"data","sessionId":"bad id","b64":""}`} {
		if err := conn.Raw([]byte(raw)); err != nil {
			t.Fatal(err)
		}
	}
	if err := conn.Data("b", []byte("still-here\n")); err != nil {
		t.Fatal(err)
	}
	if out, err := conn.Expect(ctx, "b", "still-here"); err != nil {
		t.Fatalf("session b did not survive: %v (%q)", err, out)
	}
	if err := conn.Data("a", []byte("after-end\n")); err != nil {
		t.Fatal(err)
	}
	short, cancel := context.WithTimeout(ctx, 300*time.Millisecond)
	defer cancel()
	if f, err := conn.Recv(short, "a"); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("session a still answers after it was ended: %+v %v", f, err)
	}
	if h := r.console.Hellos(); h != 1 {
		t.Fatalf("the connection was replaced: %d hellos", h)
	}
}

func TestDuplicateOpenRefused(t *testing.T) {
	r := setup(t, opts{})
	conn := next(t, r)
	ctx := timeout(t)
	if err := conn.Open("d", r.host, r.port, "netops", "ssh", ""); err != nil {
		t.Fatal(err)
	}
	if _, err := conn.Expect(ctx, "d", stub.Ready); err != nil {
		t.Fatal(err)
	}
	if err := conn.Open("d", r.host, r.port, "netops", "ssh", ""); err != nil {
		t.Fatal(err)
	}
	expectError(t, conn, "d", protocol.CodeRefused, "already open")
}

func TestNewRefusesIncompleteConfig(t *testing.T) {
	if _, err := connector.New(connector.Config{ConsoleURL: "wss://192.0.2.1/ws/gear-connector", Site: "zagros"}); err == nil {
		t.Fatal("a config with no console ID, identity or SSH credential was accepted")
	}
}
