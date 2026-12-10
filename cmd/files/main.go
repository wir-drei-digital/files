// Command files is the CLI entry point.
package main

import (
	"os"

	"github.com/wir-drei-digital/files/internal/cli"
)

func main() { os.Exit(cli.Execute(os.Args[1:])) }
