// Package jsyaml writes YAML the way js-yaml's dump does with lineWidth -1,
// for the frontmatter Outline's exports write (OKFHelper). It supports
// what those need: block mappings whose values are strings or nested
// mappings, keys written as they are.
package jsyaml

import (
	"fmt"
	"math"
	"math/big"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"unicode/utf8"
)

// Pair is a key of a mapping and its value: a string or a Mapping.
type Pair struct {
	Key   string
	Value any
}

// Mapping is a mapping, in order.
type Mapping []Pair

// Dump is yaml.dump(m, { lineWidth: -1 }).
func Dump(m Mapping) string {
	var b strings.Builder
	writeMapping(&b, m, 0)
	return b.String()
}

// indent is js-yaml's default indent per level.
const indent = 2

func writeMapping(b *strings.Builder, m Mapping, level int) {
	pad := strings.Repeat(" ", indent*level)
	for _, p := range m {
		b.WriteString(pad + p.Key + ":")
		switch v := p.Value.(type) {
		case Mapping:
			b.WriteString("\n")
			writeMapping(b, v, level+1)
		case string:
			b.WriteString(" " + scalar(v, level+1) + "\n")
		default:
			panic(fmt.Sprintf("jsyaml: unsupported value %T", v))
		}
	}
}

// deprecatedBooleans are the YAML 1.1 booleans js-yaml quotes in its
// compatibility mode.
var deprecatedBooleans = []string{"y", "Y", "yes", "Yes", "YES", "on", "On", "ON", "n", "N", "no", "No", "NO", "off", "Off", "OFF"}

var deprecatedBase60 = regexp.MustCompile(`^[-+]?[0-9_]+(?::[0-9_]+)+(?:\.[0-9_]*)?$`)

// scalar is writeScalar for a mapping value at level: plain when it can
// be, single quoted on one line, a literal block over several, or double
// quoted with escapes when it has characters that cannot be printed.
func scalar(s string, level int) string {
	if s == "" {
		return "''"
	}
	if slices.Contains(deprecatedBooleans, s) || deprecatedBase60.MatchString(s) {
		return "'" + s + "'"
	}
	first, _ := utf8.DecodeRuneInString(s)
	last, _ := utf8.DecodeLastRuneInString(s)
	plain := plainSafeFirst(first) && last != ' ' && last != '\t' && last != ':'
	lineBreak := false
	prev := rune(-1)
	for _, c := range s {
		if c == '\n' {
			lineBreak = true
		} else if !printable(c) {
			return `"` + escape(s) + `"`
		}
		plain = plain && plainSafe(c, prev)
		prev = c
	}
	if !lineBreak {
		if plain && !ambiguous(s) {
			return s
		}
		return "'" + strings.ReplaceAll(s, "'", "''") + "'"
	}

	// A literal block, its lines indented under the key.
	header := "|"
	if strings.HasPrefix(strings.TrimLeft(s, "\n"), " ") {
		header += fmt.Sprint(indent)
	}
	switch {
	case strings.HasSuffix(s, "\n\n") || s == "\n":
		header += "+"
	case strings.HasSuffix(s, "\n"):
	default:
		header += "-"
	}
	pad := strings.Repeat(" ", indent*level)
	var body strings.Builder
	for line := range strings.SplitAfterSeq(s, "\n") {
		if line != "" && line != "\n" {
			body.WriteString(pad)
		}
		body.WriteString(line)
	}
	return header + "\n" + strings.TrimSuffix(body.String(), "\n")
}

// printable is isPrintable.
func printable(c rune) bool {
	return (c >= 0x20 && c <= 0x7E) ||
		(c >= 0xA1 && c <= 0xD7FF && c != 0x2028 && c != 0x2029) ||
		(c >= 0xE000 && c <= 0xFFFD && c != 0xFEFF) ||
		(c >= 0x10000 && c <= 0x10FFFF)
}

func whitespace(c rune) bool { return c == ' ' || c == '\t' }

// nsCharOrWhitespace is isNsCharOrWhitespace.
func nsCharOrWhitespace(c rune) bool {
	return printable(c) && c != 0xFEFF && c != '\r' && c != '\n'
}

