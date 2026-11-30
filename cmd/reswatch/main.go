// Command reswatch is the res-watch server, setup wizard and login tool.
package main

import (
	"os"

	"github.com/AbrarDW/res-watch/internal/cli"
)

func main() {
	os.Exit(cli.Main(os.Args[1:], cli.StdIO()))
}
