package reqctx

import (
	"net/netip"
	"strings"
)

// NormalizeIP is normalizeIp (server/utils/ip.ts): the IP address to store
// (events.ip, users.lastActiveIp and lastSignedInIp, and
// share_subscriptions.ipAddress), or "" when value is not one. It takes the
// first address of an X-Forwarded-For chain, unmaps an IPv4-mapped IPv6
// address and drops an IPv6 zone. Addresses are written in their short form,
// so the expanded form that PocketBase's RealIP returns is stored as Outline
// stores it.
func NormalizeIP(value string) string {
	first, _, _ := strings.Cut(value, ",")
	addr, err := netip.ParseAddr(strings.TrimSpace(first))
	if err != nil {
		return ""
	}
	return addr.Unmap().WithZone("").String()
}
