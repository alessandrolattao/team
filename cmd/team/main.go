// Command team is the team plugin's CLI: every step of the team's flow, from the comments the sessions write to
// each other to the daemon and its scheduler that start them.
package main

import (
	"os"

	"github.com/alessandrolattao/team/internal/cli"
)

// version is set when the binary is built: -ldflags "-X main.version=<v>". A build from source is dev.
var version = "dev"

func main() {
	cli.Version = version
	os.Exit(cli.Execute())
}
