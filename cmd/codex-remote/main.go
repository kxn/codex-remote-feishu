package main

import (
	"os"

	"github.com/kxn/codex-remote-feishu/internal/app/launcher"
)

var version = "dev"
var branch = "dev"

func main() {
	os.Exit(launcher.Main(launcher.Options{
		Argv0:   os.Args[0],
		Args:    os.Args[1:],
		Stdin:   os.Stdin,
		Stdout:  os.Stdout,
		Stderr:  os.Stderr,
		Version: version,
		Branch:  branch,
	}))
}
