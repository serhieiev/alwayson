"""Wait for a specific proof Pod's Warning, issue and current X-Ray health note."""
import json
from pathlib import Path
import subprocess
import sys
import time
from urllib.request import urlopen

BASE = "http://127.0.0.1:18114"
REBUILD = Path(__file__).resolve().parents[2]
KIND = Path.home() / ".config/always-on/kind/event-reader.kubeconfig"


def command_json(args):
    return json.loads(subprocess.check_output(args, text=True, timeout=25))


def warning_uids(pod):
    events = command_json([
        "kubectl", f"--kubeconfig={KIND}", "--context=alwayson-reader",
        "--namespace=alwayson-lab", "get", "events.events.k8s.io", "-o", "json",
    ])
    return {e["metadata"]["uid"] for e in events["items"]
            if e.get("regarding", {}).get("name") == pod and e.get("type") == "Warning"
            and e.get("reason") == "FailedScheduling"}


def open_issues():
    rows = []
    offset = 0
    while True:
        page = command_json([
            REBUILD / "bin/alwayson", f"--mcp-server=reader={BASE}/mcp",
            "--mcp-check=reader", "--mcp-call=get_issues", "--log-level=warn",
            "--mcp-args=" + json.dumps({"status": "open", "sort": "issue_id:asc",
                                       "limit": 1000, "offset": offset}),
        ])
        rows.extend(page["items"])
        offset = page.get("next_offset", 0)
        if not offset:
            return rows


def match(pod, uids, rows, health):
    proof = next((r for r in rows if r["object"] == pod and r["service"] == "lab-checkout"
                  and r["event_uid"] in uids), None)
    if not proof:
        return None
    record = next(iter(health["items"]), {})
    if not health.get("current") or record.get("trigger") != "issue_change":
        return None
    live = health["live"]
    expected = sorted((r["issue_id"], r["service"], r["severity"]) for r in rows)
    actual = sorted((i["id"], i["service"], i["severity"]) for i in live["open"])
    counts = {level: sum(r["severity"] == level for r in rows)
              for level in ("critical", "warning", "info")}
    if expected != actual or counts != live["counts"]:
        return None
    return {"pod": pod, "event_uid": proof["event_uid"], "issue_id": proof["issue_id"],
            "open_by_severity": counts, "current": True, "trigger": record["trigger"],
            "reviewed_at": record["at"], "summary": record["summary"]}


def main(pod):
    deadline = time.monotonic() + 360
    uids = set()
    print(f"Waiting for the scheduler Warning and issue-change reflection for {pod}…", flush=True)
    while time.monotonic() < deadline:
        if not uids:
            uids = warning_uids(pod)
        if uids:
            rows = open_issues()
            with urlopen(BASE + "/api/health", timeout=20) as response:
                health = json.load(response)
            result = match(pod, uids, rows, health)
            if result:
                print(json.dumps(result, indent=2))
                return
        time.sleep(3)
    sys.exit("No matching current issue-change review within six minutes. Check Terminal 1 for the issue ID, reflection start and any model or X-Ray error.")


if __name__ == "__main__":
    if len(sys.argv) != 2:
        sys.exit("Pass the name of the lab-checkout proof Pod.")
    main(sys.argv[1])
