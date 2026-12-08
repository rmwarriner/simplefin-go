// Command simplefin-go is a SimpleFIN Bridge client.
package main

import (
	"os"

	"github.com/rmwarriner/simplefin-go/internal/cli"
)

func main() { os.Exit(cli.Execute()) }
