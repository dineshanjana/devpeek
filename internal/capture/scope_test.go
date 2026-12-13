package capture

import "testing"

func TestScope(t *testing.T) {
	var all *Scope
	if !all.Allows("https://mail.example.com/") {
		t.Fatal("nil scope must allow everything")
	}
	s := &Scope{Extra: []string{"*.staging.acme.io", "preview.acme.io:8443"}}
	cases := map[string]bool{
		"http://localhost:3000/login":       true,
		"http://127.0.0.1:8100/v1/x":        true,
		"http://[::1]:5173/":                true,
		"http://app.localhost/":             true,
		"https://myapp.test/":               true,
		"http://192.168.1.20:3000/":         true,
		"http://10.0.0.5/":                  true,
		"http://host.docker.internal:8080/": true,
		"file:///C:/site/index.html":        true,
		"https://api.staging.acme.io/v1":    true,
		"https://preview.acme.io:8443/":     true,
		"https://preview.acme.io/":          false,
		"https://mail.google.com/":          false,
		"https://github.com/":               false,
		"https://8.8.8.8/":                  false,
		"chrome://newtab/":                  false,
		"about:blank":                       false,
		"":                                  false,
		"https://localhost.evil.com/":       false,
		"https://notlocalhost/":             false,
	}
	for u, want := range cases {
		if got := s.Allows(u); got != want {
			t.Errorf("Allows(%q) = %v, want %v", u, got, want)
		}
	}
}
