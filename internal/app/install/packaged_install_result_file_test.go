package install

import (
	"strings"
	"testing"
	"unicode/utf16"
)

func TestEncodeWindowsINIFileContentUsesUTF16LEBOMAndCRLF(t *testing.T) {
	t.Parallel()

	raw := "[result]\nlogPath=C:\\ProgramData\\demo\\张三\\logs\\relayd.log\nerror=失败：路径无效\n"
	encoded := encodeWindowsINIFileContent(raw)
	if len(encoded) < 2 || encoded[0] != 0xFF || encoded[1] != 0xFE {
		t.Fatalf("missing UTF-16LE BOM: %v", encoded[:min(len(encoded), 4)])
	}
	decoded := string(utf16.Decode(utf16BytesLE(encoded[2:])))
	if !strings.Contains(decoded, "\r\n") {
		t.Fatalf("expected CRLF line endings in decoded INI: %q", decoded)
	}
	if !strings.Contains(decoded, `logPath=C:\ProgramData\demo\张三\logs\relayd.log`) {
		t.Fatalf("Chinese logPath corrupted in decoded INI: %q", decoded)
	}
	if !strings.Contains(decoded, "error=失败：路径无效") {
		t.Fatalf("Chinese error corrupted in decoded INI: %q", decoded)
	}
}
