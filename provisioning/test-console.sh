set -euo pipefail
bin=$(cd "$(dirname "$0")" && pwd)
python3 - "$bin/console.py" <<'PY'
import contextlib, io, runpy, sys

display = runpy.run_path(sys.argv[1])["display"]
cases = {
    "plain text": ("ok  \trlock/usage 5.2s", "ok  \trlock/usage 5.2s"),
    "symbols": ("✓ weeks › µs 🐳", "✓ weeks › µs 🐳"),
    "colors stay and end with the line": ("\x1b[32m✓\x1b[39m weeks \x1b[1;38;5;208m12 tests", "\x1b[32m✓\x1b[39m weeks \x1b[1;38;5;208m12 tests\x1b[0m"),
    "cursor moves and clearing go": ("\x1b[2J\x1b[1;1H\x1b[?25ldone\x1b[K", "done"),
    "window title goes": ("\x1b]0;title\x07one \x1b]8;;http://x\x1b\\two", "one two"),
    "other control characters go": ("a\x07b\x00c\x9bd\x1bcreset\x1b", "abcdreset"),
}
failed = False
for name, (line, want) in cases.items():
    out = io.StringIO()
    with contextlib.redirect_stdout(out):
        display("[job]", line)
    got = out.getvalue()[len("00:00:00 [job] "):-1]
    if got != want:
        failed = True
        print(f"{name}: got {got!r}, want {want!r}")
sys.exit(failed)
PY
echo "Console checks passed"
