package control

import (
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"
)

func TestFileReferenceInputKeepsNamesLocal(t *testing.T) {
	path := filepath.Join(t.TempDir(), "a.txt")
	in := FileReferenceInput([]ActionFileAttachment{
		{FileName: "nested/path/a.txt", LocalPath: path},
		{FileName: "folder\\b\n.txt", LocalPath: filepath.Join(t.TempDir(), "b-.txt")},
	})
	if len(in.LocalFileNames) != 2 || in.LocalFileNames[0] != "a.txt" || in.LocalFileNames[1] != "b-.txt" {
		t.Fatalf("unsafe display names %q", in.LocalFileNames)
	}
	b, err := json.Marshal(in)
	if err != nil {
		t.Fatal(err)
	}
	var fields map[string]string
	if err := json.Unmarshal(b, &fields); err != nil {
		t.Fatal(err)
	}
	if len(fields) != 2 || fields["type"] != "text" || !strings.Contains(fields["text"], path) {
		t.Fatalf("unexpected wire input %s", b)
	}
}
