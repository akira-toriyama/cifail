// Command cifail: `cifail --help` is the contract. All logic lives in internal/.
package main

import (
	"os"

	"github.com/akira-toriyama/cifail/internal/cli"
)

func main() {
	os.Exit(cli.Execute())
}
