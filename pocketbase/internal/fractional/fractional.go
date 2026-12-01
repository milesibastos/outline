// Package fractional generates string sort keys that fall between two others,
// so that moving an item in an ordered list only rewrites that item's key.
//
// It is a port of the "fractional-index" npm package (v1.0.0, MIT, Copyright
// (c) 2021 Elastic Projects, Inc) that Outline uses for the index of stars,
// pins and collections, so keys written by either implementation interleave.
// Keys compare by byte order, which is SQLite's default BINARY collation and
// matches the `collate "C"` ordering Outline uses in Postgres.
package fractional

import (
	"errors"
	"fmt"
	"strings"
)

const (
	zero       = 32  // " ", the beginning of the printable ASCII range
	upperLimit = 127 // the end of the printable ASCII range + 1
)

var (
	// ErrTrailingZero is returned when a bound ends in the zero digit.
	ErrTrailingZero = errors.New("fractional: trailing zero")

	// ErrInvalidKey is returned when a bound holds a byte outside the
	// printable ASCII range, which the digits are built on.
	ErrInvalidKey = errors.New("fractional: keys must be printable ASCII")
)

// Between returns a key that sorts after a and before b. An empty a means
// "before the first key", and an empty b means "after the last key".
func Between(a, b string) (string, error) {
	if !printable(a) || !printable(b) {
		return "", ErrInvalidKey
	}
	if b != "" && a >= b {
		return "", fmt.Errorf("fractional: %q >= %q", a, b)
	}
	if strings.HasSuffix(a, string(rune(zero))) || strings.HasSuffix(b, string(rune(zero))) {
		return "", ErrTrailingZero
	}
	return between(a, b, b != ""), nil
}

// between mirrors the JS implementation, where hasB stands for b !== null.
func between(a, b string, hasB bool) string {
	if hasB && b != "" {
		// remove the longest common prefix, padding a with zeros as we go
		n := 0
		for n < len(b) && charAt(a, n) == b[n] {
			n++
		}
		if n > 0 {
			return b[:n] + between(sliceFrom(a, n), b[n:], true)
		}
	}

	// the first digits (or lack of a digit) are different
	digitA := zero
	if a != "" {
		digitA = int(a[0])
	}
	digitB := upperLimit
	if hasB {
		if b == "" {
			// JS reads "".charCodeAt(0) as NaN, which skips the midpoint
			digitB = digitA
		} else {
			digitB = int(b[0])
		}
	}
	if digitB-digitA > 1 {
		// Math.round(0.5 * (a + b)) rounds halves up
		return string(rune((digitA + digitB + 1) / 2))
	}

	// the first digits are consecutive
	if hasB && len(b) > 1 {
		return b[:1]
	}
	return string(rune(digitA)) + between(sliceFrom(a, 1), "", false)
}

// printable reports whether every byte of s is a digit, so that a digit
// written back with string(rune(d)) is that same single byte.
func printable(s string) bool {
	for i := 0; i < len(s); i++ {
		if s[i] < zero || s[i] >= upperLimit {
			return false
		}
	}
	return true
}

func charAt(s string, i int) byte {
	if i < len(s) {
		return s[i]
	}
	return zero
}

func sliceFrom(s string, i int) string {
	if i >= len(s) {
		return ""
	}
	return s[i:]
}
