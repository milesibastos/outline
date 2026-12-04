package web

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/base64"
	"encoding/pem"
	"math/big"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"ganigeorgiev.com/pocketbase/pocketbase/core"

	"github.com/milesibastos/outline/pocketbase/internal/env"
	"github.com/milesibastos/outline/pocketbase/internal/testutil"
)

// selfSigned returns the PEM of a key and a self-signed certificate for
// 127.0.0.1.
func selfSigned(t *testing.T) (key, cert []byte) {
	t.Helper()
	priv, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	tmpl := &x509.Certificate{
		SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "outline.test"},
		NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour),
		IPAddresses: []net.IP{net.IPv4(127, 0, 0, 1)},
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &priv.PublicKey, priv)
	if err != nil {
		t.Fatal(err)
	}
	keyDER, err := x509.MarshalECPrivateKey(priv)
	if err != nil {
		t.Fatal(err)
	}
	return pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: keyDER}),
		pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})
}

func vars(m map[string]string) func(string) string {
	return func(k string) string { return m[k] }
}

func TestSSLCertificate(t *testing.T) {
	key, cert := selfSigned(t)
	b64 := base64.StdEncoding.EncodeToString

	t.Run("from SSL_KEY and SSL_CERT", func(t *testing.T) {
		// Line breaks and missing padding are accepted, as Buffer.from does.
		wrapped := b64(key)[:20] + "\n" + b64(key)[20:]
		c, err := SSLCertificate(t.TempDir(), vars(map[string]string{"SSL_KEY": wrapped, "SSL_CERT": b64(cert)}))
		if err != nil || c == nil {
			t.Fatalf("got %v, %v", c, err)
		}
	})

	t.Run("from the files in the root directory", func(t *testing.T) {
		root := t.TempDir()
		if err := os.MkdirAll(filepath.Join(root, "server/config/certs"), 0o755); err != nil {
			t.Fatal(err)
		}
		_ = os.WriteFile(filepath.Join(root, "private.pem"), key, 0o600)
		_ = os.WriteFile(filepath.Join(root, "public.cert"), nil, 0o600) // empty files are skipped
		_ = os.WriteFile(filepath.Join(root, "server/config/certs/public.cert"), cert, 0o600)
		c, err := SSLCertificate(root, vars(nil))
		if err != nil || c == nil {
			t.Fatalf("got %v, %v", c, err)
		}
	})

	t.Run("none without both a key and a certificate", func(t *testing.T) {
		c, err := SSLCertificate(t.TempDir(), vars(map[string]string{"SSL_CERT": b64(cert)}))
		if err != nil || c != nil {
			t.Fatalf("got %v, %v", c, err)
		}
	})

	t.Run("an error for a key that does not match", func(t *testing.T) {
		other, _ := selfSigned(t)
		if _, err := SSLCertificate(t.TempDir(), vars(map[string]string{"SSL_KEY": b64(other), "SSL_CERT": b64(cert)})); err == nil {
			t.Fatal("expected an error")
		}
	})

	t.Run("an error for a variable that is not base64", func(t *testing.T) {
		// Quotes kept by an env file must not silently serve plain HTTP.
		_, err := SSLCertificate(t.TempDir(), vars(map[string]string{"SSL_KEY": `"` + b64(key) + `"`, "SSL_CERT": b64(cert)}))
		if err == nil || !strings.Contains(err.Error(), "SSL_KEY") {
			t.Fatalf("expected an SSL_KEY error, got %v", err)
		}
	})

	t.Run("ignores a PEM SSL_CERT_FILE, OpenSSL's CA bundle", func(t *testing.T) {
		for _, name := range []string{"SSL_CERT", "SSL_KEY", "SSL_KEY_FILE"} {
			t.Setenv(name, "")
			os.Unsetenv(name)
		}
		root := t.TempDir()
		_ = os.WriteFile(filepath.Join(root, "ca-bundle.pem"), cert, 0o600)
		t.Setenv("SSL_CERT_FILE", filepath.Join(root, "ca-bundle.pem"))

		// Without a key, the server serves plain HTTP rather than exiting.
		if c, err := SSLCertificate(root, env.Get); err != nil || c != nil {
			t.Fatalf("got %v, %v", c, err)
		}

		// With the key and certificate files, it serves those.
		_ = os.WriteFile(filepath.Join(root, "private.key"), key, 0o600)
		_ = os.WriteFile(filepath.Join(root, "public.cert"), cert, 0o600)
		if c, err := SSLCertificate(root, env.Get); err != nil || c == nil {
			t.Fatalf("got %v, %v", c, err)
		}
	})

	t.Run("from base64 SSL_KEY_FILE and SSL_CERT_FILE secrets", func(t *testing.T) {
		for _, name := range []string{"SSL_CERT", "SSL_KEY"} {
			t.Setenv(name, "")
			os.Unsetenv(name)
		}
		secrets := t.TempDir()
		_ = os.WriteFile(filepath.Join(secrets, "ssl_key"), []byte(b64(key)+"\n"), 0o600)
		_ = os.WriteFile(filepath.Join(secrets, "ssl_cert"), []byte(b64(cert)+"\n"), 0o600)
		t.Setenv("SSL_KEY_FILE", filepath.Join(secrets, "ssl_key"))
		t.Setenv("SSL_CERT_FILE", filepath.Join(secrets, "ssl_cert"))
		if c, err := SSLCertificate(t.TempDir(), env.Get); err != nil || c == nil {
			t.Fatalf("got %v, %v", c, err)
		}
	})

	t.Run("names the files of a pair that does not match", func(t *testing.T) {
		root := t.TempDir()
		other, _ := selfSigned(t)
		_ = os.WriteFile(filepath.Join(root, "private.key"), other, 0o600)
		_ = os.WriteFile(filepath.Join(root, "public.cert"), cert, 0o600)
		_, err := SSLCertificate(root, vars(nil))
		if err == nil || strings.Contains(err.Error(), "SSL_KEY") || !strings.Contains(err.Error(), "private.key") {
			t.Fatalf("expected an error naming the files, got %v", err)
		}
	})
}

