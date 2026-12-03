// Package env reads the server's environment variables, with Docker-style
// file secrets (server/utils/environment.ts).
//
// A variable that is not set is read from the file that <NAME>_FILE names,
// when that is set: SECRET_KEY_FILE=/run/secrets/secret_key stands in for
// SECRET_KEY. The file is read once, when the variable is first read, and its
// contents, trimmed, are set on the process environment. Variables the server
// never reads are left alone, so a <NAME>_FILE meant for another program,
// such as the AWS SDK's AWS_CONTAINER_AUTHORIZATION_TOKEN_FILE, keeps
// pointing at a file that may change.
//
// SSL_CERT_FILE is also the CA bundle that OpenSSL and Go's crypto/x509
// read, which many images and proxies set. A CA bundle is PEM, while SSL_CERT
// is base64 and has no dashes, so an SSL_CERT_FILE that holds PEM is left to
// those programs and SSL_CERT stays unset. A base64 SSL_CERT_FILE secret
// still sets SSL_CERT.
//
// Read every variable through Get or Lookup rather than os.Getenv.
package env

import (
	"log/slog"
	"os"
	"strings"
	"sync"
	"unicode"
)

// Get is the value of the variable, or of its file secret, as os.Getenv.
func Get(name string) string {
	v, _ := Lookup(name)
	return v
}

// Lookup is the value of the variable, or of its file secret, and whether
// either is set, as os.LookupEnv. A variable set to "" is set: its file is
// not read. A PEM SSL_CERT_FILE is not read as SSL_CERT (see the package
// doc).
func Lookup(name string) (string, bool) {
	if v, ok := os.LookupEnv(name); ok || name == "" || strings.HasSuffix(name, "_FILE") {
		return v, ok
	}
	path := os.Getenv(name + "_FILE")
	if path == "" {
		return "", false
	}

	mu.Lock()
	defer mu.Unlock()
	if v, ok := os.LookupEnv(name); ok {
		return v, ok
	}

	// Some variables are read on every request, while Outline reads them
	// once at startup: a file that cannot be read is tried and reported once.
	key := name + "\x00" + path
	if failed[key] {
		return "", false
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		failed[key] = true
		slog.Error("Failed to read file for "+name+"_FILE", "path", path, "error", err)
		return "", false
	}
	v := strings.TrimFunc(string(raw), isJSSpace)
	if caBundles[name] && strings.Contains(v, "-----BEGIN") {
		failed[key] = true
		return "", false
	}
	if err := os.Setenv(name, v); err != nil {
		return "", false
	}
	return v, true
}

var (
	// caBundles are the variables whose <NAME>_FILE is also another
	// program's CA bundle: a file that holds PEM is that program's.
	caBundles = map[string]bool{"SSL_CERT": true}

	// mu serializes the reads of file secrets, so that a secret's file is
	// read once.
	mu sync.Mutex

	// failed holds the variables, with their paths, whose file could not be
	// read or is another program's.
	failed = map[string]bool{}
)

// isJSSpace reports whether String.prototype.trim removes r: Unicode
// whitespace and the byte order mark, but not U+0085.
func isJSSpace(r rune) bool {
	return r == '\uFEFF' || (r != '\u0085' && unicode.IsSpace(r))
}
