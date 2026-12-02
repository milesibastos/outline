package mcp

import (
	"bytes"
	"crypto/sha256"
	"embed"
	"encoding/base64"
	"encoding/hex"
	"fmt"
	"io/fs"
	"mime"
	"path"
	"regexp"
	"sort"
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
	content       []byte
	digest        string
}

type skill struct {
	uri         string
	frontmatter map[string]any
	files       []skillFile
}

var (
	loadSkillsOnce sync.Once
	loadedSkills   []skill
	loadSkillsErr  error
)

// skills reads the embedded skills once.
func skills() ([]skill, error) {
	loadSkillsOnce.Do(func() { loadedSkills, loadSkillsErr = readSkills(skillFiles, "skills") })
	return loadedSkills, loadSkillsErr
}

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
			files = append(files, skillFile{
				uri:      fmt.Sprintf("%s/%s/%s", skillURIPrefix, dir, rel),
				mimeType: mimeType(rel),
				content:  content,
				digest:   "sha256:" + hex.EncodeToString(sum[:]),
			})
			return nil
		})
		if err != nil {
			return nil, err
		}
		sort.Slice(files, func(i, j int) bool { return files[i].uri < files[j].uri })

		var manifest *skillFile
		for i := range files {
			if files[i].uri == uri {
				manifest = &files[i]
			}
		}
		if manifest == nil {
			return nil, fmt.Errorf("skill %q is missing SKILL.md", dir)
		}
		frontmatter, err := parseFrontmatter(manifest.content)
		if err != nil {
			return nil, fmt.Errorf("skill %q: %w", dir, err)
		}
		if frontmatter["name"] != dir {
			return nil, fmt.Errorf("skill name %q must match its directory %q", frontmatter["name"], dir)
		}
		out = append(out, skill{uri: uri, frontmatter: frontmatter, files: files})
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
	switch ext {
	case ".md", ".markdown":
		return "text/markdown"
	case "":
		return "application/octet-stream"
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
			r.Read = func() (ResourceContents, error) {
				c := ResourceContents{URI: f.uri, MimeType: f.mimeType}
				if isText(f.mimeType) {
					c.Text = string(f.content)
				} else {
					c.Blob = base64.StdEncoding.EncodeToString(f.content)
				}
				return c, nil
			}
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
			list[i] = sk.present()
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
				return map[string]any{"resultType": "complete", "skill": sk.present(), "ttlMs": skillCacheTTL, "cacheScope": "public"}, nil
			}
		}
		return nil, InvalidParams("No skill is served at %s", uri)
	})
	return nil
}

func (sk skill) present() map[string]any {
	resources := make([]any, len(sk.files))
	for i, f := range sk.files {
		resources[i] = map[string]any{"uri": f.uri, "digest": f.digest, "size": len(f.content)}
	}
	return map[string]any{"uri": sk.uri, "frontmatter": sk.frontmatter, "resources": resources}
}

func decodeBase64(s string) (string, error) {
	b, err := base64.StdEncoding.DecodeString(s)
	if err != nil {
		b, err = base64.RawStdEncoding.DecodeString(s)
	}
	return string(bytes.Clone(b)), err
}
