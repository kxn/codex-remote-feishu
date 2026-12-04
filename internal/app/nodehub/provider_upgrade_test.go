package nodehub

import (
	"context"
	"testing"
	"time"
)

func TestHarnessUpgradeDeadlineOutlastsControlRPCAndHonorsCaller(t *testing.T) {
	ctx, cancel := harnessUpgradeContext(context.Background())
	defer cancel()
	deadline, ok := ctx.Deadline()
	if !ok || time.Until(deadline) <= DefaultRPCTimeout || time.Until(deadline) > 10*time.Minute {
		t.Fatalf("upgrade deadline must allow a bounded installer window, got %v", deadline)
	}
	parent, stop := context.WithTimeout(context.Background(), time.Second)
	defer stop()
	child, cancelChild := harnessUpgradeContext(parent)
	defer cancelChild()
	parentDeadline, _ := parent.Deadline()
	childDeadline, _ := child.Deadline()
	if !childDeadline.Equal(parentDeadline) {
		t.Fatalf("caller deadline changed: parent=%v child=%v", parentDeadline, childDeadline)
	}
	stop()
	select {
	case <-child.Done():
	case <-time.After(time.Second):
		t.Fatal("upgrade did not honor caller cancellation")
	}
}
