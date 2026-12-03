package env_test

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/milesibastos/outline/pocketbase/internal/env"
)

// Ports server/utils/environment.test.ts. Each case uses its own variables,
// as the cases share the process environment.
func TestFileSecrets(t *testing.T) {
	dir := t.TempDir()
	secret := func(name, contents string) string {
		path := filepath.Join(dir, name)
		if err := os.WriteFile(path, []byte(contents), 0o600); err != nil {
			t.Fatal(err)
		}
		return path
	}
	expect := func(t *testing.T, name, want string, wantSet bool) {
		t.Helper()

		// Lookup sets the variable it reads from a file, which t.Setenv does
		// not restore.
		t.Cleanup(func() { os.Unsetenv(name) })
		if got, ok := env.Lookup(name); got != want || ok != wantSet {
			t.Fatalf("Lookup(%q) = %q, %v; want %q, %v", name, got, ok, want, wantSet)
		}
	}

	t.Run("should read env value from file when _FILE suffix is used", func(t *testing.T) {
		t.Setenv("TEST_SECRET_FILE", secret("secret", "my-secret-value"))
		expect(t, "TEST_SECRET", "my-secret-value", true)
		if env.Get("TEST_SECRET") != "my-secret-value" {
			t.Fatal("Get does not read the file secret")
		}
	})
	t.Run("should trim whitespace and newlines from file contents", func(t *testing.T) {
		t.Setenv("TEST_TRIM_FILE", secret("trim", "  my-secret-value\n\n"))
		expect(t, "TEST_TRIM", "my-secret-value", true)
	})
	t.Run("should trim a byte order mark as String.prototype.trim does", func(t *testing.T) {
		t.Setenv("TEST_BOM_FILE", secret("bom", "\uFEFFmy-secret-value\u0085"))
		expect(t, "TEST_BOM", "my-secret-value\u0085", true)
	})
	t.Run("should not override existing env value with _FILE", func(t *testing.T) {
		t.Setenv("TEST_OVERRIDE", "direct-value")
		t.Setenv("TEST_OVERRIDE_FILE", secret("override", "file-value"))
		expect(t, "TEST_OVERRIDE", "direct-value", true)
	})
	t.Run("should not override empty-string env value with _FILE", func(t *testing.T) {
		t.Setenv("TEST_OVERRIDE_EMPTY", "")
		t.Setenv("TEST_OVERRIDE_EMPTY_FILE", secret("empty", "file-value"))
		expect(t, "TEST_OVERRIDE_EMPTY", "", true)
	})
	t.Run("should return the file path when reading the _FILE variable itself", func(t *testing.T) {
		path := secret("path", "my-secret-value")
		t.Setenv("TEST_PATH_FILE", path)
		expect(t, "TEST_PATH_FILE", path, true)
	})
	t.Run("should not materialize base variables that are never read", func(t *testing.T) {
		t.Setenv("TEST_AWS_TOKEN_FILE", secret("token", "rotating-token"))
		env.Get("TEST_AWS_TOKEN_FILE")
		if _, ok := os.LookupEnv("TEST_AWS_TOKEN"); ok {
			t.Fatal("the base variable was set without being read")
		}
	})
	t.Run("should not read SSL_CERT from OpenSSL's SSL_CERT_FILE", func(t *testing.T) {
		t.Setenv("SSL_CERT", "")
		os.Unsetenv("SSL_CERT")
		t.Setenv("SSL_CERT_FILE", secret("ca-bundle", "-----BEGIN CERTIFICATE-----\nMIIB\n-----END CERTIFICATE-----\n"))
		expect(t, "SSL_CERT", "", false)
	})
	t.Run("should read a base64 SSL_CERT from SSL_CERT_FILE", func(t *testing.T) {
		t.Setenv("SSL_CERT", "")
		os.Unsetenv("SSL_CERT")
		t.Setenv("SSL_CERT_FILE", secret("ssl-cert", "LS0tLS1CRUdJTiBDRVJUSUZJQ0FURS0tLS0t\n"))
		expect(t, "SSL_CERT", "LS0tLS1CRUdJTiBDRVJUSUZJQ0FURS0tLS0t", true)
	})
	t.Run("should cache the resolved value on the underlying record", func(t *testing.T) {
		path := secret("cache", "first-value")
		t.Setenv("TEST_CACHE_FILE", path)
		expect(t, "TEST_CACHE", "first-value", true)
		if os.Getenv("TEST_CACHE") != "first-value" {
			t.Fatal("the value was not set on the environment")
		}

		// Later reads do not read the file again.
		if err := os.Remove(path); err != nil {
			t.Fatal(err)
		}
		expect(t, "TEST_CACHE", "first-value", true)
	})
	t.Run("should handle missing file gracefully", func(t *testing.T) {
		t.Setenv("TEST_MISSING_FILE", filepath.Join(dir, "nonexistent"))
		expect(t, "TEST_MISSING", "", false)
	})
	t.Run("should skip _FILE entries with empty path", func(t *testing.T) {
		t.Setenv("TEST_EMPTY_FILE", "")
		expect(t, "TEST_EMPTY", "", false)
	})
	t.Run("should ignore a bare _FILE key with no base name", func(t *testing.T) {
		t.Setenv("_FILE", secret("bare", "value"))
		expect(t, "", "", false)
	})
	t.Run("should resolve multiple _FILE entries independently", func(t *testing.T) {
		t.Setenv("TEST_SECRET_KEY_FILE", secret("secret1", "value1"))
		t.Setenv("TEST_DATABASE_PASSWORD_FILE", secret("secret2", "value2"))
		expect(t, "TEST_SECRET_KEY", "value1", true)
		expect(t, "TEST_DATABASE_PASSWORD", "value2", true)
	})
}
