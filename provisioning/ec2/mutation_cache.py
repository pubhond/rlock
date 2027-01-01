#!/usr/bin/env python3
import hashlib
import json
import os
import subprocess
import sys
import tempfile
from pathlib import Path


def digest(data):
    return hashlib.sha256(data).hexdigest()


def cache_root(repo):
    common = subprocess.check_output(
        ["git", "rev-parse", "--path-format=absolute", "--git-common-dir"],
        cwd=repo,
        text=True,
    ).strip()
    return Path.home() / ".cache/rlock/mutations" / digest(common.encode())


def save(path, value):
    path.parent.mkdir(parents=True, exist_ok=True, mode=0o700)
    with tempfile.NamedTemporaryFile(dir=path.parent, delete=False) as stream:
        tmp = Path(stream.name)
        try:
            stream.write(json.dumps(value, separators=(",", ":")).encode())
            stream.flush()
            os.fsync(stream.fileno())
            tmp.replace(path)
        finally:
            tmp.unlink(missing_ok=True)


def environment_key(hashes):
    return digest(json.dumps(hashes, sort_keys=True, separators=(",", ":")).encode())


def web_settings(web):
    files = [
        "package-lock.json",
        "vite.config.ts",
        "vitest.stryker.config.ts",
        "vitest-setup-client.ts",
        "stryker.config.json",
    ]
    return {f: digest((web / f).read_bytes()) for f in files if (web / f).is_file()}


def import_web(root, web, report):
    web = web.resolve()
    settings = web_settings(web)
    if not {"package-lock.json", "stryker.config.json"} <= settings.keys():
        raise ValueError("missing web lockfile or Stryker configuration")
    for group in ("files", "testFiles"):
        for name, entry in report[group].items():
            path = (web / name).resolve()
            if Path(name).is_absolute() or web not in path.parents:
                raise ValueError("invalid report path")
            if path.read_bytes() != entry["source"].encode():
                raise ValueError(f"source changed: {name}")
    return publish(root, report, settings)


def stryker_seeds(report):
    framework = report["framework"]
    options = report["config"]
    if (
        framework["name"] != "StrykerJS"
        or framework["version"] != "10.3.0"
        or options["testRunner"] != "vitest"
        or options["coverageAnalysis"] != "perTest"
        or options.get("incremental")
    ):
        raise ValueError("unsupported Stryker run")
    tests = {}
    for path, entry in report["testFiles"].items():
        for test in entry["tests"]:
            key = test["id"]
            if key in tests:
                raise ValueError("duplicate test ID")
            tests[key] = (path, test)
    for path, entry in report["files"].items():
        used = {}
        mutants = []
        for mutant in entry["mutants"]:
            if mutant["status"] != "Killed" or not mutant.get("killedBy"):
                continue
            if options.get("testFiles") and mutant.get("static") is not False:
                continue
            killers = []
            for key in mutant["killedBy"]:
                test_path, test = tests[key]
                if not test.get("location") or not test_path:
                    continue
                test_id = digest(
                    json.dumps(
                        [test_path, test["name"], test["location"]], sort_keys=True
                    ).encode()
                )
                used.setdefault(test_path, {})[test_id] = dict(test, id=test_id)
                killers.append(test_id)
            if killers:
                clean = {
                    k: mutant[k]
                    for k in (
                        "location",
                        "mutatorName",
                        "replacement",
                        "status",
                        "static",
                    )
                    if k in mutant
                }
                mutants.append(
                    dict(
                        clean,
                        id=digest(path.encode()) + "-" + mutant["id"],
                        killedBy=killers,
                        coveredBy=killers,
                    )
                )
        if mutants:
            yield (
                path,
                {
                    "schemaVersion": report["schemaVersion"],
                    "framework": {"name": "StrykerJS", "version": framework["version"]},
                    "files": {path: dict(entry, mutants=mutants)},
                    "testFiles": {
                        name: {
                            "tests": list(group.values()),
                            "source": report["testFiles"][name]["source"],
                        }
                        for name, group in used.items()
                    },
                },
            )


def publish(root, report, hashes):
    target = root / "stryker" / environment_key(hashes)
    total = 0
    for name, seed in stryker_seeds(report):
        save(target / (digest(name.encode()) + ".json"), seed)
        total += len(seed["files"][name]["mutants"])
    return total


def archive(root, report, module, batch, part, revision):
    if report["go_module"] != module or not report["verdict"]["pass"]:
        raise ValueError("unexpected module or failed Gremlins report")
    if not batch.isalnum() or not part.replace("-", "").replace("_", "").isalnum():
        raise ValueError("invalid report name")
    path = root / "gremlins/ec2" / batch / (part + ".json")
    save(path, report)
    save(
        path.with_suffix(".source.json"),
        {"revision": revision, "platform": "linux/amd64"},
    )


def main(args):
    repo = Path(
        subprocess.check_output(
            ["git", "rev-parse", "--show-toplevel"], text=True
        ).strip()
    )
    root = cache_root(repo)
    mode, *opts = args or ["status"]
    module = repo / "api" if (repo / "api/go.mod").exists() else repo
    if mode == "status":
        print(root)
        for kind in ["stryker", "gremlins/ec2"]:
            paths = (root / kind).rglob("*.json")
            print(kind, sum(not p.name.endswith(".source.json") for p in paths))
        return
    if mode == "import-web" and len(opts) == 1:
        report = json.loads(Path(opts[0]).read_text())
        count = import_web(root, repo / "web", report)
        print(f"Imported {count} Stryker kills")
        return
    if mode == "import-go" and len(opts) == 4:
        file, batch, part, revision = opts
        report = json.loads(Path(file).read_text())
        name = (module / "go.mod").read_text().splitlines()[0].split()[1]
        archive(root, report, name, batch, part, revision)
        return
    if mode == "go":
        version = subprocess.check_output(["gremlins", "--version"], text=True).strip()
        native = root / "gremlins/local" / digest(version.encode())
        native.mkdir(mode=0o700, parents=True, exist_ok=True)
        command = [
            "gremlins",
            "unleash",
            "--cache-dir",
            str(native / "verdicts"),
            "--test-map-dir",
            str(native / "maps"),
            *opts,
        ]
        os.chdir(module)
    elif mode == "web":
        os.chdir(repo / "web")
        command = ["node", "scripts/mutate-changed.ts", *opts]
    else:
        raise SystemExit(
            "usage: rlock-mutations status | web [base] [--plan] [--force] | go [unleash options]"
            " | import-web REPORT | import-go REPORT BATCH PART REVISION"
        )
    os.execvp(
        "rlock", ["rlock", "run", "-target", "here", "-wait", "90m", "--", *command]
    )


if __name__ == "__main__":
    os.umask(0o077)
    main(sys.argv[1:])
