package api

import (
	"net/url"
	"slices"
)

// ReadSort reads the sort and direction of a list endpoint whose schema
// takes a column name (sort, refined against the model's attributes, by
// default fallback) and a direction that is DESC unless "ASC" is sent.
func ReadSort(b Body, fallback string, allowed []string) (sort, direction string, err error) {
	if direction, err = b.String("direction"); err != nil {
		return "", "", err
	}
	if direction != "ASC" {
		direction = "DESC"
	}
	if sort, err = b.String("sort"); err != nil {
		return "", "", err
	}
	if sort == "" {
		sort = fallback
	}
	if !slices.Contains(allowed, sort) {
		return "", "", ValidationError("sort: Invalid sort parameter")
	}
	return sort, direction, nil
}

// IsURL is zod's z.url(): an absolute url with a scheme and a host (or an
// opaque part, as in mailto:).
func IsURL(s string) bool {
	u, err := url.Parse(s)
	return err == nil && u.Scheme != "" && (u.Host != "" || u.Opaque != "")
}
