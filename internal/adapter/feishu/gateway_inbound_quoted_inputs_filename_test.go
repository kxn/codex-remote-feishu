package feishu

import (
	"os"
	"strings"
	"testing"
)

func TestSanitizeTempDownloadFilenamePrefixStripsWindowsIllegalCharsAndStars(t *testing.T) {
	t.Parallel()

	got := sanitizeTempDownloadFilenamePrefix(`  需求评审:问题?*"<>|.pdf  `)
	for _, forbidden := range []string{":", "?", "*", `"`, "<", ">", "|", "\\", "/", "\n", "\r", "\t"} {
		if strings.Contains(got, forbidden) {
			t.Fatalf("sanitized prefix %q still contains forbidden char %q", got, forbidden)
		}
	}
	if !strings.Contains(got, "需求评审") || !strings.HasSuffix(got, ".pdf") {
		t.Fatalf("unexpected sanitized prefix: %q", got)
	}
	f, err := os.CreateTemp(t.TempDir(), got+"-*")
	if err != nil {
		t.Fatalf("os.CreateTemp with sanitized prefix: %v", err)
	}
	_ = f.Close()
}
