// SPDX-License-Identifier: Apache-2.0

package connector

import (
	"errors"
	"fmt"
	"net"
	"os"
	"sync"

	"golang.org/x/crypto/ssh"
	"golang.org/x/crypto/ssh/agent"
	"golang.org/x/crypto/ssh/knownhosts"
)

// SSHCredentials builds the connector's SSH sign-in from a private key file,
// an agent socket, or both (either may be ""), and the device host keys from a
// known_hosts file. A key with a passphrase is refused: the connector has no
// one to ask.
func SSHCredentials(keyFile, agentSock, knownHostsFile string) ([]ssh.AuthMethod, ssh.HostKeyCallback, error) {
	var auth []ssh.AuthMethod
	if keyFile != "" {
		b, err := os.ReadFile(keyFile)
		if err != nil {
			return nil, nil, fmt.Errorf("SSH key: %w", err)
		}
		signer, err := ssh.ParsePrivateKey(b)
		if err != nil {
			return nil, nil, fmt.Errorf("SSH key %s: %w", keyFile, err)
		}
		auth = append(auth, ssh.PublicKeys(signer))
	}
	if agentSock != "" {
		a := &agentAuth{sock: agentSock}
		if _, err := a.signers(); err != nil {
			return nil, nil, err
		}
		auth = append(auth, ssh.PublicKeysCallback(a.signers))
	}
	if len(auth) == 0 {
		return nil, nil, errors.New("no SSH credential: give a key file or an agent socket")
	}
	if knownHostsFile == "" {
		return nil, nil, errors.New("no known_hosts file: every device's host key must be declared")
	}
	hk, err := knownhosts.New(knownHostsFile)
	if err != nil {
		return nil, nil, fmt.Errorf("known_hosts %s: %w", knownHostsFile, err)
	}
	return auth, hk, nil
}

// agentAuth asks an SSH agent for its keys, dialling the agent again when the
// connection it holds fails, so an agent that restarts is used from the next
// session on. The connection stays open between sessions: an agent's signer
// signs through it after the keys are listed.
type agentAuth struct {
	sock string

	mu     sync.Mutex
	conn   net.Conn
	client agent.ExtendedAgent
}

func (a *agentAuth) signers() ([]ssh.Signer, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.client != nil {
		s, err := a.client.Signers()
		if err == nil {
			return s, nil
		}
		a.conn.Close()
		a.conn, a.client = nil, nil
	}
	conn, err := net.Dial("unix", a.sock)
	if err != nil {
		return nil, fmt.Errorf("SSH agent: %w", err)
	}
	client := agent.NewClient(conn)
	s, err := client.Signers()
	if err != nil {
		conn.Close()
		return nil, fmt.Errorf("SSH agent: %w", err)
	}
	a.conn, a.client = conn, client
	return s, nil
}
