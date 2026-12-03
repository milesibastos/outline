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
// Read every variable through Get or Lookup rather than os.Getenv.
package env

import (
	"log/slog"
	"os"
	"strings"
	"sync"
)

// mu serializes the reads of file secrets, so that a secret's file is read
// once.
var mu sync.Mutex

// Get is the value of the variable, or of its file secret, as os.Getenv.
func Get(name string) string {
	v, _ := Lookup(name)
	return v
}

// Lookup is the value of the variable, or of its file secret, and whether
// either is set, as os.LookupEnv. A variable set to "" is set: its file is
// not read.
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
	raw, err := os.ReadFile(path)
	if err != nil {
		slog.Error("Failed to read file for "+name+"_FILE", "path", path, "error", err)
		return "", false
	}
	v := strings.TrimSpace(string(raw))
	if err := os.Setenv(name, v); err != nil {
		return "", false
	}
	return v, true
}
