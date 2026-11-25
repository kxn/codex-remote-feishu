package main

import (
	"context"
	"fmt"
	"os"

	"github.com/kxn/codex-remote-feishu/internal/app/team"
)

func main() {
	if err := team.RunCLI(context.Background(), os.Args[1:], os.Environ(), os.Stdout, os.Stderr); err != nil {
		_, _ = fmt.Fprintf(os.Stderr, "teamctl error: %v\n", err)
		os.Exit(1)
	}
}
