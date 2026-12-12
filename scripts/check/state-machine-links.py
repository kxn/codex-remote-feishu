"""Check relative file links in the documentation index and state machines."""
from pathlib import Path
import re
import sys
from urllib.parse import unquote

DOCS = Path(__file__).resolve().parents[2] / "docs"
PAGES = ("README.md", "general/remote-surface-state-machine.md",
         "general/feishu-card-ui-state-machine.md")
LINK = re.compile(r"\]\((\.{1,2}/[^)#\s]+)")

missing = []
for page in PAGES:
    source = DOCS / page
    for line, content in enumerate(source.read_text(encoding="utf-8").splitlines(), 1):
        for link in LINK.findall(content):
            if not (source.parent / unquote(link)).exists():
                missing.append(f"docs/{page}:{line}: missing {link}")
if missing:
    sys.exit("\n".join(missing))
print("Documentation index and state machine file links OK")