// serveEvent triggers the app's OnServe hooks for an address, returning the
// listener they set.
func serveEvent(t *testing.T, app core.App) net.Listener {
	t.Helper()
	se := &core.ServeEvent{App: app, Server: &http.Server{Addr: "127.0.0.1:0"}}
	err := app.OnServe().Trigger(se, func(e *core.ServeEvent) error { return nil })
	if err != nil {
		t.Fatal(err)
	}
	if se.Listener != nil {
		t.Cleanup(func() { se.Listener.Close() })
	}
	return se.Listener
}

func TestRegisterSSL(t *testing.T) {
	key, cert := selfSigned(t)
	b64 := base64.StdEncoding.EncodeToString
	cfg := Config{Root: t.TempDir(), getenv: vars(map[string]string{"SSL_KEY": b64(key), "SSL_CERT": b64(cert)})}

	t.Run("serves HTTPS with the certificate", func(t *testing.T) {
		app := testutil.App(t)
		RegisterSSL(app, cfg, func() bool { return false })
		l := serveEvent(t, app)
		if l == nil {
			t.Fatal("expected a TLS listener")
		}
		srv := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.Write([]byte("ok")) })}
		go srv.Serve(l)
		t.Cleanup(func() { srv.Close() })

		pool := x509.NewCertPool()
		pool.AppendCertsFromPEM(cert)
		client := &http.Client{Transport: &http.Transport{TLSClientConfig: &tls.Config{RootCAs: pool}}}
		res, err := client.Get("https://" + l.Addr().String())
		if err != nil {
			t.Fatal(err)
		}
		res.Body.Close()
		if res.StatusCode != http.StatusOK {
			t.Fatalf("status %d", res.StatusCode)
		}
	})

	t.Run("leaves serve --https to PocketBase", func(t *testing.T) {
		app := testutil.App(t)
		RegisterSSL(app, cfg, func() bool { return true })
		if l := serveEvent(t, app); l != nil {
			t.Fatal("expected no listener")
		}
	})

	t.Run("serves HTTP without a certificate", func(t *testing.T) {
		app := testutil.App(t)
		RegisterSSL(app, Config{Root: t.TempDir(), getenv: vars(nil)}, func() bool { return false })
		if l := serveEvent(t, app); l != nil {
			t.Fatal("expected no listener")
		}
	})
}
