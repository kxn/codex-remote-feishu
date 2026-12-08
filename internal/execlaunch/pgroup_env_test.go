package execlaunch

import (
	"slices"
	"testing"
)

func TestStripHeadlessProcessTreeEnv(t *testing.T) {
	if got := StripHeadlessProcessTreeEnv(nil); got != nil {
		t.Fatalf("StripHeadlessProcessTreeEnv(nil) = %#v, want nil", got)
	}

	onlyMarker := StripHeadlessProcessTreeEnv([]string{"CODEX_REMOTE_PROC_TREE=123-456-1"})
	if onlyMarker == nil {
		t.Fatal("StripHeadlessProcessTreeEnv(only marker) returned nil, want non-nil empty slice")
	}
	if len(onlyMarker) != 0 {
		t.Fatalf("StripHeadlessProcessTreeEnv(only marker) = %#v, want empty slice", onlyMarker)
	}

	input := []string{
		"PATH=/usr/bin",
		"CODEX_REMOTE_PROC_TREE=123-456-1",
		"codex_remote_proc_tree=999-888-2",
		" CODEX_REMOTE_PROC_TREE =spaced",
		"HOME=/tmp/home",
	}
	got := StripHeadlessProcessTreeEnv(input)
	want := []string{"PATH=/usr/bin", "HOME=/tmp/home"}
	if !slices.Equal(got, want) {
		t.Fatalf("StripHeadlessProcessTreeEnv() = %#v, want %#v", got, want)
	}
}
