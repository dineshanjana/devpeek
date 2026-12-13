//go:build windows

package browser

import (
	"os"
	"path/filepath"
)

func candidates() []string {
	pf := os.Getenv("ProgramFiles")
	pf86 := os.Getenv("ProgramFiles(x86)")
	local := os.Getenv("LocalAppData")
	var out []string
	add := func(base string, rel ...string) {
		if base != "" {
			out = append(out, filepath.Join(append([]string{base}, rel...)...))
		}
	}
	for _, base := range []string{pf, pf86, local} {
		add(base, "Google", "Chrome", "Application", "chrome.exe")
	}
	for _, base := range []string{pf86, pf, local} {
		add(base, "Microsoft", "Edge", "Application", "msedge.exe")
	}
	for _, base := range []string{pf, pf86, local} {
		add(base, "BraveSoftware", "Brave-Browser", "Application", "brave.exe")
	}
	add(local, "Chromium", "Application", "chrome.exe")
	return out
}
