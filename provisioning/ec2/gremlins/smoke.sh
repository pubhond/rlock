set -eu
dir=$(mktemp -d ~/queue/tools/verify.XXXXXXXX)
trap 'cd / && rm -rf -- "$dir"' EXIT
mkdir -p "$dir/tools" "$dir/jobs/sample/input" "$dir/project"
cp ~/queue/tools/gremlins "$dir/tools/"
ln -s ~/queue/tools/checkpoint-gremlins "$dir/tools/checkpoint-gremlins"
export RLOCK_INPUT="$dir/jobs/sample/input" RLOCK_PART=part RLOCK_GREMLINS_CHUNK=1s GOMAXPROCS=2
echo '{"snapshot":"test","parts":["part","reference"],"cwd":"."}' >"$dir/jobs/sample/job.json"
cd "$dir/project"
printf 'module example.org/check\n\ngo 1.27\n' > go.mod
cat > demo.go <<'GO'
package check

func Calc(x int) int {
 if x > 2 && x < 7 {return x*2 + 6}
 if x < -2 {return x - 2}
 return x + 4
}
GO
cat > demo_test.go <<'GO'
package check
import ("testing";"time")
func TestCalc(t *testing.T) {
 time.Sleep(350*time.Millisecond)
 if Calc(3)!=12 || Calc(-3)!=-5 || Calc(0)!=4 {t.Fatal("unexpected")}
}
GO
cat > "$dir/prove.py" <<'PY'
import json
import os
import signal
import subprocess
import sys
import time
from pathlib import Path

root = Path.cwd().parent
args = [
    str(root / "tools/gremlins"),
    "unleash",
    "--silent",
    "--test-selection",
    "--schemata",
    "--workers",
    "2",
    ".",
    "-o",
    str(root / "report.json"),
]
if "legacy" in sys.argv:
    args[args.index("--schemata")] = "--schemata=false"


def entries():
    return [
        f
        for f in (root / "checkpoints").rglob("*.json")
        if not f.name.startswith("chunk")
    ]


proc = subprocess.Popen(args, start_new_session=True)
for i in range(800):
    if len(entries()) >= 2 or proc.poll() is not None:
        break
    time.sleep(0.1)
if proc.poll() is None:
    os.killpg(proc.pid, signal.SIGTERM)
print("interrupted", proc.wait(), len(entries()), flush=True)
assert proc.returncode != 0 and len(entries()) >= 2
before = {f: f.stat().st_mtime_ns for f in entries()}
subprocess.run(args, check=True, timeout=120)
d = json.loads((root / "report.json").read_text())
after = {f: f.stat().st_mtime_ns for f in entries()}
print(
    d["test_map"],
    d["verdict"],
    len(before),
    len(after),
    len(list(root.rglob("chunk-*.json"))),
)
assert before.items() <= after.items() and len(after) > len(before)
assert d["test_map"]["reused"] > 0 and d["verdict"]["tested"] == len(after)


def verdicts(report):
    return sorted(
        (m["id"], m["status"]) for f in report["files"] for m in f["mutations"]
    )


assert len(list(root.rglob("chunk-*.json"))) >= 2
subprocess.run(
    args, check=True, timeout=120, env=dict(os.environ, RLOCK_PART="reference")
)
assert verdicts(d) == verdicts(json.loads((root / "report.json").read_text()))
PY
python3 -u "$dir/prove.py" "$@"
