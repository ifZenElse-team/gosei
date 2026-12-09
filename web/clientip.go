package web

import (
	"net/netip"
	"strings"

	"github.com/gofiber/fiber/v3"
)

// clientIP is the address of the client: the peer of the connection, or —
// with WEB__TRUST_PROXY — the address the proxy in front reports.
//
// Forwarding headers can be written by anyone, so they are read only from
// a peer that is a trusted proxy: any peer when WEB__TRUSTED_PROXIES is
// empty (the application is reachable only through its proxy), a peer in
// those networks otherwise. X-Forwarded-For is read from the right: every
// proxy appends the address it received the request from, so the entries
// on the left are whatever the client sent. The client is the rightmost
// entry that is not itself a trusted proxy — with no list, the rightmost
// entry. X-Real-Ip is read only when there is no X-Forwarded-For.
// Whatever does not parse as an address is never taken: the peer is.
func (s *Server) clientIP(c fiber.Ctx) string {
	peer := c.IP()
	if !s.cfg.TrustProxy {
		return peer
	}
	trusted := func(a netip.Addr) bool {
		for _, p := range s.cfg.TrustedProxies {
			if p.Contains(a) {
				return true
			}
		}
		return false
	}
	if len(s.cfg.TrustedProxies) > 0 {
		if a, ok := parseHop(peer); !ok || !trusted(a) {
			return peer
		}
	}
	hops := c.Request().Header.PeekAll(fiber.HeaderXForwardedFor)
	if len(hops) == 0 {
		if a, ok := parseHop(c.Get("X-Real-Ip")); ok {
			return a.String()
		}
		return peer
	}
	// Several X-Forwarded-For headers are one list, in order.
	var list []string
	for _, h := range hops {
		list = append(list, strings.Split(string(h), ",")...)
	}
	client := ""
	for i := len(list) - 1; i >= 0; i-- {
		a, ok := parseHop(list[i])
		if !ok {
			break // a hop that is not an address: what is left of it is not trusted
		}
		client = a.String()
		if len(s.cfg.TrustedProxies) == 0 || !trusted(a) {
			return client
		}
	}
	if client != "" {
		return client // every hop is a trusted proxy: the first of them
	}
	return peer
}

// parseHop parses an entry of X-Forwarded-For: an address, with a port
// or without, IPv6 in brackets or not.
func parseHop(s string) (netip.Addr, bool) {
	s = strings.TrimSpace(s)
	if a, err := netip.ParseAddr(s); err == nil {
		return a.Unmap(), true
	}
	if ap, err := netip.ParseAddrPort(s); err == nil {
		return ap.Addr().Unmap(), true
	}
	if a, err := netip.ParseAddr(strings.TrimSuffix(strings.TrimPrefix(s, "["), "]")); err == nil {
		return a.Unmap(), true
	}
	return netip.Addr{}, false
}
