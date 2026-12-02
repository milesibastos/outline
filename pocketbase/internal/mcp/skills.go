package mcp

import (
	"crypto/sha256"
	"embed"
	"encoding/base64"
	"encoding/hex"
	"fmt"
	"io/fs"
	"mime"
	"path"
	"regexp"
	"slices"
	"strings"
	"sync"

	"go.yaml.in/yaml/v3"
)

// skillsExtensionID is the identifier of the MCP skills extension
// (SEP-2640).
const skillsExtensionID = "io.modelcontextprotocol/skills"

// skillFiles are server/mcp/skills, copied here so the binary carries them.
// TestSkillsMatchNode keeps the copy in sync.
//
//go:embed skills
var skillFiles embed.FS

const skillURIPrefix = "skill://outline"

// skillCacheTTL is how long clients may cache the skill manifests (ms).
const skillCacheTTL = 60 * 60 * 1000

type skillFile struct {
	uri, mimeType string
	size          int
	digest        string

	// contents is the file as a resource read.
	contents ResourceContents
}

type skill struct {
	uri         string
	frontmatter map[string]any
	files       []skillFile

	// manifest is the skill as skills/list and skills/get present it.
	manifest map[string]any
}

// skills reads the embedded skills once.
var skills = sync.OnceValues(func() ([]skill, error) { return readSkills(skillFiles, "skills") })

var skillName = regexp.MustCompile(`^[a-z0-9]+(-[a-z0-9]+)*$`)

// readSkills reads every skill directory under root, as loadSkills: each
// needs a SKILL.md whose frontmatter names it after its directory.
func readSkills(fsys fs.FS, root string) ([]skill, error) {
	entries, err := fs.ReadDir(fsys, root)
	if err != nil {
		return nil, err
	}
	var out []skill
	for _, entry := range entries {
		if !entry.IsDir() {
			continue
		}
		dir := entry.Name()
		base := path.Join(root, dir)
		uri := fmt.Sprintf("%s/%s/SKILL.md", skillURIPrefix, dir)
		var files []skillFile
		err := fs.WalkDir(fsys, base, func(p string, d fs.DirEntry, err error) error {
			if err != nil || d.IsDir() {
				return err
			}
			content, err := fs.ReadFile(fsys, p)
			if err != nil {
				return err
			}
			rel := strings.TrimPrefix(p, base+"/")
			sum := sha256.Sum256(content)
			f := skillFile{
				uri:      fmt.Sprintf("%s/%s/%s", skillURIPrefix, dir, rel),
				mimeType: mimeType(rel),
				size:     len(content),
				digest:   "sha256:" + hex.EncodeToString(sum[:]),
			}
			f.contents = ResourceContents{URI: f.uri, MimeType: f.mimeType}
			if isText(f.mimeType) {
				f.contents.Text = string(content)
			} else {
				f.contents.Blob = base64.StdEncoding.EncodeToString(content)
			}
			files = append(files, f)
			return nil
		})
		if err != nil {
			return nil, err
		}
		slices.SortFunc(files, func(a, b skillFile) int { return strings.Compare(a.uri, b.uri) })

		i := slices.IndexFunc(files, func(f skillFile) bool { return f.uri == uri })
		if i < 0 {
			return nil, fmt.Errorf("skill %q is missing SKILL.md", dir)
		}
		frontmatter, err := parseFrontmatter([]byte(files[i].contents.Text))
		if err != nil {
			return nil, fmt.Errorf("skill %q: %w", dir, err)
		}
		if frontmatter["name"] != dir {
			return nil, fmt.Errorf("skill name %q must match its directory %q", frontmatter["name"], dir)
		}
		resources := make([]any, len(files))
		for i, f := range files {
			resources[i] = map[string]any{"uri": f.uri, "digest": f.digest, "size": f.size}
		}
		out = append(out, skill{uri: uri, frontmatter: frontmatter, files: files, manifest: map[string]any{
			"uri": uri, "frontmatter": frontmatter, "resources": resources,
		}})
	}
	return out, nil
}

var frontmatterBlock = regexp.MustCompile(`^---\r?\n([\s\S]*?)\r?\n---(?:\r?\n|$)`)

// parseFrontmatter reads the YAML frontmatter of a SKILL.md, which needs a
// kebab-case name and a description.
func parseFrontmatter(markdown []byte) (map[string]any, error) {
	m := frontmatterBlock.FindSubmatch(markdown)
	if m == nil {
		return nil, fmt.Errorf("SKILL.md must begin with YAML frontmatter")
	}
	var out map[string]any
	if err := yaml.Unmarshal(m[1], &out); err != nil {
		return nil, err
	}
	name, _ := out["name"].(string)
	description, _ := out["description"].(string)
	if !skillName.MatchString(name) || description == "" {
		return nil, fmt.Errorf("SKILL.md frontmatter needs a kebab-case name and a description")
	}
	return out, nil
}

// mimeType is mime.lookup: the type of a file by its extension.
func mimeType(name string) string {
	ext := path.Ext(name)
	if ext == ".md" || ext == ".markdown" {
		return "text/markdown"
	}
	if t := mime.TypeByExtension(ext); t != "" {
		t, _, _ = strings.Cut(t, ";")
		return t
	}
	return "application/octet-stream"
}

// isText is mime.charset: whether a type is read as UTF-8 text.
func isText(mimeType string) bool {
	return strings.HasPrefix(mimeType, "text/") || mimeType == "application/json" || mimeType == "application/javascript"
}

// addSkills serves each skill file as a skill:// resource, and the skills
// extension's skills/list and skills/get methods.
func (s *Server) addSkills() error {
	all, err := skills()
	if err != nil {
		return err
	}
	for _, sk := range all {
		for _, f := range sk.files {
			r := Resource{URI: f.uri, MimeType: f.mimeType, Name: path.Base(f.uri)}
			if f.uri == sk.uri {
				r.Name = sk.frontmatter["name"].(string)
				r.Description = sk.frontmatter["description"].(string)
			}
			r.Read = func() (ResourceContents, error) { return f.contents, nil }
			s.AddResource(r)
		}
	}
	if s.Extensions == nil {
		s.Extensions = map[string]any{}
	}
	s.Extensions[skillsExtensionID] = map[string]any{}

	s.handle("skills/list", func(*message) (any, error) {
		list := make([]any, len(all))
		for i, sk := range all {
			list[i] = sk.manifest
		}
		return map[string]any{"resultType": "complete", "skills": list, "ttlMs": skillCacheTTL, "cacheScope": "public"}, nil
	})
	s.handle("skills/get", func(m *message) (any, error) {
		uri, ok := m.stringParam("uri")
		if !ok {
			return nil, InvalidParams("Invalid params: uri: Invalid input: expected string")
		}
		for _, sk := range all {
			if sk.uri == uri {
				return map[string]any{"resultType": "complete", "skill": sk.manifest, "ttlMs": skillCacheTTL, "cacheScope": "public"}, nil
			}
		}
		return nil, InvalidParams("No skill is served at %s", uri)
	})
	return nil
}