// plainSafe is isPlainSafe for a block value (inblock): flow indicators
// are allowed.
func plainSafe(c, prev rune) bool {
	cIsNs := nsCharOrWhitespace(c)
	cIsNsChar := cIsNs && !whitespace(c)
	return (cIsNs && c != '#' && !(prev == ':' && !cIsNsChar)) ||
		(prev >= 0 && nsCharOrWhitespace(prev) && !whitespace(prev) && c == '#') ||
		(prev == ':' && cIsNsChar)
}

// plainSafeFirst is isPlainSafeFirst.
func plainSafeFirst(c rune) bool {
	return printable(c) && c != 0xFEFF && !whitespace(c) && !strings.ContainsRune("-?:,[]{}#&*!|=>'\"%@`", c)
}

var (
	floatPattern        = regexp.MustCompile(`^(?:[-+]?(?:[0-9]+)(?:\.[0-9]*)?(?:[eE][-+]?[0-9]+)?|\.[0-9]+(?:[eE][-+]?[0-9]+)?|[-+]?\.(?:inf|Inf|INF)|\.(?:nan|NaN|NAN))$`)
	floatSpecialPattern = regexp.MustCompile(`^(?:[-+]?\.(?:inf|Inf|INF)|\.(?:nan|NaN|NAN))$`)
	intPattern          = regexp.MustCompile(`^[-+]?(?:0b[01]+|0x[0-9a-fA-F]+|0o[0-7]+|[0-9]+)$`)
	datePattern         = regexp.MustCompile(`^[0-9]{4}-[0-9]{2}-[0-9]{2}$`)
	timePattern         = regexp.MustCompile(`^[0-9]{4}-[0-9][0-9]?-[0-9][0-9]?(?:[Tt]|[ \t]+)[0-9][0-9]?:[0-9]{2}:[0-9]{2}(?:\.[0-9]*)?(?:[ \t]*(?:Z|[-+][0-9][0-9]?(?::[0-9]{2})?))?$`)
)

// ambiguous is testImplicitResolving with the default schema: whether s
// would read back as a null, boolean, number, timestamp or merge key.
func ambiguous(s string) bool {
	switch s {
	case "~", "null", "Null", "NULL", "true", "True", "TRUE", "false", "False", "FALSE", "<<":
		return true
	}
	return isInt(s) || isFloat(s) || datePattern.MatchString(s) || timePattern.MatchString(s)
}

// isInt is resolveYamlInteger: an integer whose value is finite as a
// double, so that one too large for it is written plain.
func isInt(s string) bool {
	if !intPattern.MatchString(s) {
		return false
	}
	digits, base := strings.TrimLeft(s, "+-"), 10
	if len(digits) > 2 && digits[0] == '0' {
		switch digits[1] {
		case 'b':
			digits, base = digits[2:], 2
		case 'o':
			digits, base = digits[2:], 8
		case 'x':
			digits, base = digits[2:], 16
		}
	}
	n, ok := new(big.Int).SetString(digits, base)
	if !ok {
		return false
	}
	f, _ := new(big.Float).SetInt(n).Float64()
	return !math.IsInf(f, 0)
}

// isFloat is resolveYamlFloat: a float whose value is finite as a double,
// or .inf or .nan.
func isFloat(s string) bool {
	if !floatPattern.MatchString(s) {
		return false
	}
	if floatSpecialPattern.MatchString(s) {
		return true
	}
	f, _ := strconv.ParseFloat(s, 64)
	return !math.IsInf(f, 0)
}

// escapes are ESCAPE_SEQUENCES.
var escapes = map[rune]string{
	0x00: `\0`, 0x07: `\a`, 0x08: `\b`, 0x09: `\t`, 0x0A: `\n`, 0x0B: `\v`, 0x0C: `\f`, 0x0D: `\r`,
	0x1B: `\e`, 0x22: `\"`, 0x5C: `\\`, 0x85: `\N`, 0xA0: `\_`, 0x2028: `\L`, 0x2029: `\P`,
}

// escape is escapeString.
func escape(s string) string {
	var b strings.Builder
	for _, c := range s {
		seq, ok := escapes[c]
		switch {
		case ok:
			b.WriteString(seq)
		case printable(c):
			b.WriteRune(c)
		case c <= 0xFF:
			fmt.Fprintf(&b, `\x%02X`, c)
		case c <= 0xFFFF:
			fmt.Fprintf(&b, `\u%04X`, c)
		default:
			fmt.Fprintf(&b, `\U%08X`, c)
		}
	}
	return b.String()
}
