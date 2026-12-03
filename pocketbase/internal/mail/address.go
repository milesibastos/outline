package mail

import (
	"errors"
	"net/mail"
	"net/netip"
	"regexp"
	"strconv"
	"strings"
	"unicode/utf16"
)

// ParseMailbox is isMailboxAddress (server/utils/validators.ts): it parses
// SMTP_FROM_EMAIL and SMTP_REPLY_EMAIL, an email address alone or in mailbox
// format ("Display Name <email@example.com>"), and refuses a list or a
// group of addresses. As with nodemailer's addressparser, a display name may
// hold an unquoted comma. The address must be a valid email address, whose
// domain may be an IP address.
func ParseMailbox(value string) (*mail.Address, error) {
	if isGroup(value) {
		return nil, errors.New("mail: a group is not a mailbox")
	}
	addr, err := mail.ParseAddress(value)
	if err != nil {
		m := unquotedName.FindStringSubmatch(value)
		if m == nil || !strings.Contains(m[1], ",") {
			return nil, err
		}
		if addr, err = mail.ParseAddress(quoteName(m[1]) + " <" + m[2] + ">"); err != nil {
			return nil, err
		}
	}
	if !isEmail(addr.Address) {
		return nil, errors.New("mail: invalid email address " + strconv.Quote(addr.Address))
	}
	return addr, nil
}

// unquotedName matches a mailbox whose display name has no quotes, angle
// brackets or "@", so that a comma in it ("Company, Inc. <a@b.co>") is
// part of the name rather than a list of addresses.
var unquotedName = regexp.MustCompile(`^\s*([^"<>@]*?)\s*<([^<>]*)>\s*$`)

// nameEscaper escapes the characters a quoted-string cannot hold as they
// are (RFC 5322 quoted-pair).
var nameEscaper = strings.NewReplacer(`\`, `\\`, `"`, `\"`)

// quoteName writes name as an RFC 5322 quoted-string. Other characters,
// such as tabs and non-ASCII text, stay as they are.
func quoteName(name string) string {
	return `"` + nameEscaper.Replace(name) + `"`
}

// emailLabel is a label of a domain name, and emailTLD its last label.
var (
	emailLabel = regexp.MustCompile(`^[a-zA-Z0-9\x{a1}-\x{10ffff}]([a-zA-Z0-9\x{a1}-\x{10ffff}-]*[a-zA-Z0-9\x{a1}-\x{10ffff}])?$`)
	emailTLD   = regexp.MustCompile(`^([a-zA-Z\x{a1}-\x{10ffff}]{2,}|xn--[a-zA-Z0-9-]{2,})$`)
)

// isEmail is validator's isEmail with allow_ip_domain on the address that
// net/mail parsed: the domain is an IP address, bracketed or not, or a name
// with a top-level domain, and the address, its local part and its domain
// are within validator's lengths. It ports validator.js rather than use
// govalidator, whose checks differ.
func isEmail(address string) bool {
	at := strings.LastIndex(address, "@")
	if at <= 0 {
		return false
	}
	local, domain := address[:at], address[at+1:]
	if len(utf16.Encode([]rune(address))) > 254 || len(local) > 64 || len(domain) > 254 {
		return false
	}
	if _, err := netip.ParseAddr(domain); err == nil {
		return true
	}
	if literal, ok := strings.CutPrefix(domain, "["); ok {
		literal, ok = strings.CutSuffix(literal, "]")
		_, err := netip.ParseAddr(literal)
		return ok && err == nil
	}
	labels := strings.Split(domain, ".")
	if len(labels) < 2 || !emailTLD.MatchString(labels[len(labels)-1]) {
		return false
	}
	for _, l := range labels {
		if len(l) > 63 || !emailLabel.MatchString(l) || strings.ContainsFunc(l, isFullwidth) {
			return false
		}
	}
	return true
}

// isFullwidth reports whether r is a fullwidth form of an ASCII character,
// which validator's isFQDN refuses in a domain name.
func isFullwidth(r rune) bool { return r >= '\uff01' && r <= '\uff5e' }

// isGroup reports whether value is a group ("Name: a@b.co;"), which
// net/mail parses as its one member: it has a colon outside quotes,
// comments and angle brackets, as nodemailer's addressparser reads it.
func isGroup(value string) bool {
	quoted, comment, angle := false, false, false
	for i := 0; i < len(value); i++ {
		switch c := value[i]; {
		case quoted && c == '\\':
			i++
		case quoted:
			quoted = c != '"'
		case comment:
			comment = c != ')'
		case c == '"':
			quoted = true
		case c == '(':
			comment = true
		case c == '<':
			angle = true
		case c == '>':
			angle = false
		case c == ':' && !angle:
			return true
		}
	}
	return false
}
