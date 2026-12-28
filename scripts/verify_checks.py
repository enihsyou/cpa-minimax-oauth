"""Reuse or wait for existing CI check runs on the target commit before releasing."""
import json
import os
import subprocess
import sys
import time

REQUIRED_CHECKS = ("build",)
FAIL_CONCLUSIONS = frozenset({"failure", "timed_out", "action_required"})
POLL_INTERVAL_SECONDS = 15
DISCOVERY_WAIT_SECONDS = 10
TIMEOUT_SECONDS = 15 * 60


def fetch_states(repo: str, sha: str) -> dict[str, str]:
    raw = subprocess.check_output(
        [
            "gh",
            "api",
            "--paginate",
            "--slurp",
            f"repos/{repo}/commits/{sha}/check-runs?per_page=100",
        ],
        text=True,
    )
    runs = [
        run
        for page in json.loads(raw)
        for run in page.get("check_runs", [])
        if (run.get("app") or {}).get("slug") == "github-actions"
    ]
    states: dict[str, str] = {}
    for name in REQUIRED_CHECKS:
        matched = [r for r in runs if r.get("name") == name]
        if any(
            r.get("status") == "completed" and r.get("conclusion") == "success"
            for r in matched
        ):
            states[name] = "passed"
        elif any(r.get("status") != "completed" for r in matched):
            states[name] = "running"
        elif any(r.get("conclusion") in FAIL_CONCLUSIONS for r in matched):
            states[name] = "failed"
        else:
            states[name] = "missing"
    return states


def main() -> None:
    repo = os.environ["GITHUB_REPOSITORY"]
    sha = os.environ["GITHUB_SHA"]
    deadline = time.monotonic() + TIMEOUT_SECONDS
    waited_for_discovery = False

    while True:
        states = fetch_states(repo, sha)
        summary = ", ".join(f"{name}={state}" for name, state in states.items())
        print(f"Check status for {sha[:7]}: {summary}", flush=True)

        if all(state == "passed" for state in states.values()):
            run_checks = "false"
            break
        if any(state == "failed" for state in states.values()):
            print("::error::Existing CI checks failed for this commit.", flush=True)
            sys.exit(1)
        if any(state == "running" for state in states.values()):
            if time.monotonic() >= deadline:
                print("::error::Timed out waiting for existing CI checks.", flush=True)
                sys.exit(1)
            time.sleep(POLL_INTERVAL_SECONDS)
            continue
        if not waited_for_discovery:
            waited_for_discovery = True
            time.sleep(DISCOVERY_WAIT_SECONDS)
            continue
        run_checks = "true"
        break

    with open(os.environ["GITHUB_OUTPUT"], "a", encoding="utf-8") as fh:
        fh.write(f"run_checks={run_checks}\n")


if __name__ == "__main__":
    main()
