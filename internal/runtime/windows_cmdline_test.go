package relayruntime

import (
	"reflect"
	"testing"
)

func TestSplitWindowsCommandLineHandlesBackslashesAndQuotes(t *testing.T) {
	cmd := `"C:\Program Files\Codex Remote\codex-remote.exe" --msg "hello \"world\" \\" --tail \"literal\\"`
	got := splitWindowsCommandLine(cmd)
	want := []string{
		`C:\Program Files\Codex Remote\codex-remote.exe`,
		`--msg`,
		`hello "world" \`,
		`--tail`,
		`"literal\`,
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("splitWindowsCommandLine = %#v, want %#v", got, want)
	}
}
