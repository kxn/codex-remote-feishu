"""Compare Go entry points and tests across the three supported desktop OSes."""
import argparse
import json
import os
from pathlib import Path
import subprocess
import sys

ROOT = Path(__file__).resolve().parents[2]
BASELINE = Path(__file__).with_name("go-test-only.txt")
PLATFORMS = ("linux", "darwin", "windows")


def compiled_sources(env):
    data = subprocess.check_output(
        ["go", "list", "-f", "{{.Dir}}\t{{join .GoFiles \" \"}}", "./..."],
        cwd=ROOT, env=env, text=True,
    )
    files = set()
    for line in data.splitlines():
        directory, names = line.split("\t", 1)
        files.update(str(Path(directory).relative_to(ROOT) / name) for name in names.split())
    return files


def scan(env, tests):
    command = ["deadcode", "-json"]
    if tests:
        command.append("-test")
    data = subprocess.check_output(
        [*command, "./..."], cwd=ROOT,
        env=env,
    )
    symbols = set()
    for package in json.loads(data) or []:
        for func in package["Funcs"]:
            path, name = func["Position"]["File"], func["Name"]
            if func["Generated"] or path.endswith("_test.go"):
                continue
            # The sealed Payload interface requires these marker methods.
            if path == "internal/core/eventcontract/payload.go" and name.endswith(".isPayload"):
                continue
            symbols.add((path, name))
    return symbols


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--write-baseline", action="store_true",
                        help="record reviewed test-only functions, never unreferenced code")
    args = parser.parse_args()
    candidates = set()
    platforms = []
    for platform in PLATFORMS:
        env = dict(os.environ, GOOS=platform, GOARCH="amd64", CGO_ENABLED="0")
        prod, tested = scan(env, False), scan(env, True)
        print(f"{platform}/amd64: {len(prod)} unreachable, {len(tested)} including tests")
        sources = compiled_sources(env)
        if not sources or any(path not in sources for path, _ in prod):
            sys.exit(f"{platform}: inconsistent go list and deadcode paths")
        candidates.update(prod)
        platforms.append((sources, prod, tested))
    # Absence of a file from a build is not evidence of a live caller.
    # A real caller on any platform where the file exists is sufficient.
    for sources, prod, tested in platforms:
        candidates = {k for k in candidates if k[0] not in sources or k in prod}
    unused = candidates.copy()
    for sources, _, tested in platforms:
        unused = {k for k in unused if k[0] not in sources or k in tested}
    test_only = {
        f"{path} {name}" for path, name in candidates - unused
        if not path.startswith(("testkit/", "internal/testutil/"))
    }
    for path, name in sorted(unused):
        print(f"unreachable even with tests: {path} {name}", file=sys.stderr)
    if args.write_baseline and not unused:
        BASELINE.write_text("".join(f"{key}\n" for key in sorted(test_only)), encoding="utf-8")
    baseline = set(BASELINE.read_text(encoding="utf-8").splitlines()) if BASELINE.exists() else set()
    for key in sorted(test_only - baseline):
        print(f"new test-only symbol: {key}", file=sys.stderr)
    for key in sorted(baseline - test_only):
        print(f"remove obsolete baseline entry: {key}", file=sys.stderr)
    print(f"all applicable builds: {len(candidates)} unreachable, {len(unused)} including tests, "
          f"{len(test_only)} test-only outside test support packages")
    return int(bool(unused or test_only != baseline))


if __name__ == "__main__":
    sys.exit(main())
