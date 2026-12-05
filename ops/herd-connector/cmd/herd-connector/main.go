// SPDX-License-Identifier: Apache-2.0

// herd-connector runs on a network-jump machine. It dials the herd console
// over SPIFFE mutual TLS and opens SSH sessions to network gear when the
// console asks. It listens on nothing. Configuration is the environment the
// herd-connector role renders:
//
//	HERD_CONSOLE_WS_URL       the console's WebSocket URL (wss://), required
//	HERD_CONSOLE_SPIFFE_ID    the one SPIFFE ID the console must present, required
//	HERD_CONNECTOR_SITE       the site whose gear this connector reaches, required
//	HERD_CONNECTOR_SPIFFE_ID  when set, must equal the ID in the connector's SVID
//	HERD_CONNECTOR_CERT       SVID certificate chain   (default /run/spiffe/cert.pem)
//	HERD_CONNECTOR_KEY        SVID private key         (default /run/spiffe/key.pem)
//	HERD_CONNECTOR_CA         trust bundle             (default /run/spiffe/spire-bundle.pem)
//	SPIFFE_ENDPOINT_SOCKET    when set, the SVID and bundle come from this Workload API instead
//	HERD_CONNECTOR_SSH_KEY    private key for gear     (default /etc/herd-connector/ssh_key; "" for none)
//	SSH_AUTH_SOCK             when set, an SSH agent offers keys too
//	HERD_CONNECTOR_KNOWN_HOSTS  each device's declared host key (default /etc/herd-connector/known_hosts)
package main

import (
	"context"
	"flag"
	"fmt"
	"log/slog"
	"os"
	"os/signal"
	"strings"
	"syscall"

	"github.com/spiffe/go-spiffe/v2/spiffeid"

	"github.com/usareur-af/goatstuff/ops/herd-connector/internal/connector"
)

// version is set at build time from VERSION.
var version = "dev"

func env(name, def string) string {
	if v, ok := os.LookupEnv(name); ok {
		return v
	}
	return def
}

func main() {
	showVersion := flag.Bool("version", false, "print the version and exit")
	flag.Parse()
	if *showVersion {
		fmt.Println("herd-connector " + version)
		return
	}
	log := slog.New(slog.NewJSONHandler(os.Stderr, nil))
	if err := run(log); err != nil {
		log.Error("herd-connector stopped", "err", err)
		os.Exit(1)
	}
}

func run(log *slog.Logger) error {
	url := os.Getenv("HERD_CONSOLE_WS_URL")
	if !strings.HasPrefix(url, "wss://") {
		return fmt.Errorf("HERD_CONSOLE_WS_URL must be a wss:// URL, got %q", url)
	}
	consoleID, err := spiffeid.FromString(os.Getenv("HERD_CONSOLE_SPIFFE_ID"))
	if err != nil {
		return fmt.Errorf("HERD_CONSOLE_SPIFFE_ID: %w", err)
	}
	// A connector with no site registers for "" and is never selected.
	site := os.Getenv("HERD_CONNECTOR_SITE")
	if site == "" {
		return fmt.Errorf("HERD_CONNECTOR_SITE is required")
	}

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	var identity connector.Identity
	if sock := os.Getenv("SPIFFE_ENDPOINT_SOCKET"); sock != "" {
		w, err := connector.NewWorkloadIdentity(ctx, sock)
		if err != nil {
			return err
		}
		defer w.Source.Close()
		identity = w
	} else {
		identity = connector.FileIdentity{
			CertFile:    env("HERD_CONNECTOR_CERT", "/run/spiffe/cert.pem"),
			KeyFile:     env("HERD_CONNECTOR_KEY", "/run/spiffe/key.pem"),
			BundleFile:  env("HERD_CONNECTOR_CA", "/run/spiffe/spire-bundle.pem"),
			TrustDomain: consoleID.TrustDomain(),
		}
	}
	auth, hostKeys, err := connector.SSHCredentials(
		env("HERD_CONNECTOR_SSH_KEY", "/etc/herd-connector/ssh_key"),
		os.Getenv("SSH_AUTH_SOCK"),
		env("HERD_CONNECTOR_KNOWN_HOSTS", "/etc/herd-connector/known_hosts"),
	)
	if err != nil {
		return err
	}
	c, err := connector.New(connector.Config{
		ConsoleURL:    url,
		ConsoleID:     consoleID,
		Site:          site,
		ClaimedID:     os.Getenv("HERD_CONNECTOR_SPIFFE_ID"),
		Identity:      identity,
		VersionString: version,
		SSHAuth:       auth,
		HostKeys:      hostKeys,
		Log:           log,
	})
	if err != nil {
		return err
	}
	log.Info("herd-connector starting", "version", version, "console", url, "console_id", consoleID.String(), "site", site)
	if err := c.Run(ctx); err != nil && ctx.Err() == nil {
		return err
	}
	return nil
}
