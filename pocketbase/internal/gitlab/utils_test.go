package gitlab

import (
	"encoding/base64"
	"reflect"
	"strings"
	"testing"

	"github.com/milesibastos/outline/pocketbase/internal/present"
)

// Mirrors GitLabUtils.sanitizeGitLabMarkdown's tests in
// plugins/gitlab/shared/GitLabUtils.test.ts.
func TestSanitizeMarkdown(t *testing.T) {
	template := strings.Join([]string{
		"---", "title: Bug Report", "---", "<!-- Please fill out this template -->", "[[_TOC_]]", "",
		"## Description", "", "This feature was {+added+} in v2 and [-removed-] in v3.", "",
		"<details>", "<summary>Steps to reproduce</summary>", "1. Go to page", "2. Click button", "</details>", "",
		"See also[^1].", "", "[^1]: Some reference",
	}, "\n")
	for _, tc := range []struct{ name, in, want string }{
		{"empty input", "", ""},
		{"only unsupported syntax", "<!-- only a comment -->", ""},
		{"standard markdown", "# Hello\n\nSome **bold** and *italic* text.", "# Hello\n\nSome **bold** and *italic* text."},
		{"front matter", "---\ntitle: Test\nauthor: Name\n---\n# Real content", "# Real content"},
		{"front matter with CRLF", "---\r\ntitle: Test\r\nauthor: Name\r\n---\r\n# Real content", "# Real content"},
		{"--- that is not front matter", "Some text\n---\nMore text", "Some text\n---\nMore text"},
		{"single-line comment", "Before <!-- comment --> After", "Before  After"},
		{"multi-line comment", "Before\n<!-- \nthis is\na comment\n-->\nAfter", "Before\n\nAfter"},
		{"overlapping comments", "Before <!<!-- inner -->-- outer --> After", "Before  After"},
		{"collapsible section", "<details>\n<summary>Click me</summary>\nHidden content\n</details>", "**Click me**\n\nHidden content"},
		{"[[_TOC_]]", "[[_TOC_]]\n\n# Heading", "# Heading"},
		{"[TOC]", "[TOC]\n\n# Heading", "# Heading"},
		{"inline addition", "This is {+added+} text", "This is added text"},
		{"inline addition with +", "Formula: {+a+b+c+}", "Formula: a+b+c"},
		{"inline deletion", "This is [-removed-] text", "This is ~~removed~~ text"},
		{"multiline blockquote", ">>>\nQuoted line 1\nQuoted line 2\n>>>", "Quoted line 1\nQuoted line 2"},
		{"footnote definition", "Some text[^1]\n\n[^1]: This is a footnote", "Some text"},
		{"footnote references", "Some text[^note] and more[^1] text", "Some text and more text"},
		{"include directive", "# Title\n\n::include{file=chapter1.md}\n\nMore text", "# Title\n\nMore text"},
		{"[TOC] and include directive with CRLF", "a\r\n[TOC]\r\nb\r\n::include{file=x}\r\nc", "a\r\n\r\nb\r\n\r\nc"},
		{"blank lines", "Line 1\n\n\n\n\nLine 2", "Line 1\n\nLine 2"},
		{"template", template, "## Description\n\nThis feature was added in v2 and ~~removed~~ in v3.\n\n**Steps to reproduce**\n\n1. Go to page\n2. Click button\n\nSee also."},
		{"long description", strings.Repeat("a", 50_000), strings.Repeat("a", 10_000)},
		{"comment left open by the cut", "Before <!-- " + strings.Repeat("a", 20_000) + " -->", "Before"},
		{"front matter left open by the cut", "---\ntitle: " + strings.Repeat("a", 20_000) + "\n---\n# Content", ""},
	} {
		got := sanitizeMarkdown(tc.in)
		if (got == nil) != (tc.want == "") || got != nil && *got != tc.want {
			t.Errorf("%s: got %v, want %q", tc.name, deref(got), tc.want)
		}
	}
}

func deref(s *string) any {
	if s == nil {
		return nil
	}
	return *s
}

func show(json string) string { return base64.StdEncoding.EncodeToString([]byte(json)) }

