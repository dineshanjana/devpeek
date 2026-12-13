package browser

import "testing"

func TestParseHostPortAndLoopback(t *testing.T) {
	for in, want := range map[string]string{"9222": "127.0.0.1:9222", ":9333": "127.0.0.1:9333", "localhost:9222": "localhost:9222", "http://127.0.0.1:9222/": "127.0.0.1:9222", "[::1]:9222": "::1:9222"} {
		h, p, err := parseHostPort(in)
		if err != nil || h+":"+itoa(p) != want {
			t.Errorf("parseHostPort(%q) = %s:%d %v, want %s", in, h, p, err, want)
		}
	}
	if _, _, err := parseHostPort("chrome"); err == nil {
		t.Error("want error for a bare word")
	}
	for _, h := range []string{"localhost", "127.0.0.1", "::1"} {
		if requireLoopback(h) != nil {
			t.Errorf("%s should be allowed", h)
		}
	}
	for _, h := range []string{"192.168.1.5", "example.com", "0.0.0.0"} {
		if requireLoopback(h) == nil {
			t.Errorf("%s should be refused", h)
		}
	}
}

func TestProductName(t *testing.T) {
	cases := []struct{ browser, ua, want string }{
		{"Chrome/158.0.8127.108", "Mozilla/5.0 … Chrome/158.0.0.0 Safari/537.36", "Chrome"},
		{"HeadlessChrome/158.0", "", "Chrome"},
		{"Chrome/131.0", "Mozilla/5.0 … Chrome/131.0.0.0 Safari/537.36 Edg/131.0.0.0", "Edge"},
		{"", "", "browser"},
	}
	for _, c := range cases {
		if got := productName(c.browser, c.ua); got != c.want {
			t.Errorf("productName(%q) = %q, want %q", c.browser, got, c.want)
		}
	}
}

func itoa(n int) string {
	s := ""
	for n > 0 {
		s = string(rune('0'+n%10)) + s
		n /= 10
	}
	return s
}
