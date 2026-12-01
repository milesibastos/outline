package files

import (
	"os"
	"strconv"
	"strings"
)

// Config holds the settings of Outline's file storage. ConfigFromEnv reads
// them from the same environment variables Outline's Node server uses, so an
// existing .env keeps working.
type Config struct {
	// SecretKey signs upload and download URLs (SECRET_KEY). Outline's Node
	// server signs with the same key and algorithm, so URLs issued by either
	// server verify on the other.
	SecretKey string

	// URL is the public origin used to build absolute signed URLs (URL).
	// When empty, signed URLs are relative.
	URL string

	// KeyPrefix is prepended to every Outline key inside PocketBase's
	// filesystem (FILE_STORAGE_PREFIX, default "outline"), keeping Outline's
	// files apart from PocketBase's own record files. Set it to "" when
	// PocketBase's S3 settings point at a bucket Outline already populated.
	KeyPrefix string

	// UploadMaxSize, ImportMaxSize and WorkspaceImportMaxSize are the upload
	// limits in bytes per attachment preset.
	UploadMaxSize          int64
	ImportMaxSize          int64
	WorkspaceImportMaxSize int64

	// DefaultACL is the ACL of non-avatar attachments (AWS_S3_ACL).
	DefaultACL string

	// UploadMethod is "post" (default) or "put" (AWS_S3_UPLOAD_METHOD).
	// PocketBase storage only supports "post".
	UploadMethod string

	// ResolveActor returns the user making a request, or nil when the request
	// is anonymous. Defaults to DefaultActorResolver.
	ResolveActor ActorResolver

	// CanUpdateDocument reports whether actor may attach files to the
	// document. Defaults to DefaultCanUpdateDocument.
	CanUpdateDocument DocumentAuthorizer
}

// ConfigFromEnv builds a Config from Outline's environment variables, with
// the same defaults and fallbacks as server/env.ts.
func ConfigFromEnv() Config {
	upload := firstInt(1000000, "FILE_STORAGE_UPLOAD_MAX_SIZE", "AWS_S3_UPLOAD_MAX_SIZE")
	prefix, ok := os.LookupEnv("FILE_STORAGE_PREFIX")
	if !ok {
		prefix = "outline"
	}
	acl := os.Getenv("AWS_S3_ACL")
	if acl == "" {
		acl = "private"
	}
	method := os.Getenv("AWS_S3_UPLOAD_METHOD")
	if method == "" {
		method = "post"
	}

	return Config{
		SecretKey:              os.Getenv("SECRET_KEY"),
		URL:                    strings.TrimRight(os.Getenv("URL"), "/"),
		KeyPrefix:              prefix,
		UploadMaxSize:          upload,
		ImportMaxSize:          firstInt(upload, "FILE_STORAGE_IMPORT_MAX_SIZE", "MAXIMUM_IMPORT_SIZE"),
		WorkspaceImportMaxSize: firstInt(upload, "FILE_STORAGE_WORKSPACE_IMPORT_MAX_SIZE", "MAXIMUM_IMPORT_SIZE"),
		DefaultACL:             acl,
		UploadMethod:           method,
	}
}

func (c *Config) withDefaults() {
	if c.KeyPrefix != "" {
		c.KeyPrefix = strings.Trim(c.KeyPrefix, "/")
	}
	if c.UploadMaxSize <= 0 {
		c.UploadMaxSize = 1000000
	}
	if c.ImportMaxSize <= 0 {
		c.ImportMaxSize = c.UploadMaxSize
	}
	if c.WorkspaceImportMaxSize <= 0 {
		c.WorkspaceImportMaxSize = c.UploadMaxSize
	}
	if c.DefaultACL == "" {
		c.DefaultACL = "private"
	}
	if c.UploadMethod == "" {
		c.UploadMethod = "post"
	}
	if c.ResolveActor == nil {
		c.ResolveActor = DefaultActorResolver
	}
	if c.CanUpdateDocument == nil {
		c.CanUpdateDocument = DefaultCanUpdateDocument
	}
}

// maxFileSize is the largest file any preset accepts.
func (c Config) maxFileSize() int64 {
	return max(c.UploadMaxSize, c.ImportMaxSize, c.WorkspaceImportMaxSize)
}

func firstInt(fallback int64, names ...string) int64 {
	for _, name := range names {
		if v, err := strconv.ParseInt(os.Getenv(name), 10, 64); err == nil {
			return v
		}
	}
	return fallback
}
