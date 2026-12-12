package relayruntime

import (
	"slices"
	"testing"
)

func TestSplitDarwinPSArgsHandlesSpacesAndSymlinks(t *testing.T) {
	t.Parallel()

	// 1. Executable path contains spaces (e.g. .app bundle).
	appBin := `/Applications/Visual Studio Code.app/Contents/MacOS/Electron`
	pid, ppid, comm, ok := parseDarwinPSCommLine("   1234   99  " + appBin)
	if !ok || pid != 1234 || ppid != 99 || comm != appBin {
		t.Fatalf("invalid ps comm: %d %d %q", pid, ppid, comm)
	}
	args := splitDarwinPSArgs(comm, appBin, appBin, appBin+` --type=renderer --user-data-dir /tmp/dir`)
	want := []string{appBin, `--type=renderer`, `--user-data-dir`, `/tmp/dir`}
	if !slices.Equal(args, want) {
		t.Fatalf("app space split = %#v, want %#v", args, want)
	}

	// 2. Homebrew symlink where comm != argv[0] realpath containing spaces or Cellar path.
	symlinkBin := `/opt/homebrew/bin/codex`
	cellarBin := `/opt/homebrew/Cellar/codex/0.1.0/bin/codex`
	args2 := splitDarwinPSArgsWithStat(symlinkBin, symlinkBin, cellarBin, cellarBin+` app-server --listen=stdio://`, nil)
	want2 := []string{cellarBin, `app-server`, `--listen=stdio://`}
	if !slices.Equal(args2, want2) {
		t.Fatalf("symlink split = %#v, want %#v", args2, want2)
	}

	// 3. Fallback stat match when comm was truncated/differs and argv[0] has spaces.
	spaceBin := `/Applications/My Tool App/Contents/MacOS/tool`
	args3 := splitDarwinPSArgsWithStat(`tool`, "", "", spaceBin+` --flag val`, func(cand string) bool {
		return cand == spaceBin
	})
	want3 := []string{spaceBin, `--flag`, `val`}
	if !slices.Equal(args3, want3) {
		t.Fatalf("stat fallback split = %#v, want %#v", args3, want3)
	}
}

func TestParseDarwinLsofCWDBatchOutput(t *testing.T) {
	t.Parallel()

	raw := "p101\nfcwd\nn/Users/demo/My Project\np202\nfcwd\nn/opt/homebrew/Cellar\np303\nf0\nn/dev/null\n"
	got := parseDarwinLsofCWD(raw)
	if got[101] != `/Users/demo/My Project` {
		t.Fatalf("pid 101 cwd = %q", got[101])
	}
	if got[202] != `/opt/homebrew/Cellar` {
		t.Fatalf("pid 202 cwd = %q", got[202])
	}
	if _, exists := got[303]; exists {
		t.Fatalf("unexpected cwd for pid 303: %q", got[303])
	}
}
