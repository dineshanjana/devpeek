// Package version holds the build version (set with -ldflags at release).
package version

// Version is overridden at build time:
// go build -ldflags "-X github.com/dineshanjana/devpeek/internal/version.Version=1.0.0"
var Version = "1.0.0"
