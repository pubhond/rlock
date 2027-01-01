package ec2

import (
	"context"
	"os/exec"
	"slices"
	"strings"
)

type Progress struct {
	Testing   bool    `json:"testing"`
	Completed int     `json:"completed"`
	Total     int     `json:"total"`
	Killed    int     `json:"killed"`
	Lived     int     `json:"lived"`
	Timeouts  int     `json:"timeouts"`
	Errors    int     `json:"errors"`
	Updated   float64 `json:"updated"`
}

type JobStatus struct {
	Worker   string    `json:"worker,omitempty"`
	Saved    int       `json:"saved,omitempty"`
	Chunks   int       `json:"chunks,omitempty"`
	Phase    string    `json:"phase,omitempty"`
	Progress *Progress `json:"progress,omitempty"`
	Ended    float64   `json:"ended,omitempty"`
	Batch    string    `json:"batch"`
	Part     string    `json:"part"`
	Project  string    `json:"project"`
	Worktree string    `json:"worktree,omitempty"`
	Name     string    `json:"name,omitempty"`
	Command  string    `json:"command"`
	Resource string    `json:"resource"`
	Cwd      string    `json:"cwd"`
	Queued   float64   `json:"queued"`
	Started  float64   `json:"started"`
	Seconds  float64   `json:"seconds"`
	Code     *int      `json:"code"`
	Cores    int       `json:"cores"`
	Memory   int       `json:"memory_mb"`
}

func (c connection) readStatus(ctx context.Context) ([]byte, error) {
	cmd := exec.CommandContext(ctx, "ssh", slices.Concat(c.options, []string{c.host, "python3", "-"})...)
	cmd.Stdin = strings.NewReader(statusScript)
	return cmd.Output()
}

const statusScript = `
import json, re, shlex, subprocess, time
from pathlib import Path
status=json.loads(subprocess.check_output(["/usr/local/bin/rlock-worker","status"]))
status["observed"]=time.time()
queue=Path.home()/"queue"
runtime=queue/"spot-runtime.json"
if runtime.exists():
    status["spot_periods"]=json.loads(runtime.read_text())
    status["boot"]=Path("/proc/sys/kernel/random/boot_id").read_text().strip()
history=queue/"interruptions.json"
if history.exists():
    status["interruptions"]=json.loads(history.read_text())[-30:]
unit=Path("/etc/systemd/system/rlock.service")
if unit.exists():
    idle=re.search(r"^ExecStart=/usr/local/bin/rlock-worker serve \d+ (\d+)$",unit.read_text(),re.M)
    if idle:
        status["idle_seconds"]=int(idle[1])
        activity=Path.home()/"queue/activity"
        if not status["running"] and not status["queued"] and activity.exists():
            status["stop_at"]=activity.stat().st_mtime+int(idle[1])

def progress(path, started):
    try:
        stat=path.stat()
        if stat.st_mtime < started:
            return None
        with path.open("rb") as log:
            log.seek(max(0,stat.st_size-4096))
            tail=log.read(4096).decode(errors="replace")
    except OSError:
        return None
    lines=tail.splitlines()
    while lines and lines[-1].startswith("[rlock] saved "):
        lines.pop()
    if lines:
        line=lines[-1]
        match=re.match(r"^(\d{1,9})/(\d{1,9}) · [^·]+ · killed (\d{1,9}) · lived (\d{1,9}) · timed out (\d{1,9}) · errored (\d{1,9})",line)
        if match:
            completed,total,killed,lived,timeouts,errors=map(int,match.groups())
            elapsed=re.search(r" · (?:(\d+)h)?(\d+)m(\d+)s · ",line)
            if elapsed:
                hours,minutes,seconds=map(int,elapsed.groups("0"))
                if hours*3600+minutes*60+seconds>stat.st_mtime-started+2:
                    return None
            return dict(completed=completed,total=total,killed=killed,lived=lived,
                        testing=" · slowest " in line,
                        timeouts=timeouts,errors=errors,updated=stat.st_mtime)

phases={}
for proc in Path("/proc").glob("[0-9]*"):
    try:
        if (proc/"comm").read_text().strip() not in ("gremlins","checkpoint-grem"):
            continue
        log=(proc/"fd/1").readlink()
        cwd=(proc/"cwd").readlink()
        slot=next((p for p in cwd.parents if p.parent==Path("/run/rlock-work")),None)
        mapping=slot and any((slot/"tmp").glob("gremlins-*/testmap-*"))
        phases[log]="mapping" if mapping else "preparing"
    except (OSError,UnicodeError):
        continue

jobs=[]
for batch in sorted((Path.home()/"queue/jobs").iterdir()):
    try:
        job=json.loads((batch/"job.json").read_text())
        if job["queued"]<time.time()-2592000 and (batch/"results/done.json").exists():
            continue
        for part in job["parts"]:
            output=batch/"results"/part
            marker=output/"started"
            started=marker.stat().st_mtime if marker.exists() else 0
            result=output/"result.json"
            done=json.loads(result.read_text()) if result.exists() else {}
            if not done and started and started < status["observed"]-status.get("uptime",status["observed"])-30:
                started=0
            log=output/"run.log"
            current=progress(log,started) if not done and started else None
            phase=phases.get(log,"") if not done else ""
            if phase=="mapping":
                current=None
            elif current and (current["completed"] or current["testing"]):
                phase="testing"
            saved=chunks=0
            if started:
                for record in (queue/"checkpoints"/batch.name/part/"verdicts").glob("*/*.json"):
                    if record.name.startswith("chunk-"):
                        chunks+=1
                    elif len(record.stem)==64:
                        saved+=1
            jobs.append(dict(saved=saved,chunks=chunks,batch=batch.name,part=part,project=job["project"],worktree=job.get("worktree",""),name=job.get("name",""),
                command=shlex.join(job["args"]),resource=job.get("resource") or "heavy",
                cwd=job["cwd"],queued=job["queued"],started=started,
                seconds=done.get("seconds",0),code=done.get("code"),
                ended=result.stat().st_mtime if done else 0,
                progress=current,phase=phase,
                cores=job.get("cores") or 2,memory_mb=job.get("memory_mb") or 3072))
    except FileNotFoundError:
        continue
status["jobs"]=sorted(jobs,key=lambda j:j["queued"])
print(json.dumps(status))
`
