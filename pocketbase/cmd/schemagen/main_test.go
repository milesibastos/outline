package main

import (
	"strings"
	"testing"
)

func TestToIndexPredicates(t *testing.T) {
	cases := []struct {
		name      string
		predicate string
		where     string
		ok        bool
	}{
		{
			name:      "null checks",
			predicate: `(("sourceId" IS NOT NULL) AND ("deletedAt" IS NULL))`,
			where:     `WHERE (("sourceId" != '') AND ("deletedAt" = ''))`,
			ok:        true,
		},
		{
			name:      "text cast",
			predicate: `((status)::text = 'pending'::text)`,
			where:     `WHERE ((status) = 'pending')`,
			ok:        true,
		},
		{
			name:      "any array",
			predicate: `((state)::text = ANY ((ARRAY['created'::character varying, 'in_progress'::character varying])::text[]))`,
			where:     `WHERE ((state) IN ('created', 'in_progress'))`,
			ok:        true,
		},
		{
			name:      "renamed column",
			predicate: `("collectionId" IS NOT NULL)`,
			where:     `WHERE ("outlineCollectionId" != '')`,
			ok:        true,
		},
		{
			name:      "multi-word cast",
			predicate: `("expiresAt" > '2020-01-01 00:00:00+00'::timestamp with time zone)`,
			where:     `WHERE ("expiresAt" > '2020-01-01 00:00:00+00')`,
			ok:        true,
		},
		{
			name:      "quoted enum cast",
			predicate: `(type = 'backlink'::"enum_Relationships")`,
			where:     `WHERE (type = 'backlink')`,
			ok:        true,
		},
		{
			name:      "untranslatable cast",
			predicate: `("ownerIds" <> '{}'::uuid[])`,
			ok:        false,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, ok := toIndex(index{
				Table: "t", Name: "t_idx", Method: "btree",
				Columns: []string{"id"}, Descending: []bool{false}, ColumnCount: 1,
				Predicate: tc.predicate,
			}, map[string]bool{})
			if ok != tc.ok {
				t.Fatalf("expected ok=%v, got %v (%s)", tc.ok, ok, got)
			}
			if ok && !strings.HasSuffix(got, tc.where) {
				t.Fatalf("expected %q to end with %q", got, tc.where)
			}
		})
	}
}

func TestUniqueIndexSkipsEmptyNullableColumns(t *testing.T) {
	got, ok := toIndex(index{
		Table: "teams", Name: "teams_domain_key", Method: "btree", Unique: true,
		Columns: []string{"domain"}, Descending: []bool{false}, ColumnCount: 1,
	}, map[string]bool{"domain": true})
	if !ok || !strings.HasSuffix(got, `WHERE "domain" != ''`) {
		t.Fatalf("expected the index to skip empty domains, got %q", got)
	}
}
