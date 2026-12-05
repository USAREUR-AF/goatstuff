// SPDX-License-Identifier: Apache-2.0

package connector

import (
	"crypto/ed25519"
	"crypto/rand"
	"net"
	"path/filepath"
	"testing"

	"golang.org/x/crypto/ssh/agent"
)

// serveAgent serves a keyring holding one key on sock until the listener closes,
// and closes every connection it accepted when stop is called.
func serveAgent(t *testing.T, sock string) (stop func()) {
	t.Helper()
	_, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	ring := agent.NewKeyring()
	if err := ring.Add(agent.AddedKey{PrivateKey: priv}); err != nil {
		t.Fatal(err)
	}
	ln, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	conns := make(chan net.Conn, 16)
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			conns <- c
			go agent.ServeAgent(ring, c)
		}
	}()
	return func() {
		ln.Close()
		for {
			select {
			case c := <-conns:
				c.Close()
			default:
				return
			}
		}
	}
}

// An agent that restarts is dialled again; the first answer is not kept forever.
func TestAgentRedialsAfterTheAgentRestarts(t *testing.T) {
	sock := filepath.Join(t.TempDir(), "agent.sock")
	stop := serveAgent(t, sock)
	a := &agentAuth{sock: sock}
	if s, err := a.signers(); err != nil || len(s) != 1 {
		t.Fatalf("first: %d signers, %v", len(s), err)
	}
	stop()
	if _, err := a.signers(); err == nil {
		t.Fatal("signers with the agent gone returned no error")
	}
	stop = serveAgent(t, sock)
	defer stop()
	if s, err := a.signers(); err != nil || len(s) != 1 {
		t.Fatalf("after the agent restarted: %d signers, %v", len(s), err)
	}
}
