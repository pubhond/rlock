# Linux paths, Python folders and checkpoints with "ml_sync": true, and none of it without.
here="$(cd "$(dirname "$0")" && pwd)"
command -v rsync >/dev/null || PATH="$here/mlsync:$PATH"
export TMPDIR=/var/tmp
. "$here/fixture.sh"
mkdir -p "$d/scratch" .venv/bin src/pkg.egg-info src/__pycache__
echo 'print("hi")' > train.py
echo local > .venv/bin/python
echo local > src/pkg.egg-info/PKG-INFO
echo local > src/__pycache__/m.pyc
echo token > .pypirc
echo mine > edited
head -c 1000 /dev/zero > model.pt
git add -A
git -c user.name=Test -c user.email=test@example.org -c commit.gpgsign=false commit -qm files
cat > "$d/scratch/run.sh" <<SH
cd $d/src
find . -type f | sort
echo "at $d/src/train.py, data /workspace/train.py"
mkdir -p env .venv/lib checkpoints
touch env/pyvenv.cfg env/module.py .venv/lib/module.py
echo "from \$(pwd)/train.py" > notes
{ printf 'model\\0'; pwd; head -c 20000000 /dev/zero; } > checkpoints/last.pt
echo theirs > edited
echo changed > "\$FIXTURE/src/edited"
echo weights > model.pt
echo log > $d/scratch/run.log
SH
config() {
    printf '%s\n' "{\"host\":\"fixture\",$1\"projects\":{\"$d/src\":{}}}" > "$d/remote.json"
}
config '"ml_sync":true,'
rlock run -target pc -- sh "$d/scratch/run.sh" > "$d/out" 2> "$d/err" || { cat "$d/err"; exit 1; }
cat "$d/err"
if grep -E '\.venv|egg-info|__pycache__|pypirc' "$d/out"; then exit 1; fi
grep -qx './train.py' "$d/out"
grep -qx "at $d/src/train.py, data /workspace/train.py" "$d/out"
test "$(cat notes)" = "from $d/src/train.py"
test "$(cat model.pt)" = weights
test "$(cat "$d/scratch/run.log")" = log
test "$(wc -c < checkpoints/last.pt | tr -d ' ')" -gt 20000000
head -c 300 checkpoints/last.pt | tr '\0' '\n' | grep -q "$d/pc/.cache/rlock/jobs/.*/src"
test ! -e env
test ! -e .venv/lib
test "$(cat edited)" = changed
test "$(cat .rlock-artifacts/*/returned/src/edited)" = theirs
test -z "$(find .rlock-artifacts -name 'incoming-*')"
test -z "$(ls "$d/pc/.cache/rlock/jobs")"
if rlock run -target pc -- "$d/src/.venv/bin/python" train.py 2> "$d/err"; then exit 1; fi
grep -q 'belongs to a Python environment' "$d/err"
config ''
rlock run -target pc -- find . -type f > "$d/out" 2> "$d/err" || { cat "$d/err"; exit 1; }
for name in .venv/bin/python src/pkg.egg-info/PKG-INFO src/__pycache__/m.pyc .pypirc; do
    grep -qx "./$name" "$d/out"
done
echo "ML sync checks passed"
