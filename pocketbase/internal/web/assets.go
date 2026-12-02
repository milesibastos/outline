package web

import (
	"bytes"
	"crypto/md5"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"io/fs"
	"net/http"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/pocketbase/pocketbase/core"
)

const day = 24 * time.Hour

// publicAsset serves /images, /email and /fonts from public/, cacheable for
// seven days since the names carry no hash (server/routes/assets.ts).
func (s *server) publicAsset(dir string) func(e *core.RequestEvent) error {
	root := filepath.Join(s.cfg.Root, "public", dir)
	return func(e *core.RequestEvent) error {
		name, status := cleanAssetPath(e.Request.PathValue("path"))
		if status != 0 {
			return e.NoContent(status)
		}
		h := e.Response.Header()
		h.Set("Access-Control-Allow-Origin", "*")
		if !serveFile(e, root, name, cacheControl(7*day, false)) {
			h.Del("Access-Control-Allow-Origin")
			return notFound(e)
		}
		return nil
	}
}

// staticAsset serves /static from the Vite build, in production. The files
// are hashed, so they are immutable for a year, except the service worker,
// which browsers must revalidate to find new versions. A missing file is a
// 400, so that a CDN does not cache it and keeps serving older versions.
func (s *server) staticAsset(e *core.RequestEvent) error {
	name, status := cleanAssetPath(e.Request.PathValue("path"))
	if status != 0 {
		return e.NoContent(status)
	}
	h := e.Response.Header()
	h.Set("Service-Worker-Allowed", "/")
	h.Set("Access-Control-Allow-Origin", "*")
	cache := cacheControl(365*day, true)
	if path.Base(name) == "sw.js" {
		cache = "no-cache"
	}
	if name == "" || !serveFile(e, filepath.Join(s.cfg.Root, "build", "app"), name, cache) {
		return e.NoContent(http.StatusBadRequest)
	}
	return nil
}

// cleanAssetPath checks a request path inside an asset directory the way
// koa-send does: a null byte is a 400 and a path leaving the directory a
// 403. It returns the slash-separated name to open.
func cleanAssetPath(p string) (string, int) {
	if strings.ContainsRune(p, 0) {
		return "", http.StatusBadRequest
	}
	p = strings.ReplaceAll(p, `\`, "/")
	if slices.Contains(strings.Split(p, "/"), "..") {
		return "", http.StatusForbidden
	}
	return strings.Trim(path.Clean("/"+p), "/"), 0
}

// serveFile serves the regular file name under root with Cache-Control
// cache, and reports whether there was one.
func serveFile(e *core.RequestEvent, root, name, cache string) bool {
	if name == "" || name == "." {
		return false
	}
	f, err := os.DirFS(root).Open(name)
	if err != nil {
		return false
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil || !info.Mode().IsRegular() {
		return false
	}
	rs, ok := f.(io.ReadSeeker)
	if !ok {
		return false
	}
	e.Response.Header().Set("Cache-Control", cache)
	http.ServeContent(e.Response, e.Request, info.Name(), info.ModTime(), rs)
	return true
}

// cacheControl is the header koa-send writes for maxAge and immutable.
func cacheControl(maxAge time.Duration, immutable bool) string {
	v := "max-age=" + strconv.Itoa(int(maxAge/time.Second))
	if immutable {
		v += ",immutable"
	}
	return v
}

// locales serves the client's translations (loadClientLocale in
// server/routes/assets.ts).
type locales struct {
	dir   string
	mu    sync.Mutex
	cache map[string]locale
}

type locale struct {
	body []byte
	etag string
}

// newLocales reads translations from the build's copy, or from the source
// tree when there is no build.
func newLocales(root string) *locales {
	dir := filepath.Join(root, "build", "shared", "i18n", "locales")
	if _, err := os.Stat(dir); err != nil {
		dir = filepath.Join(root, "shared", "i18n", "locales")
	}
	return &locales{dir: dir, cache: map[string]locale{}}
}

// languages are the supported languages (shared/i18n/index.ts).
var languages = []string{
	"ca_ES", "zh_CN", "zh_TW", "cs_CZ", "da_DK", "nl_NL", "en_GB", "en_US",
	"fr_FR", "de_DE", "el_GR", "he_IL", "hu_HU", "id_ID", "it_IT", "ja_JP",
	"ko_KR", "nb_NO", "fa_IR", "pl_PL", "pt_BR", "pt_PT", "es_ES", "sv_SE",
	"tr_TR", "uk_UA", "vi_VN",
}

// load returns a translation file without the entries that match their key:
// the client shows the key when an entry is missing, so nothing changes.
func (l *locales) load(lng string) (locale, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if loc, ok := l.cache[lng]; ok {
		return loc, nil
	}
	raw, err := os.ReadFile(filepath.Join(l.dir, lng, "translation.json"))
	if err != nil {
		return locale{}, err
	}
	var translations map[string]string
	if err := json.Unmarshal(raw, &translations); err != nil {
		return locale{}, err
	}
	for k, v := range translations {
		if k == v {
			delete(translations, k)
		}
	}
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(translations); err != nil {
		return locale{}, err
	}
	body := bytes.TrimSuffix(buf.Bytes(), []byte("\n"))
	sum := md5.Sum(body)
	loc := locale{body: body, etag: `"` + hex.EncodeToString(sum[:]) + `"`}
	l.cache[lng] = loc
	return loc, nil
}

// locale is GET /locales/{lng}.json. The URLs do not change between
// releases, so the browser must revalidate the ETag before reusing one.
func (s *server) locale(e *core.RequestEvent) error {
	lng, ok := strings.CutSuffix(e.Request.PathValue("file"), ".json")
	if !ok || !slices.Contains(languages, lng) {
		return notFound(e)
	}
	loc, err := s.locales.load(lng)
	if errors.Is(err, fs.ErrNotExist) {
		return notFound(e)
	}
	if err != nil {
		return err
	}
	h := e.Response.Header()
	h.Set("Cache-Control", "public, no-cache")
	h.Set("ETag", loc.etag)
	h.Set("Access-Control-Allow-Origin", "*")
	h.Set("Content-Type", "application/json; charset=utf-8")
	if etagMatches(e.Request.Header.Get("If-None-Match"), loc.etag) {
		return e.NoContent(http.StatusNotModified)
	}
	return e.Blob(http.StatusOK, "application/json; charset=utf-8", loc.body)
}

// etagMatches reports whether an If-None-Match header names etag, weakly
// compared as the fresh module does.
func etagMatches(header, etag string) bool {
	if header == "" {
		return false
	}
	for _, tag := range strings.Split(header, ",") {
		tag = strings.TrimPrefix(strings.TrimSpace(tag), "W/")
		if tag == "*" || tag == etag {
			return true
		}
	}
	return false
}
