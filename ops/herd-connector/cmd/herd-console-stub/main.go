// SPDX-License-Identifier: Apache-2.0

// herd-console-stub is a stand-in herd console and SSH device for testing a
// deployed herd-connector. It is a test tool, not a console.
//
//	herd-console-stub gen -dir D -console-id ID -connector-id ID -target HOST:PORT
//	    writes a test CA, the console's and the connector's SVIDs, the device's
//	    SSH host key and its known_hosts line, and a client key for the connector
//
//	herd-console-stub run -dir D -listen ADDR -target-listen ADDR -target HOST:PORT
//	    serves the console and the device, waits for the connector's hello, and
//	    checks: a shell session round trip, a session closed by the device, and an
//	    unsupported mode refused. Prints PASS or FAIL per check; exits 0 only if
//	    every check passed.
package main

import (
	"context"
	"flag"
	"fmt"
	"net"
	"os"
	"strconv"
	"time"

	"github.com/spiffe/go-spiffe/v2/spiffeid"

	"github.com/usareur-af/goatstuff/ops/herd-connector/internal/protocol"
	"github.com/usareur-af/goatstuff/ops/herd-connector/internal/stub"
)

var version = "dev"

func main() {
	if len(os.Args) < 2 {
		usage()
	}
	var err error
	switch os.Args[1] {
	case "gen":
		err = gen(os.Args[2:])
	case "run":
		err = run(os.Args[2:])
	case "-version", "--version":
		fmt.Println("herd-console-stub " + version)
		return
	default:
		usage()
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, "herd-console-stub:", err)
		os.Exit(1)
	}
}

func usage() {
	fmt.Fprintln(os.Stderr, "usage: herd-console-stub gen|run [flags]")
	os.Exit(2)
}

func gen(args []string) error {
	fs := flag.NewFlagSet("gen", flag.ExitOnError)
	dir := fs.String("dir", "", "directory to write into")
	consoleID := fs.String("console-id", "", "the console's SPIFFE ID")
	connectorID := fs.String("connector-id", "", "the connector's SPIFFE ID")
	target := fs.String("target", "", "the device address the connector will dial, host:port")
	fs.Parse(args)
	if *dir == "" || *target == "" {
		return fmt.Errorf("gen needs -dir and -target")
	}
	cid, err := spiffeid.FromString(*consoleID)
	if err != nil {
		return fmt.Errorf("-console-id: %w", err)
	}
	nid, err := spiffeid.FromString(*connectorID)
	if err != nil {
		return fmt.Errorf("-connector-id: %w", err)
	}
	if cid.TrustDomain() != nid.TrustDomain() {
		return fmt.Errorf("the console and connector IDs are in different trust domains")
	}
	_, err = stub.Generate(*dir, cid, nid, *target)
	return err
}

func run(args []string) error {
	fs := flag.NewFlagSet("run", flag.ExitOnError)
	dir := fs.String("dir", "", "the directory gen wrote")
	connectorID := fs.String("connector-id", "", "the connector's SPIFFE ID")
	listen := fs.String("listen", "", "console listen address")
	targetListen := fs.String("target-listen", "", "device listen address")
	target := fs.String("target", "", "the device address sent in open, host:port")
	user := fs.String("user", "netops", "username sent in open")
	wait := fs.Duration("timeout", 2*time.Minute, "how long to wait for the connector")
	fs.Parse(args)
	nid, err := spiffeid.FromString(*connectorID)
	if err != nil {
		return fmt.Errorf("-connector-id: %w", err)
	}
	host, portStr, err := net.SplitHostPort(*target)
	if err != nil {
		return fmt.Errorf("-target: %w", err)
	}
	port, err := strconv.Atoi(portStr)
	if err != nil {
		return fmt.Errorf("-target port: %w", err)
	}
	m := &stub.Material{Dir: *dir}

	tln, err := net.Listen("tcp", *targetListen)
	if err != nil {
		return err
	}
	t, err := stub.NewTarget(tln, m.Path(stub.HostKeyFile), m.Path(stub.AuthorizedKeyFile), 0)
	if err != nil {
		return err
	}
	defer t.Close()
	cln, err := net.Listen("tcp", *listen)
	if err != nil {
		return err
	}
	console, err := stub.NewConsole(m, cln, nid)
	if err != nil {
		return err
	}
	defer console.Close()
	fmt.Printf("console at %s, device at %s; waiting for a connector\n", console.URL(), t.Addr())

	ctx, cancel := context.WithTimeout(context.Background(), *wait)
	defer cancel()
	conn, err := console.Next(ctx)
	if err != nil {
		fmt.Printf("FAIL  hello: %v (TCP connections seen: %d)\n", err, console.Accepted())
		return fmt.Errorf("no connector")
	}
	failed := 0
	check := func(name string, err error) {
		if err != nil {
			failed++
			fmt.Printf("FAIL  %s: %v\n", name, err)
			return
		}
		fmt.Printf("PASS  %s\n", name)
	}
	h := conn.Hello
	fmt.Printf("hello: version %d, spiffeId %s, site %s, build %s\n", h.Version, h.SpiffeID, h.Site, h.VersionString)
	check("hello", func() error {
		if h.Version != protocol.Version || h.SpiffeID != nid.String() || h.Site == "" {
			return fmt.Errorf("unexpected hello")
		}
		return nil
	}())

	check("shell round trip", func() error {
		if err := conn.Open("stub-1", host, port, *user, protocol.ModeSSH, "stub"); err != nil {
			return err
		}
		if err := conn.Data("stub-1", []byte("herd-stub-ping\n")); err != nil {
			return err
		}
		if _, err := conn.Expect(ctx, "stub-1", "herd-stub-ping"); err != nil {
			return err
		}
		if err := conn.Data("stub-1", []byte("exit\n")); err != nil {
			return err
		}
		f, err := conn.ExpectEnd(ctx, "stub-1")
		if err != nil {
			return err
		}
		if f.Close == nil {
			return fmt.Errorf("the session ended with error %s: %s", f.Error.Code, f.Error.Message)
		}
		return nil
	}())

	check("unsupported mode refused", func() error {
		if err := conn.Open("stub-2", host, port, *user, "rdp", "stub"); err != nil {
			return err
		}
		f, err := conn.ExpectEnd(ctx, "stub-2")
		if err != nil {
			return err
		}
		if f.Error == nil || f.Error.Code != protocol.CodeRefused {
			return fmt.Errorf("got %+v, want error refused", f)
		}
		return nil
	}())

	if failed > 0 {
		return fmt.Errorf("%d check(s) failed", failed)
	}
	return nil
}
