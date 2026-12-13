package capture

import (
	"net"
	"net/url"
	"path"
	"strings"
)

// Scope decides which tabs are recorded. A nil *Scope records everything
// (the Devpeek-managed browser). When attached to the user's own browser
// only local development pages are recorded, plus tabs Devpeek opened and
// any extra host patterns from config.
type Scope struct {
	Extra []string // host globs, e.g. "*.staging.example.com"
}

// Allows reports whether a page at rawURL is recorded.
func (s *Scope) Allows(rawURL string) bool {
	if s == nil {
		return true
	}
	if strings.HasPrefix(rawURL, "file:") {
		return true
	}
	u, err := url.Parse(rawURL)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") {
		return false
	}
	host := strings.ToLower(u.Hostname())
	if IsLocalDevHost(host) {
		return true
	}
	for _, p := range s.Extra {
		p = strings.ToLower(strings.TrimSpace(p))
		if p == "" {
			continue
		}
		if ok, _ := path.Match(p, host); ok {
			return true
		}
		if ok, _ := path.Match(p, u.Host); ok { // pattern with a port
			return true
		}
	}
	return false
}

// IsLocalDevHost reports hosts that only exist on a developer's machine or
// private network.
func IsLocalDevHost(host string) bool {
	host = strings.TrimSuffix(strings.ToLower(strings.Trim(host, "[]")), ".")
	switch host {
	case "localhost", "0.0.0.0", "host.docker.internal", "gateway.docker.internal":
		return true
	}
	for _, suf := range []string{".localhost", ".test", ".local", ".internal", ".lan", ".home.arpa", ".example"} {
		if strings.HasSuffix(host, suf) {
			return true
		}
	}
	ip := net.ParseIP(host)
	if ip == nil {
		return false
	}
	return ip.IsLoopback() || ip.IsPrivate() || ip.IsLinkLocalUnicast() || ip.IsUnspecified()
}
