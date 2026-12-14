// Package proc stops a process together with the processes it started.
// `devpeek run` uses it to restart a service: `go run` and `npm run` start
// the real server as a child, which must stop too.
package proc
