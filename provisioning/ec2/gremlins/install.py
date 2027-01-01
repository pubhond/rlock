import json
import os
import shutil
import subprocess
import tempfile
from pathlib import Path

here = Path(__file__).resolve().parent
module = "github.com/go-gremlins/gremlins"
version = "v0.10.2"


def modify(text, old, new):
    if text.count(old) != 1:
        raise ValueError("unexpected Gremlins source")
    return text.replace(old, new)


def instrument(text):
    text = modify(
        text,
        "if ok && s.schemataOn() {",
        """journal := openRlockJournal()
    if journal != nil || (ok && s.schemataOn()) {""",
    )
    text = modify(
        text,
        "newExecutor = s.schemaExecutors(ctx, all)",
        """journal.restore(all)
        if ok && s.schemataOn() {
            newExecutor = s.schemaExecutors(ctx, all)
        }""",
    )
    text = modify(
        text,
        "outCh := make(chan mutator.Mutator)",
        """outCh := make(chan mutator.Mutator)
    judged := make(chan struct{},pool.ActiveWorkers())""",
    )
    text = modify(
        text,
        "defer wg.Done()\n\t\tfor {\n\t\t\tmut, more := queue.pop()",
        """defer wg.Done()
        if journal != nil {
            journal.run(queue,pool.ActiveWorkers(),func(mut mutator.Mutator) bool {
                if ctx.Err()!=nil {return false}
                if journal.restored[mut.ID()] {
                    outCh <- mut
                } else {
                    wg.Add(1)
                    pool.AppendExecutor(newExecutor(mut,outCh,wg))
                }
                return true
            },judged)
            return
        }
        for {
            mut, more := queue.pop()""",
    )
    text = modify(
        text,
        "mu.retryAlone(ctx, timedOut, newExecutor)",
        """mu.retryAlone(ctx, timedOut, newExecutor,journal)
    if journal!=nil {journal.closeChunk()}""",
    )
    text = modify(
        text,
        "timedOut []mutator.Mutator, newExecutor newExecutorFunc)",
        "timedOut []mutator.Mutator, newExecutor newExecutorFunc,journal *rlockJournal)",
    )
    text = modify(
        text,
        "m.SetRetried(true)",
        "m.SetRetried(true)\n                journal.record(m)",
    )
    return modify(
        text,
        "for m := range outCh {\n\t\tif retry",
        """for m := range outCh {
        if journal != nil {
            journal.record(m)
            judged <- struct{}{}
        }
        if retry""",
    )


def install():
    dest = Path.home() / "queue/tools"
    dest.mkdir(parents=True, exist_ok=True)
    with tempfile.TemporaryDirectory(dir=dest) as tmp:
        stage = Path(tmp)
        mod = json.loads(
            subprocess.check_output(
                ["go", "mod", "download", "-json", module + "@" + version], cwd=stage
            )
        )
        if mod["Sum"] != "h1:zAtHINJYvytW6iewgDJH4lCVSMZQr5zY2j9lkPqphwY=":
            raise ValueError("unexpected Gremlins release")
        src = stage / "source"
        shutil.copytree(mod["Dir"], src)
        engine = src / "internal/engine/engine.go"
        engine.parent.chmod(0o700)
        engine.chmod(0o600)
        engine.write_text(instrument(engine.read_text()))
        engine.with_name("rlock.go").write_bytes((here / "journal.go.in").read_bytes())
        subprocess.run(
            ["go", "install", "./cmd/gremlins"],
            cwd=src,
            env=dict(os.environ, GOBIN=str(stage), GOMAXPROCS="2"),
            check=True,
        )
        (stage / "watch.py").write_bytes((here / "watch.py").read_bytes())
        (stage / "watch.py").replace(dest / "watch.py")
        (stage / "gremlins").replace(dest / "checkpoint-gremlins")
        (stage / "gremlins").write_bytes((here / "runner.py").read_bytes())
        (stage / "gremlins").chmod(0o700)
        (stage / "gremlins").replace(dest / "gremlins")


if __name__ == "__main__":
    install()
