. "$(dirname "$0")/fixture.sh"
printf '%s\n' "{\"host\":\"fixture\",\"projects\":{\"$d/src\":{}}}" > "$d/remote.json"
printf 'old\n' > golden
printf 'mine\n' > edited
git add -A
git -c user.name=Test -c user.email=test@example.org -c commit.gpgsign=false commit -qm files
cd "$d/src"
base=$(git rev-parse HEAD)
printf 'new\n' > golden
git -c user.name=Test -c user.email=test@example.org -c commit.gpgsign=false commit -qam later
printf 'secret\n' > .env
printf 'staged\n' > added
git add -f .env added
printf 'unstaged\n' >> golden
rm edited
before=$(git status --porcelain; git count-objects; git for-each-ref)
for query in "git diff --name-status $base" "git diff --cached" "git status --porcelain" "git log --format=%H" "git ls-files -m" "git show feature/report-check:golden" "git rev-parse --abbrev-ref HEAD"; do
    sh -c "$query" > "$d/here"
    rlock run -target pc -- sh -c "git status --short >/dev/null; $query" > "$d/there" 2>"$d/err" || { cat "$d/err"; exit 1; }
    diff "$d/here" "$d/there"
    test -s "$d/there"
done
test "$before" = "$(git status --porcelain; git count-objects; git for-each-ref)"
printf 'fresh\n' > input
touch -r golden input
rlock run -target pc -- sh -c "cat input; cat golden" > "$d/there" 2>"$d/err" || { cat "$d/err"; exit 1; }
cat input golden | diff - "$d/there"
test "$(cat "$d"/pc/.cache/rlock/base/*/src/api/input "$d"/pc/.cache/rlock/base/*/src/input 2>/dev/null | grep -c fresh)" = 1
echo "Remote Git checks passed"
