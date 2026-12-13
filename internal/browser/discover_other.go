//go:build !windows && !darwin

package browser

func candidates() []string {
	// Names are looked up on PATH.
	return []string{
		"google-chrome", "google-chrome-stable", "chromium", "chromium-browser",
		"microsoft-edge", "microsoft-edge-stable", "brave-browser",
	}
}
