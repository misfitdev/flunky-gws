package callback

import (
	"context"
	"net"
	"net/netip"
	"net/url"
	"testing"
)

func TestWebhookDialUsesOnlyPermittedResolvedAddress(t *testing.T) {
	t.Setenv("FLOCI_GWS_HTTP_CALLBACK_HOSTS", " fixture.test. ,")
	for _, tc := range []struct {
		host  string
		ips   []string
		dials []string
	}{
		{"public.test", []string{"192.168.10.2", "8.8.8.8"}, []string{"8.8.8.8:443"}},
		{"public.test", []string{"127.0.0.1", "fd00::1"}, nil},
		{"site-local.test", []string{"fec0::1"}, nil},
		{"siit.test", []string{"::ffff:0:a00:1"}, nil},
		{"zoned-siit.test", []string{"::ffff:0:a00:1%eth0"}, nil},
		{"zoned-site-local.test", []string{"fec0::1%eth0"}, nil},
		{"zoned-6to4.test", []string{"2002::1%eth0"}, nil},
		{"fixture.test", []string{"192.168.10.2"}, []string{"192.168.10.2:443"}},
		{"localhost", []string{"192.168.10.2", "::1"}, []string{"[::1]:443"}},
		{"127.0.0.1", nil, []string{"127.0.0.1:443"}},
		{"::1%lo0", nil, []string{"[::1%lo0]:443"}},
	} {
		t.Run(tc.host, func(t *testing.T) {
			var calls []string
			_, err := dialWebhook(t.Context(), "tcp", net.JoinHostPort(tc.host, "443"),
				func(_ context.Context, _, host string) ([]netip.Addr, error) {
					if host != tc.host {
						t.Errorf("resolved %q, want %q", host, tc.host)
					}
					var ips []netip.Addr
					for _, ip := range tc.ips {
						ips = append(ips, netip.MustParseAddr(ip))
					}
					return ips, nil
				}, func(_ context.Context, _, address string) (net.Conn, error) {
					calls = append(calls, address)
					return nil, nil
				})
			if len(calls) != len(tc.dials) || (err == nil) != (len(tc.dials) > 0) {
				t.Fatalf("dialed %v, want %v, error %v", calls, tc.dials, err)
			}
			for i, address := range calls {
				if address != tc.dials[i] {
					t.Fatalf("dial used %q, want %q", address, tc.dials[i])
				}
			}
		})
	}
}

func TestCallbackAuthoritySyntax(t *testing.T) {
	for _, raw := range []string{"https://example.test:443:444/callback", "https://example.test:65536/callback",
		"http://localhost:/callback", "http://[127.0.0.1]:8080/callback"} {
		target, err := url.Parse(raw)
		if err == nil && Allowed(target) {
			t.Errorf("accepted malformed authority for %q", raw)
		}
	}
	target, err := url.Parse("http://[::1]:8080/callback")
	if err != nil || !Allowed(target) {
		t.Fatalf("rejected IPv6 loopback callback: %v", err)
	}
}
