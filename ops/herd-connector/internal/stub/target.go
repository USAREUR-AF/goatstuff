// SPDX-License-Identifier: Apache-2.0

package stub

import (
	"bytes"
	"errors"
	"fmt"
	"net"
	"os"
	"time"

	"golang.org/x/crypto/ssh"
)

// Ready is the first line the stand-in device writes in a shell.
const Ready = "herd-stub-target ready"

// Target is a stand-in SSH device. In a shell it echoes what it reads and
// ends the session when it reads "exit".
type Target struct {
	ln  net.Listener
	cfg *ssh.ServerConfig
	// ShellDelay holds the reply to a shell request, so keystrokes sent at
	// open arrive before the shell is ready.
	ShellDelay time.Duration
}

// NewTarget serves on ln with the host key at hostKeyPath, accepting only the
// client key in authorizedKeyPath.
func NewTarget(ln net.Listener, hostKeyPath, authorizedKeyPath string, shellDelay time.Duration) (*Target, error) {
	host, err := readSigner(hostKeyPath)
	if err != nil {
		return nil, err
	}
	ab, err := os.ReadFile(authorizedKeyPath)
	if err != nil {
		return nil, err
	}
	allowed, _, _, _, err := ssh.ParseAuthorizedKey(ab)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", authorizedKeyPath, err)
	}
	cfg := &ssh.ServerConfig{
		PublicKeyCallback: func(_ ssh.ConnMetadata, k ssh.PublicKey) (*ssh.Permissions, error) {
			if bytes.Equal(k.Marshal(), allowed.Marshal()) {
				return nil, nil
			}
			return nil, errors.New("key not authorized")
		},
	}
	cfg.AddHostKey(host)
	t := &Target{ln: ln, cfg: cfg, ShellDelay: shellDelay}
	go t.serve()
	return t, nil
}

// Addr is the target's listen address.
func (t *Target) Addr() string { return t.ln.Addr().String() }

// Close stops taking connections.
func (t *Target) Close() error { return t.ln.Close() }

func (t *Target) serve() {
	for {
		c, err := t.ln.Accept()
		if err != nil {
			return
		}
		go t.handle(c)
	}
}

func (t *Target) handle(c net.Conn) {
	_, chans, reqs, err := ssh.NewServerConn(c, t.cfg)
	if err != nil {
		c.Close()
		return
	}
	go ssh.DiscardRequests(reqs)
	for nc := range chans {
		if nc.ChannelType() != "session" {
			nc.Reject(ssh.UnknownChannelType, "session only")
			continue
		}
		ch, creqs, err := nc.Accept()
		if err != nil {
			continue
		}
		go t.session(ch, creqs)
	}
}

func (t *Target) session(ch ssh.Channel, reqs <-chan *ssh.Request) {
	for req := range reqs {
		switch req.Type {
		case "pty-req":
			req.Reply(true, nil)
		case "shell":
			time.Sleep(t.ShellDelay)
			req.Reply(true, nil)
			go echo(ch)
		default:
			req.Reply(false, nil)
		}
	}
}

func echo(ch ssh.Channel) {
	defer ch.Close()
	if _, err := ch.Write([]byte(Ready + "\r\n")); err != nil {
		return
	}
	buf := make([]byte, 4096)
	var seen []byte
	for {
		n, err := ch.Read(buf)
		if n > 0 {
			if _, werr := ch.Write(buf[:n]); werr != nil {
				return
			}
			seen = append(seen, buf[:n]...)
			if len(seen) > 64 {
				seen = seen[len(seen)-64:]
			}
			if bytes.Contains(seen, []byte("exit\n")) {
				ch.SendRequest("exit-status", false, ssh.Marshal(struct{ Status uint32 }{0}))
				return
			}
		}
		if err != nil {
			return
		}
	}
}
