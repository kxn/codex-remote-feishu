package main

import (
	"context"
	"fmt"
	"os"

	"github.com/kxn/codex-remote-feishu/internal/app/team"
)

func main() {
	if err := team.RunCLIWithIO(context.Background(), os.Args[1:], os.Environ(), os.Stdin, os.Stdout, os.Stderr); err != nil {
		_, _ = fmt.Fprintf(os.Stderr, "teamctl error: %v\n", err)
		os.Exit(1)
	}
}
