package imports

// Mirrors plugins/slab/server/tasks/SlabAPIImportTask.test.ts. The
// convertSlabFileLinks and isSlabFileUrl cases run in the sidecar, see
// server/sidecar/slab.test.ts.

import (
	"slices"
	"strings"
	"testing"

	"ganigeorgiev.com/pocketbase/dbx"

	"github.com/milesibastos/outline/pocketbase/internal/content"
)

func dir(title, pathInZip string, children ...*zipNode) *zipNode {
	return &zipNode{Name: title, Title: title, PathInZip: pathInZip, Children: children}
}

func file(name, pathInZip string) *zipNode {
	return &zipNode{Name: name, Title: strings.TrimSuffix(name, ".md"), PathInZip: pathInZip}
}

func TestSlabRootNodes(t *testing.T) {
	t.Run("unwraps a single root 'slab' directory into its children", func(t *testing.T) {
		eng := dir("Engineering", "slab/Engineering", file("doc.md", "slab/Engineering/doc.md"))
		product := dir("Product", "slab/Product", file("spec.md", "slab/Product/spec.md"))
		if got := slabRootNodes([]*zipNode{dir("slab", "slab", eng, product)}); !slices.Equal(got, []*zipNode{eng, product}) {
			t.Fatalf("got %v", got)
		}
	})
	t.Run("is case-insensitive on the wrapper directory name", func(t *testing.T) {
		child := dir("Team", "Slab/Team", file("a.md", "Slab/Team/a.md"))
		if got := slabRootNodes([]*zipNode{dir("Slab", "Slab", child)}); !slices.Equal(got, []*zipNode{child}) {
			t.Fatalf("got %v", got)
		}
	})
	t.Run("leaves multiple root directories untouched", func(t *testing.T) {
		nodes := []*zipNode{dir("Engineering", "Engineering", file("a.md", "Engineering/a.md")), dir("slab", "slab", file("b.md", "slab/b.md"))}
		if got := slabRootNodes(nodes); !slices.Equal(got, nodes) {
			t.Fatalf("got %v", got)
		}
	})
	t.Run("leaves a single non-'slab' root directory untouched", func(t *testing.T) {
		nodes := []*zipNode{dir("Engineering", "Engineering", file("doc.md", "Engineering/doc.md"))}
		if got := slabRootNodes(nodes); !slices.Equal(got, nodes) {
			t.Fatalf("got %v", got)
		}
	})
	t.Run("does not unwrap an empty 'slab' directory", func(t *testing.T) {
		nodes := []*zipNode{dir("slab", "slab")}
		if got := slabRootNodes(nodes); !slices.Equal(got, nodes) {
			t.Fatalf("got %v", got)
		}
	})
}

func TestSlugFromPostURL(t *testing.T) {
	for _, c := range []struct{ name, href, label, want string }{
		{"strips the post id from a slugged post link", "https://questdb.slab.com/posts/how-to-release-w7rkjimy", "", "how-to-release"},
		{"ignores a heading anchor", "https://triumph.slab.com/posts/event-bus-65nk4duh#hjiec", "", "event-bus"},
		{"decodes an encoded slug", "https://gravitee.slab.com/posts/%E2%9A%92%EF%B8%8F-better-software-yxtcvazk", "", "better-software"},
		{"uses the label for an id-only post link", "https://mlabs.slab.com/posts/j8zg8yst", "👋 Onboarding Guide", "onboarding-guide"},
		{"returns nothing for an id-only post link without a label", "https://mlabs.slab.com/posts/j8zg8yst", "", ""},
		{"returns nothing for a user link", "https://team.slab.com/users/38346437", "", ""},
		{"returns nothing for a topic link", "https://team.slab.com/topics/eng-abc12345", "", ""},
		{"returns nothing for a non-Slab URL", "https://example.com/posts/foo-abc12345", "", ""},
		{"returns nothing for a relative path", "./other.md", "", ""},

		// Beyond the Node tests: Go's URL keeps what URL normalizes, and
		// decodes what decodeURIComponent refuses.
		{"resolves the dot segments of the path", "https://team.slab.com/posts/./how-to-release-w7rkjimy", "", "how-to-release"},
		{"returns nothing for a slug that is not UTF-8", "https://team.slab.com/posts/foo%C3-w7rkjimy", "", ""},
	} {
		got, ok := slugFromPostURL(c.href, c.label)
		if got != c.want || ok != (c.want != "") {
			t.Errorf("%s: got %q, %v; want %q", c.name, got, ok, c.want)
		}
	}
}

