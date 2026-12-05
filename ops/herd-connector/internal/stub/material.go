// SPDX-License-Identifier: Apache-2.0

// Package stub is a stand-in herd console and a stand-in SSH device, for the
// connector's tests and for the VM test that runs the published image. It is
// not part of the connector.
package stub

import (
	"crypto/ecdsa"
	"crypto/ed25519"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"fmt"
	"math/big"
	"net/url"
	"os"
	"path/filepath"
	"time"

	"github.com/spiffe/go-spiffe/v2/spiffeid"
	"golang.org/x/crypto/ssh"
	"golang.org/x/crypto/ssh/knownhosts"
)

// File names Generate writes into its directory.
const (
	BundleFile        = "bundle.pem"
	ConsoleCertFile   = "console-cert.pem"
	ConsoleKeyFile    = "console-key.pem"
	ConnectorCertFile = "cert.pem"
	ConnectorKeyFile  = "key.pem"
	HostKeyFile       = "ssh_host_key"
	KnownHostsFile    = "known_hosts"
	ClientKeyFile     = "ssh_key"
	AuthorizedKeyFile = "authorized_key"
)

// Material is a test CA with a console and a connector SVID, and an SSH host
// key and client key for one device address.
type Material struct {
	Dir         string
	ConsoleID   spiffeid.ID
	ConnectorID spiffeid.ID
}

// Generate writes Material into dir. target is the device's host:port as the
// connector will dial it; its known_hosts line names that address.
func Generate(dir string, consoleID, connectorID spiffeid.ID, target string) (*Material, error) {
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return nil, err
	}
	caKey, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return nil, err
	}
	now := time.Now()
	caTmpl := &x509.Certificate{
		SerialNumber:          big.NewInt(1),
		Subject:               pkix.Name{CommonName: "herd stand-in CA"},
		URIs:                  []*url.URL{consoleID.TrustDomain().ID().URL()},
		NotBefore:             now.Add(-time.Hour),
		NotAfter:              now.Add(48 * time.Hour),
		IsCA:                  true,
		BasicConstraintsValid: true,
		KeyUsage:              x509.KeyUsageCertSign | x509.KeyUsageCRLSign,
	}
	caDER, err := x509.CreateCertificate(rand.Reader, caTmpl, caTmpl, &caKey.PublicKey, caKey)
	if err != nil {
		return nil, err
	}
	ca, _ := x509.ParseCertificate(caDER)
	if err := writePEM(filepath.Join(dir, BundleFile), "CERTIFICATE", caDER, 0o644); err != nil {
		return nil, err
	}
	for i, l := range []struct {
		id        spiffeid.ID
		cert, key string
	}{{consoleID, ConsoleCertFile, ConsoleKeyFile}, {connectorID, ConnectorCertFile, ConnectorKeyFile}} {
		if err := leaf(dir, ca, caKey, int64(i+2), l.id, l.cert, l.key); err != nil {
			return nil, err
		}
	}

	if err := sshKey(filepath.Join(dir, HostKeyFile)); err != nil {
		return nil, err
	}
	host, err := readSigner(filepath.Join(dir, HostKeyFile))
	if err != nil {
		return nil, err
	}
	line := knownhosts.Line([]string{knownhosts.Normalize(target)}, host.PublicKey()) + "\n"
	if err := os.WriteFile(filepath.Join(dir, KnownHostsFile), []byte(line), 0o644); err != nil {
		return nil, err
	}
	if err := sshKey(filepath.Join(dir, ClientKeyFile)); err != nil {
		return nil, err
	}
	client, err := readSigner(filepath.Join(dir, ClientKeyFile))
	if err != nil {
		return nil, err
	}
	if err := os.WriteFile(filepath.Join(dir, AuthorizedKeyFile), ssh.MarshalAuthorizedKey(client.PublicKey()), 0o644); err != nil {
		return nil, err
	}
	return &Material{Dir: dir, ConsoleID: consoleID, ConnectorID: connectorID}, nil
}

// Path is a file of the material.
func (m *Material) Path(name string) string { return filepath.Join(m.Dir, name) }

func leaf(dir string, ca *x509.Certificate, caKey *ecdsa.PrivateKey, serial int64, id spiffeid.ID, certFile, keyFile string) error {
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return err
	}
	now := time.Now()
	tmpl := &x509.Certificate{
		SerialNumber: big.NewInt(serial),
		Subject:      pkix.Name{CommonName: id.Path()},
		URIs:         []*url.URL{id.URL()},
		NotBefore:    now.Add(-time.Hour),
		NotAfter:     now.Add(24 * time.Hour),
		KeyUsage:     x509.KeyUsageDigitalSignature,
		ExtKeyUsage:  []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth, x509.ExtKeyUsageClientAuth},
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, ca, &key.PublicKey, caKey)
	if err != nil {
		return err
	}
	if err := writePEM(filepath.Join(dir, certFile), "CERTIFICATE", der, 0o644); err != nil {
		return err
	}
	pk, err := x509.MarshalPKCS8PrivateKey(key)
	if err != nil {
		return err
	}
	return writePEM(filepath.Join(dir, keyFile), "PRIVATE KEY", pk, 0o600)
}

func sshKey(path string) error {
	_, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		return err
	}
	b, err := ssh.MarshalPrivateKey(priv, "")
	if err != nil {
		return err
	}
	return os.WriteFile(path, pem.EncodeToMemory(b), 0o600)
}

func readSigner(path string) (ssh.Signer, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	s, err := ssh.ParsePrivateKey(b)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	return s, nil
}

func writePEM(path, typ string, der []byte, mode os.FileMode) error {
	return os.WriteFile(path, pem.EncodeToMemory(&pem.Block{Type: typ, Bytes: der}), mode)
}
