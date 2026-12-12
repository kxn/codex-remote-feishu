//go:build !windows

package node

import "context"

func watchParentProcessExit(context.Context, context.CancelFunc) {}
