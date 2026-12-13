// Command devpeek is a local flight recorder for browser traffic,
// searchable by you and your AI agent.
package main

import (
	"os"

	"github.com/dineshanjana/devpeek/internal/cli"
)

func main() {
	os.Exit(cli.Execute())
}
