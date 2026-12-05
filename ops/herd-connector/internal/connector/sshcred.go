// SPDX-License-Identifier: Apache-2.0

package connector

import (
	"errors"
	"fmt"
	"net"
	"os"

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
		conn, err := net.Dial("unix", agentSock)
		if err != nil {
			return nil, nil, fmt.Errorf("SSH agent: %w", err)
		}
		auth = append(auth, ssh.PublicKeysCallback(agent.NewClient(conn).Signers))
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
