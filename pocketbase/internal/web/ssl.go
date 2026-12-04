package web

// This file is server/utils/ssl.ts and the HTTPS server of server/main.ts.

import (
	"cmp"
	"crypto/tls"
	"fmt"
	"math"
	"net"
	"os"
	"path/filepath"

	"ganigeorgiev.com/pocketbase/pocketbase/core"

	"github.com/milesibastos/outline/pocketbase/internal/env"
	"github.com/milesibastos/outline/pocketbase/internal/files"
)

// The files getSSLOptions reads, in order, from the root directory when
// SSL_KEY or SSL_CERT is not set.
var (
	sslKeyFiles  = []string{"private.key", "private.pem", "server/config/certs/private.key"}
	sslCertFiles = []string{"public.cert", "public.pem", "server/config/certs/public.cert"}
)

// SSLCertificate is getSSLOptions: the certificate to serve HTTPS with, from
// SSL_KEY and SSL_CERT (base64 PEM) or else the key and certificate files
// in root. It is nil when either the key or the certificate is missing, as
// Outline then serves HTTP. A variable that is set but is not base64 is an
// error, rather than a silent fall back to plain HTTP.
func SSLCertificate(root string, getenv func(string) string) (*tls.Certificate, error) {
	key, keyFrom, err := sslPEM("SSL_KEY", getenv, root, sslKeyFiles)
	if err != nil {
		return nil, err
	}
	cert, certFrom, err := sslPEM("SSL_CERT", getenv, root, sslCertFiles)
	if err != nil {
		return nil, err
	}
	if key == nil || cert == nil {
		return nil, nil
	}
	c, err := tls.X509KeyPair(cert, key)
	if err != nil {
		return nil, fmt.Errorf("the SSL key (%s) and certificate (%s): %w", keyFrom, certFrom, err)
	}
	return &c, nil
}

// sslPEM is the PEM of the variable, a base64 value decoded as Buffer.from
// does, or else of the first of names in root that is not empty, with where
// it was read from.
func sslPEM(variable string, getenv func(string) string, root string, names []string) ([]byte, string, error) {
	if encoded := getenv(variable); encoded != "" {
		pem, err := files.DecodeBase64(encoded, math.MaxInt32)
		if err != nil {
			return nil, "", fmt.Errorf("%s is not base64: %w", variable, err)
		}
		if len(pem) > 0 {
			return pem, variable, nil
		}
	}
	for _, name := range names {
		path := filepath.Join(root, name)
		if data, err := os.ReadFile(path); err == nil && len(data) > 0 {
			return data, path, nil
		}
	}
	return nil, "", nil
}

// RegisterSSL serves HTTPS on serve's --http address when SSL_KEY and
// SSL_CERT, or the key and certificate files in cfg's root directory, are
// set, as Outline's server does. httpsFlag reports whether serve was given
// --https or domains, for PocketBase's own certificates (Let's Encrypt),
// which then take precedence.
func RegisterSSL(app core.App, cfg Config, httpsFlag func() bool) {
	getenv := cfg.getenv
	if getenv == nil {
		getenv = env.Get
	}
	app.OnServe().BindFunc(func(se *core.ServeEvent) error {
		if se.Listener != nil || httpsFlag() {
			return se.Next()
		}
		cert, err := SSLCertificate(cfg.RootDir(), getenv)
		if err != nil {
			return err
		}
		if cert == nil {
			// Outline exits when only one of SSL_KEY and SSL_CERT is set: say
			// why HTTPS is not served rather than fall back to HTTP silently.
			if getenv("SSL_KEY") != "" || getenv("SSL_CERT") != "" {
				se.App.Logger().Warn("Serving HTTP: SSL_KEY or SSL_CERT is set without the other, and the root directory's files do not provide it. An SSL_CERT_FILE that holds PEM is OpenSSL's CA bundle and does not set SSL_CERT", "root", cfg.RootDir())
			}
			return se.Next()
		}
		l, err := net.Listen("tcp", cmp.Or(se.Server.Addr, ":http"))
		if err != nil {
			return err
		}
		se.Listener = tls.NewListener(l, &tls.Config{MinVersion: tls.VersionTLS12, Certificates: []tls.Certificate{*cert}})
		return se.Next()
	})
}