func TestSlabLinkResolver(t *testing.T) {
	docMap := map[string]string{
		"Engineering/Project Overview Template.md": "doc-1",
		"Company/Onboarding/🙏 Getting a Laptop.md": "doc-2",
		"Product/[Sample] iOS App Project":         "doc-3",
		"Product/Q3 Roadmap.md":                    "doc-4",
	}
	resolve := func(docMap map[string]string, href, label string) string {
		id, _ := slabLinkResolver(docMap)(href, label)
		return id
	}
	for _, c := range []struct {
		name, href, label, want string
		docMap                  map[string]string
	}{
		{"resolves a post link to the document with the matching title", "https://walkers.slab.com/posts/project-overview-template-w7rkjimy", "", "doc-1", docMap},
		{"ignores emoji in titles", "https://walkers.slab.com/posts/getting-a-laptop-kyyl1mnw", "", "doc-2", docMap},
		{"ignores punctuation in titles", "https://walkers.slab.com/posts/sample-ios-app-project-c54ocw3u", "", "doc-3", docMap},
		{"matches a slug that has a hyphen between letters and digits", "https://walkers.slab.com/posts/q-3-roadmap-0dxs2ysx", "", "doc-4", docMap},
		{"resolves an id-only mention link by its label", "https://walkers.slab.com/posts/0dxs2ysx", "Q3 Roadmap", "doc-4", docMap},
		{"prefers an exact slug over a match without hyphens", "https://walkers.slab.com/posts/oncall-abc12345", "", "doc-a",
			map[string]string{"Team/Oncall.md": "doc-a", "Team/On Call.md": "doc-b"}},
		{"prefers an exact hyphenated slug", "https://walkers.slab.com/posts/on-call-abc12345", "", "doc-b",
			map[string]string{"Team/Oncall.md": "doc-a", "Team/On Call.md": "doc-b"}},
		{"does not resolve a slug that more than one document has", "https://walkers.slab.com/posts/weekly-sync-abc12345", "", "",
			map[string]string{"Engineering/Weekly Sync.md": "doc-a", "Product/Weekly Sync.md": "doc-b"}},
		{"returns nothing when no document matches", "https://walkers.slab.com/posts/secret-post-c54ocw3u", "", "", docMap},
	} {
		if got := resolve(c.docMap, c.href, c.label); got != c.want {
			t.Errorf("%s: got %q, want %q", c.name, got, c.want)
		}
	}

	// Beyond the Node tests: a folder keeps the dots of its name in its
	// title, so its slug does not take a post's.
	t.Run("slugs a folder by its whole name", func(t *testing.T) {
		docMap := map[string]string{"Engineering/Release v1.2": "doc-folder", "Product/Release v1.md": "doc-post"}
		for href, want := range map[string]string{
			"https://walkers.slab.com/posts/release-v-1-abc12345":   "doc-post",
			"https://walkers.slab.com/posts/release-v-1-2-abc12345": "doc-folder",
		} {
			if got := resolve(docMap, href, ""); got != want {
				t.Errorf("%s: got %q, want %q", href, got, want)
			}
		}
	})

	t.Run("rewrites the markdown link through the base resolver", func(t *testing.T) {
		got := rewriteInternalLinks("see [Overview](https://walkers.slab.com/posts/project-overview-template-w7rkjimy)",
			"Company/What We Stand For.md", docMap, slabLinkResolver(docMap))
		if got != "see [Overview](<<doc-1>>)" {
			t.Fatalf("got %q", got)
		}
	})
}

func TestSlabImportsAnExport(t *testing.T) {
	f := newTaskFixture(t)
	imp := f.runArchive(t, slabImporter, markdownZip(t,
		[2]string{"slab/Company/Handbook.md", "# Company handbook\n\n" +
			"See [Laptops](https://walkers.slab.com/posts/getting-a-laptop-kyyl1mnw)\n" +
			"and [🙏 Getting a Laptop](https://walkers.slab.com/posts/kyyl1mnw)."},
		[2]string{"slab/Company/Onboarding/🙏 Getting a Laptop.md", "Ask IT."},
	), importOptions{})

	cs := f.find(t, "collections", dbx.HashExp{"apiImportId": imp.Id})
	if len(cs) != 1 || cs[0].GetString("name") != "Company" {
		t.Fatalf("collections = %v", cs)
	}
	docs := f.imported(t, imp)
	handbook, laptop := docs["Handbook"], docs["🙏 Getting a Laptop"]
	if handbook == nil || laptop == nil {
		t.Fatalf("documents = %v", docs)
	}
	text := handbook.GetString("text")
	if !strings.Contains(text, "# Company handbook") || strings.Count(text, "/doc/"+laptop.Id) != 2 {
		t.Fatalf("handbook text = %q", text)
	}

	// Each page keeps its heading and asks the sidecar for the slab
	// transform, which the stub does not apply.
	stub := f.deps.Content.(*content.Stub)
	if len(stub.Converted) == 0 {
		t.Fatal("nothing converted")
	}
	for _, opts := range stub.Converted {
		if opts != (content.ConvertOptions{Transform: slabTransform}) {
			t.Fatalf("converted with %+v", opts)
		}
	}
}
