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

	"github.com/pocketbase/pocketbase/core"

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
// Outline then serves HTTP.
func SSLCertificate(root string, getenv func(string) string) (*tls.Certificate, error) {
	key := sslPEM(getenv("SSL_KEY"), root, sslKeyFiles)
	cert := sslPEM(getenv("SSL_CERT"), root, sslCertFiles)
	if key == nil || cert == nil {
		return nil, nil
	}
	c, err := tls.X509KeyPair(cert, key)
	if err != nil {
		return nil, fmt.Errorf("SSL_KEY and SSL_CERT: %w", err)
	}
	return &c, nil
}

// sslPEM is the PEM of encoded, a base64 value decoded as Buffer.from
// does, or else of the first of names in root that is not empty.
func sslPEM(encoded, root string, names []string) []byte {
	if pem, err := files.DecodeBase64(encoded, math.MaxInt32); err == nil && len(pem) > 0 {
		return pem
	}
	for _, name := range names {
		if data, err := os.ReadFile(filepath.Join(root, name)); err == nil && len(data) > 0 {
			return data
		}
	}
	return nil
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
