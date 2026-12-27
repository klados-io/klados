package main

import (
	"os"

	"github.com/klados-io/klados/internal/cli"
)

func run(args []string) error {
	cmd := cli.NewRootCmd()
	if args != nil {
		cmd.SetArgs(args)
	}
	return cmd.Execute()
}

func main() {
	if err := run(nil); err != nil {
		os.Exit(1)
	}
}
