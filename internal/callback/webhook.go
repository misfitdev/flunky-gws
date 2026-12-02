package callback

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"os"
	"slices"
	"strings"
	"time"
)

var nonPublicRanges = []netip.Prefix{
	netip.MustParsePrefix("0.0.0.0/8"), netip.MustParsePrefix("100.64.0.0/10"),
	netip.MustParsePrefix("192.0.0.0/24"), netip.MustParsePrefix("192.0.2.0/24"),
	netip.MustParsePrefix("198.18.0.0/15"), netip.MustParsePrefix("198.51.100.0/24"),
	netip.MustParsePrefix("203.0.113.0/24"), netip.MustParsePrefix("240.0.0.0/4"),
	netip.MustParsePrefix("::/96"), netip.MustParsePrefix("64:ff9b::/96"),
	netip.MustParsePrefix("64:ff9b:1::/48"), netip.MustParsePrefix("100::/64"),
	netip.MustParsePrefix("2001::/32"), netip.MustParsePrefix("2001:db8::/32"),
	netip.MustParsePrefix("2002::/16"), netip.MustParsePrefix("fec0::/10"),
	// SIIT IPv4-translated addresses (RFC 7915) reach IPv4 hosts through a
	// translator; Unmap does not normalize this prefix.
	netip.MustParsePrefix("::ffff:0:0:0/96"),
}

func configuredHost(host string) bool {
	name := hostName(host)
	if name == "" {
		return false
	}
	for entry := range strings.SplitSeq(os.Getenv("FLOCI_GWS_HTTP_CALLBACK_HOSTS"), ",") {
		if name == hostName(entry) {
			return true
		}
	}
	return false
}

func AllowedWebhook(target *url.URL) bool {
	if !Allowed(target) {
		return false
	}
	host := target.Hostname()
	if ip, err := netip.ParseAddr(host); err == nil {
		return allowedAddress(host, ip)
	}
	return true
}

func allowedAddress(host string, ip netip.Addr) bool {
	// Prefix.Contains is false for any zoned address, which would let a
	// scoped literal such as fec0::1%eth0 skip every deny range.
	ip = ip.Unmap().WithZone("")
	if !ip.IsValid() || ip.IsUnspecified() || ip.IsMulticast() || ip.IsLinkLocalUnicast() || ip.IsLinkLocalMulticast() {
		return false
	}
	if hostName(host) == "localhost" {
		return ip.IsLoopback()
	}
	if literal, err := netip.ParseAddr(host); err == nil && literal.Unmap().IsLoopback() {
		return ip == literal.Unmap().WithZone("")
	}
	if configuredHost(host) {
		return ip.IsLoopback() || ip.IsGlobalUnicast()
	}
	return ip.IsGlobalUnicast() && !ip.IsPrivate() &&
		!slices.ContainsFunc(nonPublicRanges, func(prefix netip.Prefix) bool { return prefix.Contains(ip) })
}

// NewWebhookClient uses the IP chosen by the destination policy for the
// connection and leaves TLS verification tied to the original URL host.
func NewWebhookClient() *http.Client {
	dialer := &net.Dialer{Timeout: 2 * time.Second}
	transport := &http.Transport{
		DisableKeepAlives: true,
		DialContext: func(ctx context.Context, network, address string) (net.Conn, error) {
			return dialWebhook(ctx, network, address, net.DefaultResolver.LookupNetIP, dialer.DialContext)
		},
	}
	return &http.Client{
		Timeout:       2 * time.Second,
		Transport:     transport,
		CheckRedirect: func(_ *http.Request, _ []*http.Request) error { return http.ErrUseLastResponse },
	}
}

func dialWebhook(ctx context.Context, network, address string,
	resolve func(context.Context, string, string) ([]netip.Addr, error),
	dial func(context.Context, string, string) (net.Conn, error),
) (net.Conn, error) {
	host, port, err := net.SplitHostPort(address)
	if err != nil {
		return nil, err
	}
	var ips []netip.Addr
	if ip, err := netip.ParseAddr(host); err == nil {
		ips = []netip.Addr{ip}
	} else {
		ips, err = resolve(ctx, "ip", host)
		if err != nil {
			return nil, err
		}
	}
	var failed error
	for _, ip := range ips {
		if !allowedAddress(host, ip) {
			continue
		}
		conn, err := dial(ctx, network, net.JoinHostPort(ip.Unmap().String(), port))
		if err == nil {
			return conn, nil
		}
		failed = errors.Join(failed, err)
	}
	if failed != nil {
		return nil, failed
	}
	return nil, fmt.Errorf("no permitted webhook destination for %q", host)
}
