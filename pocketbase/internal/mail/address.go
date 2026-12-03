package mail

import (
	"errors"
	"net/mail"
	"net/netip"
	"regexp"
	"strconv"
	"strings"
)

// unquotedName matches a mailbox whose display name has no quotes, angle
// brackets or "@", so that a comma in it ("Company, Inc. <a@b.co>") is
// part of the name rather than a list of addresses.
var unquotedName = regexp.MustCompile(`^\s*([^"<>@]*?)\s*<([^<>]*)>\s*$`)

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
		if addr, err = mail.ParseAddress(strconv.Quote(m[1]) + " <" + m[2] + ">"); err != nil {
			return nil, err
		}
	}
	if !isEmail(addr.Address) {
		return nil, errors.New("mail: invalid email address " + strconv.Quote(addr.Address))
	}
	return addr, nil
}

// emailLabel is a label of a domain name, and emailTLD its last label.
var (
	emailLabel = regexp.MustCompile(`^[a-zA-Z0-9\x{a1}-\x{10ffff}]([a-zA-Z0-9\x{a1}-\x{10ffff}-]*[a-zA-Z0-9\x{a1}-\x{10ffff}])?$`)
	emailTLD   = regexp.MustCompile(`^([a-zA-Z\x{a1}-\x{10ffff}]{2,}|xn--[a-zA-Z0-9-]{2,})$`)
)

// isEmail is validator's isEmail with allow_ip_domain on the address that
// net/mail parsed: the domain is an IP address or a name with a top-level
// domain. It ports validator.js rather than use govalidator, whose
// checks differ.
func isEmail(address string) bool {
	at := strings.LastIndex(address, "@")
	if at <= 0 {
		return false
	}
	domain := address[at+1:]
	if _, err := netip.ParseAddr(domain); err == nil {
		return true
	}
	labels := strings.Split(domain, ".")
	if len(labels) < 2 || !emailTLD.MatchString(labels[len(labels)-1]) {
		return false
	}
	for _, l := range labels {
		if len(l) > 63 || !emailLabel.MatchString(l) {
			return false
		}
	}
	return true
}

// isGroup reports whether value is a group ("Name: a@b.co;"), which
// net/mail parses as its one member: it has a colon outside quotes and
// angle brackets.
func isGroup(value string) bool {
	quoted, angle := false, false
	for i := 0; i < len(value); i++ {
		switch c := value[i]; {
		case quoted && c == '\\':
			i++
		case c == '"':
			quoted = !quoted
		case quoted:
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
