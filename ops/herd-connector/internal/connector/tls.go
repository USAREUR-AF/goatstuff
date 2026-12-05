// SPDX-License-Identifier: Apache-2.0

package connector

import (
	"context"
	"crypto/tls"
	"fmt"

	"github.com/spiffe/go-spiffe/v2/bundle/x509bundle"
	"github.com/spiffe/go-spiffe/v2/spiffeid"
	"github.com/spiffe/go-spiffe/v2/spiffetls/tlsconfig"
	"github.com/spiffe/go-spiffe/v2/svid/x509svid"
	"github.com/spiffe/go-spiffe/v2/workloadapi"
)

// Identity gives the connector its SVID and the bundle it trusts, freshly for
// each dial, so a rotated SVID is used from the next connection on.
type Identity interface {
	Sources(ctx context.Context) (x509svid.Source, x509bundle.Source, error)
}

// FileIdentity reads the files spiffe-helper writes: the SVID certificate
// chain, its key, and the trust bundle of the console's trust domain.
type FileIdentity struct {
	CertFile, KeyFile, BundleFile string
	TrustDomain                   spiffeid.TrustDomain
}

// Sources loads the files again on every call: spiffe-helper rewrites them
// when the SVID rotates.
func (f FileIdentity) Sources(context.Context) (x509svid.Source, x509bundle.Source, error) {
	svid, err := x509svid.Load(f.CertFile, f.KeyFile)
	if err != nil {
		return nil, nil, fmt.Errorf("load SVID from %s and %s: %w", f.CertFile, f.KeyFile, err)
	}
	bundle, err := x509bundle.Load(f.TrustDomain, f.BundleFile)
	if err != nil {
		return nil, nil, fmt.Errorf("load bundle %s: %w", f.BundleFile, err)
	}
	return svid, bundle, nil
}

// WorkloadIdentity reads the SVID and bundles from the SPIFFE Workload API.
type WorkloadIdentity struct {
	Source *workloadapi.X509Source
}

// NewWorkloadIdentity connects to the Workload API at addr (a unix:// URL).
func NewWorkloadIdentity(ctx context.Context, addr string) (*WorkloadIdentity, error) {
	src, err := workloadapi.NewX509Source(ctx,
		workloadapi.WithClientOptions(workloadapi.WithAddr(addr)))
	if err != nil {
		return nil, fmt.Errorf("workload API at %s: %w", addr, err)
	}
	return &WorkloadIdentity{Source: src}, nil
}

// Sources returns the live Workload API source for both.
func (w *WorkloadIdentity) Sources(context.Context) (x509svid.Source, x509bundle.Source, error) {
	return w.Source, w.Source, nil
}

// clientTLS is mutual TLS that accepts the console only by its exact SPIFFE
// ID, and the connector's own ID as its SVID names it.
func clientTLS(ctx context.Context, id Identity, console spiffeid.ID) (*tls.Config, spiffeid.ID, error) {
	svids, bundles, err := id.Sources(ctx)
	if err != nil {
		return nil, spiffeid.ID{}, err
	}
	svid, err := svids.GetX509SVID()
	if err != nil {
		return nil, spiffeid.ID{}, fmt.Errorf("SVID: %w", err)
	}
	return tlsconfig.MTLSClientConfig(svids, bundles, tlsconfig.AuthorizeID(console)), svid.ID, nil
}
