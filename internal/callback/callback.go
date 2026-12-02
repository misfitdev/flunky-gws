package callback

import (
	"net/netip"
	"net/url"
	"strconv"
	"strings"
)

// Allowed validates redirect and callback URL syntax. Webhook delivery also
// validates the destination address before opening a connection.
func Allowed(target *url.URL) bool {
	if !ValidAuthority(target) || target.User != nil || target.Fragment != "" {
		return false
	}
	switch target.Scheme {
	case "https":
		return true
	case "http":
		host := target.Hostname()
		ip, _ := netip.ParseAddr(host)
		return hostName(host) == "localhost" || ip.Unmap().IsLoopback() || configuredHost(host)
	default:
		return false
	}
}

// ValidAuthority checks the host and optional port of an already parsed URL.
func ValidAuthority(target *url.URL) bool {
	if target == nil || hostName(target.Hostname()) == "" || strings.HasSuffix(target.Host, ":") {
		return false
	}
	host := target.Hostname()
	if strings.HasPrefix(target.Host, "[") {
		ip, err := netip.ParseAddr(host)
		if err != nil || !ip.Is6() {
			return false
		}
	} else if strings.ContainsAny(host, ":[]") {
		return false
	}
	if raw := target.Port(); raw != "" {
		port, err := strconv.ParseUint(raw, 10, 16)
		return err == nil && port != 0
	}
	return true
}

func hostName(host string) string {
	return strings.ToLower(strings.TrimSuffix(strings.TrimSpace(host), "."))
}
