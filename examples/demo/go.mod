module github.com/dineshanjana/devpeek/examples/demo

go 1.26

require (
	github.com/coder/websocket v1.8.16
	github.com/dineshanjana/devpeek/middleware v0.0.0
)

// The demo uses the middleware from this repository.
replace github.com/dineshanjana/devpeek/middleware => ../../middleware