// Mirrors GitLabUtils.parseUrl's tests.
func TestParseURL(t *testing.T) {
	issue, mr, proj := present.UnfurlTypeIssue, present.UnfurlTypePR, present.UnfurlTypeProject
	for _, tc := range []struct {
		url, instance string
		want          *resource
	}{
		// Direct URLs.
		{"https://gitlab.com/speak/purser/-/issues/39", "", &resource{Type: issue, Owner: "speak", Repo: "purser", ID: 39}},
		{"https://gitlab.com/speak/purser/-/merge_requests/12", "", &resource{Type: mr, Owner: "speak", Repo: "purser", ID: 12}},
		{"https://gitlab.com/group/subgroup/repo/-/issues/5", "", &resource{Type: issue, Owner: "group/subgroup", Repo: "repo", ID: 5}},
		{"https://gitlab.com/speak/purser/-/work_items/39", "", &resource{Type: issue, Owner: "speak", Repo: "purser", ID: 39}},
		{"https://gitlab.com/group/subgroup/repo/-/work_items/5", "", &resource{Type: issue, Owner: "group/subgroup", Repo: "repo", ID: 5}},
		{"https://gitlab.com/speak/purser/-/pipelines/100", "", nil},
		{"https://gitlab.com/speak/purser", "", &resource{Type: proj, Owner: "speak", Repo: "purser"}},
		{"https://gitlab.com/speak", "", nil},
		{"https://github.com/speak/purser/-/issues/1", "", nil},
		{"https://gitlab.com/speak/purser/-/issues", "", nil},
		{"https://gitlab.com/group/subgroup/repo", "", &resource{Type: proj, Owner: "group/subgroup", Repo: "repo"}},
		{"https://gitlab.example.com/team/project/-/issues/10", "not-a-valid-url", nil},
		{"https://gitlab.com/explore/projects", "", nil},
		{"https://gitlab.com/help/topics", "", nil},
		{"https://gitlab.com/admin/users", "", nil},
		{"https://gitlab.com/dashboard/projects", "", nil},
		{"https://gitlab.com/users/someone", "", nil},
		{"https://gitlab.com/groups/mygroup", "", nil},

		// Base64 show parameters of list views.
		{"https://gitlab.com/speak/purser/-/issues?show=" + show(`{"iid":"39","full_path":"speak/purser","id":1215135}`), "", &resource{Type: issue, Owner: "speak", Repo: "purser", ID: 39}},
		{"https://gitlab.com/speak/purser/-/issues?show=eyJpaWQiOiIzOSIsImZ1bGxfcGF0aCI6InNwZWFrL3B1cnNlciIsImlkIjoxMjE1MTM1fQ%3D%3D", "", &resource{Type: issue, Owner: "speak", Repo: "purser", ID: 39}},
		{"https://gitlab.com/speak/purser/-/merge_requests?show=" + show(`{"iid":"7","full_path":"speak/purser","id":999}`), "", &resource{Type: mr, Owner: "speak", Repo: "purser", ID: 7}},
		{"https://gitlab.com/a/b/repo/-/issues?show=" + show(`{"iid":"2","full_path":"a/b/repo","id":500}`), "", &resource{Type: issue, Owner: "a/b", Repo: "repo", ID: 2}},
		{"https://gitlab.com/speak/purser/-/work_items?show=" + show(`{"iid":"39","full_path":"speak/purser","id":1215135}`), "", &resource{Type: issue, Owner: "speak", Repo: "purser", ID: 39}},
		{"https://gitlab.com/g/p/-/issues?show=eyJpaWQiOiIxMDAiLCJmdWxsX3BhdGgiOiJnL3A%2BPyIsImlkIjo5NzcwMH0%3D", "", &resource{Type: issue, Owner: "g", Repo: "p", ID: 100}},
		{"https://gitlab.com/speak/purser/-/issues?show=not-valid-base64!!!", "", nil},
		{"https://gitlab.com/speak/purser/-/issues?show=" + show(`{"full_path":"speak/purser","id":1}`), "", nil},

		// Group URLs.
		{"https://gitlab.com/groups/gitlab-org/-/work_items/1234", "", &resource{Type: issue, Owner: "gitlab-org", Scope: scopeGroup, ID: 1234}},
		{"https://gitlab.com/groups/gitlab-org/subgroup/-/work_items/5", "", &resource{Type: issue, Owner: "gitlab-org/subgroup", Scope: scopeGroup, ID: 5}},
		{"https://gitlab.com/groups/gitlab-org/-/epics/1234", "", &resource{Type: issue, Owner: "gitlab-org", Scope: scopeGroup, ID: 1234}},
		{"https://gitlab.com/groups/gitlab-org/-/work_items?show=" + show(`{"iid":"39","full_path":"gitlab-org","id":1215135}`), "", &resource{Type: issue, Owner: "gitlab-org", Scope: scopeGroup, ID: 39}},
		{"https://gitlab.com/groups/gitlab-org/-/milestones/3", "", nil},
		{"https://gitlab.com/groups/gitlab-org/subgroup", "", nil},

		// Self-hosted instances.
		{"https://git.example.com/team/project/-/issues/10", "https://git.example.com", &resource{Type: issue, Owner: "team", Repo: "project", ID: 10}},
		{"https://git.example.com/team/project", "https://git.example.com", &resource{Type: proj, Owner: "team", Repo: "project"}},
		{"https://gitlab.com/speak/purser/-/issues/1", "https://git.example.com", nil},

		// Host names in any case.
		{"https://GitLab.com/speak/purser/-/issues/39", "", &resource{Type: issue, Owner: "speak", Repo: "purser", ID: 39}},
		{"https://git.example.com/team/project/-/issues/10", "https://Git.Example.com", &resource{Type: issue, Owner: "team", Repo: "project", ID: 10}},
	} {
		if got := parseURL(tc.url, tc.instance); !reflect.DeepEqual(got, tc.want) {
			t.Errorf("parseURL(%q, %q) = %+v, want %+v", tc.url, tc.instance, got, tc.want)
		}
	}
}
