"""Preserve Copilot fixes when Renovate won't rebase an edited branch."""

import json
import os
import subprocess

RENOVATE = "renovate[bot]"
ACTIONS_APP_ID = 15368  # Source required for ci-ok by main's branch protection.
COPILOT_TRAILER = "Co-authored-by: copilot-swe-agent[bot] <198982749+Copilot@users.noreply.github.com>"


def eligible(pr, head):
    return (
        pr["state"] == "open"
        and not pr["draft"]
        and pr["base"]["ref"] == "main"
        and pr["head"]["repo"] is not None
        and pr["head"]["repo"]["id"] == pr["base"]["repo"]["id"]
        and pr["head"]["ref"].startswith("renovate/")
        and pr["head"]["sha"] == head
        and pr["user"]["login"] == RENOVATE
        and pr["auto_merge"] is not None
        and pr["auto_merge"]["enabled_by"]["login"] == RENOVATE
        and all(label["name"] != "renovate-needs-human" for label in pr["labels"])
    )


def repaired(commits):
    # A previous update-branch can leave merge commits after the fix.
    for item in reversed(commits):
        if len(item["parents"]) == 2:
            continue
        commit = item["commit"]
        return commit["verification"]["verified"] and (
            (item["author"] or {}).get("login") == "Copilot"
            or COPILOT_TRAILER in commit["message"].splitlines()
        )
    return False


def refresh(pr, get, update):
    head = pr["head"]["sha"]
    if not eligible(pr, head):
        return
    path = f'pulls/{pr["number"]}'
    commits = get(f"{path}/commits?per_page=100")
    if not commits or commits[-1]["sha"] != head or not repaired(commits):
        return
    checks = get(f"commits/{head}/check-runs?check_name=ci-ok&filter=latest")
    gates = [run for run in checks["check_runs"] if run["app"]["id"] == ACTIONS_APP_ID]
    if len(gates) > 1:
        print(f"::warning::{path} has multiple Actions ci-ok checks, skipping refresh")
    if len(gates) != 1 or gates[0]["conclusion"] != "success":
        return
    if not get(f"compare/main...{head}?per_page=1")["behind_by"]:
        return
    # Recheck opt-in just before the write. GitHub rejects a changed head
    # atomically and refuses conflicts. Only GitHub's auto-merge may land it.
    current = get(path)
    if not eligible(current, head):
        return
    if current.get("mergeable") is False:
        print(f"::warning::{path} conflicts with main, manual resolution required")
        return
    try:
        update(path, head)
    except subprocess.CalledProcessError:
        # A concurrent main sweep and repair run can see the same head.
        if eligible(get(path), head):
            raise


def main():
    repo = os.environ["GITHUB_REPOSITORY"]
    token = os.environ.pop("UPDATE_TOKEN")
    target = os.environ.get("PR_HEAD")

    def get(path, *args):
        return json.loads(subprocess.check_output(["gh", "api", f"repos/{repo}/{path}", *args]))

    def update(path, head):
        if not token:
            raise SystemExit("COPILOT_TRIGGER_TOKEN with Pull requests: write is required")
        print(f"Updating {path} at {head}", flush=True)
        subprocess.run(["gh", "api", "--method", "PUT", f"repos/{repo}/{path}/update-branch",
                        "-f", f"expected_head_sha={head}"], check=True,
                       env={**os.environ, "GH_TOKEN": token})

    pages = get("pulls?state=open&base=main&per_page=100", "--paginate", "--slurp")
    failed = False
    for page in pages:
        for pr in page:
            if target and target != pr["head"]["sha"]:
                continue
            try:
                refresh(pr, get, update)
            except subprocess.CalledProcessError:
                print(f'::error::Failed to refresh PR #{pr["number"]}')
                failed = True
    if failed:
        raise SystemExit(1)


if __name__ == "__main__":
    main()
