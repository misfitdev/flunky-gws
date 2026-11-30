// Package callback validates URLs used for local emulator callbacks.
package callback

import (
	"net"
	"net/url"
	"os"
	"strings"
)

func Allowed(target *url.URL) bool {
	if target == nil || target.Hostname() == "" || target.User != nil || target.Fragment != "" {
		return false
	}
	if target.Scheme == "https" {
		return true
	}
	if target.Scheme != "http" {
		return false
	}
	host := strings.ToLower(strings.TrimSuffix(target.Hostname(), "."))
	if host == "localhost" {
		return true
	}
	if ip := net.ParseIP(host); ip != nil && ip.IsLoopback() {
		return true
	}
	for _, allowed := range strings.Split(os.Getenv("FLOCI_GWS_HTTP_CALLBACK_HOSTS"), ",") {
		if host == strings.ToLower(strings.TrimSpace(allowed)) {
			return true
		}
	}
	return false
}
