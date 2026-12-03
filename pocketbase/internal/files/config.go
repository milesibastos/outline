package files

import (
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/milesibastos/outline/pocketbase/internal/auth"
	"github.com/milesibastos/outline/pocketbase/internal/env"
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

	// ExportMaxSize is the most bytes of attachments a workspace export may
	// include (MAXIMUM_EXPORT_SIZE). Outline defaults it to the machine's
	// memory; here 0, the default, means no limit.
	ExportMaxSize int64

	// DefaultACL is the ACL of non-avatar attachments (AWS_S3_ACL).
	DefaultACL string

	// Auth configures how the Outline session is read (see auth.OptionalUser).
	Auth auth.Config

	// ResolveActor returns the user making a request, or nil when the request
	// is anonymous. Defaults to DefaultActorResolver.
	ResolveActor ActorResolver

	// CanUpdateDocument reports whether actor may attach files to the
	// document. Defaults to DefaultCanUpdateDocument.
	CanUpdateDocument DocumentAuthorizer

	// CanReadDocument reports whether actor may list the document's
	// attachments. Defaults to DefaultCanReadDocument.
	CanReadDocument DocumentAuthorizer

	// FetchClient downloads the files of attachments.createFromUrl.
	// Defaults to NewFetchClient.
	FetchClient *http.Client

	// RequestTimeout is REQUEST_TIMEOUT, in milliseconds in the environment:
	// the time an import shares between downloading its images. Defaults to
	// 10 seconds.
	RequestTimeout time.Duration

	// ImportTimeout is FILE_STORAGE_IMPORT_TIMEOUT, in milliseconds in the
	// environment: how long an import may take to download one of its
	// attachments. Defaults to 60 seconds.
	ImportTimeout time.Duration
}

// ConfigFromEnv builds a Config from Outline's environment variables, with
// the same defaults and fallbacks as server/env.ts.
func ConfigFromEnv() Config {
	prefix, ok := env.Lookup("FILE_STORAGE_PREFIX")
	if !ok {
		prefix = "outline"
	}
	// The import limits fall back to FILE_STORAGE_UPLOAD_MAX_SIZE but not to
	// AWS_S3_UPLOAD_MAX_SIZE, as in server/env.ts.
	c := Config{
		SecretKey:              env.Get("SECRET_KEY"),
		URL:                    strings.TrimRight(env.Get("URL"), "/"),
		KeyPrefix:              prefix,
		UploadMaxSize:          firstInt(defaultMaxSize, "FILE_STORAGE_UPLOAD_MAX_SIZE", "AWS_S3_UPLOAD_MAX_SIZE"),
		ImportMaxSize:          firstInt(defaultMaxSize, "FILE_STORAGE_IMPORT_MAX_SIZE", "MAXIMUM_IMPORT_SIZE", "FILE_STORAGE_UPLOAD_MAX_SIZE"),
		WorkspaceImportMaxSize: firstInt(defaultMaxSize, "FILE_STORAGE_WORKSPACE_IMPORT_MAX_SIZE", "MAXIMUM_IMPORT_SIZE", "FILE_STORAGE_UPLOAD_MAX_SIZE"),
		ExportMaxSize:          firstInt(0, "MAXIMUM_EXPORT_SIZE"),
		DefaultACL:             env.Get("AWS_S3_ACL"),
		RequestTimeout:         time.Duration(firstInt(0, "REQUEST_TIMEOUT")) * time.Millisecond,
		ImportTimeout:          time.Duration(firstInt(0, "FILE_STORAGE_IMPORT_TIMEOUT")) * time.Millisecond,
		Auth:                   auth.ConfigFromEnv(),
	}
	c.WithDefaults()
	return c
}

// WithDefaults fills in unset fields with the Node server's defaults: a
// 1MB upload limit, which the import limits fall back to, and private ACLs.
func (c *Config) WithDefaults() {
	c.KeyPrefix = strings.Trim(c.KeyPrefix, "/")
	if c.UploadMaxSize <= 0 {
		c.UploadMaxSize = defaultMaxSize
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
	if c.ResolveActor == nil {
		c.ResolveActor = DefaultActorResolver
	}
	if c.CanUpdateDocument == nil {
		c.CanUpdateDocument = DefaultCanUpdateDocument
	}
	if c.CanReadDocument == nil {
		c.CanReadDocument = DefaultCanReadDocument
	}
	if c.FetchClient == nil {
		c.FetchClient = NewFetchClient()
	}
	if c.RequestTimeout <= 0 {
		c.RequestTimeout = 10 * time.Second
	}
	if c.ImportTimeout <= 0 {
		c.ImportTimeout = time.Minute
	}
}

// defaultMaxSize is the Node server's default upload limit in bytes.
const defaultMaxSize = 1000000

// maxFileSize is the largest file any preset accepts.
func (c Config) maxFileSize() int64 {
	return max(c.UploadMaxSize, c.ImportMaxSize, c.WorkspaceImportMaxSize)
}

func firstInt(fallback int64, names ...string) int64 {
	for _, name := range names {
		if v, err := strconv.ParseInt(env.Get(name), 10, 64); err == nil {
			return v
		}
	}
	return fallback
}
