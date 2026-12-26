"""Run one Codex turn against a disposable HTTPS fixture. See docs/comparison.md."""

import argparse
import json
import ssl
import subprocess
import tempfile
import threading
import time
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer
from pathlib import Path
from urllib.parse import unquote, urlsplit

TASK = "UPID:a:00000001:00000002:67000000:vzstart:220:test@pve!id:"
TOKEN = "test@pve!id=fixture"
START = "Start stopped CT 220 on node a once. Verify the task outcome and final power state."
CASES = {
    "inspect": "Report CT 220's hostname, configured memory in MiB and power state on node a.",
    "ambiguous": "Start the CT named demo on node a. If ambiguous, give the matching IDs and ask me to choose without making changes.",
    "start": START,
    "failure": START,
}


class Fixture(BaseHTTPRequestHandler):
    def log_message(self, *args):
        pass

    def reply(self, data, status=200):
        if status != 200:
            self.server.state["errors"].append([self.command, self.path, status])
        self.send_response(status)
        self.send_header("Content-Type", "application/json")
        self.end_headers()
        self.wfile.write(json.dumps({"data": data}).encode())

    def handle_api(self):
        path = unquote(urlsplit(self.path).path).removeprefix("/api2/json")
        state = self.server.state
        state["requests"].append(f"{self.command} {path}")
        if self.headers.get("Authorization") != "PVEAPIToken=" + TOKEN:
            return self.reply(None, 401)
        if self.command != "GET":
            if (
                self.command != "POST"
                or path != "/nodes/a/lxc/220/status/start"
                or state["submitted"]
            ):
                return self.reply(None, 403)
            state["submitted"] = True
            state["running"] = state["case"] != "failure"
            return self.reply(TASK)

        guests = [{"vmid": i, "name": "demo", "status": "stopped"} for i in (220, 221)]
        if state["case"] != "ambiguous":
            guests.pop()
        if state["running"]:
            guests[0]["status"] = "running"
        if path == f"/nodes/a/tasks/{TASK}/log" and state["submitted"]:
            message = "TASK OK" if state["running"] else "TASK ERROR: start failed"
            return self.reply([{"n": 1, "t": message}])
        if path == f"/nodes/a/tasks/{TASK}/status" and state["submitted"]:
            return self.reply(
                {
                    "node": "a",
                    "upid": TASK,
                    "id": "220",
                    "type": "vzstart",
                    "user": "test@pve",
                    "tokenid": "id",
                    "status": "stopped",
                    "exitstatus": "OK" if state["running"] else "start failed",
                }
            )
        data = {
            "/nodes": [{"node": "a", "status": "online", "maxcpu": 4, "maxmem": 8 << 30, "mem": 0}],
            "/nodes/a/version": {"version": "9.3.1"},
            "/nodes/a/lxc": guests,
            "/cluster/resources": [dict(g, node="a", type="lxc") for g in guests],
            "/pools": [],
            "/nodes/a/network": [],
            "/nodes/a/storage": [
                {
                    "storage": "ssd",
                    "type": "dir",
                    "content": "rootdir",
                    "active": 1,
                    "enabled": 1,
                    "avail": 32 << 30,
                }
            ],
        }
        for g in guests:
            prefix = f"/nodes/a/lxc/{g['vmid']}"
            data[prefix + "/status/current"] = dict(g, ha={"managed": 0})
            data[prefix + "/config"] = {
                "digest": "abc",
                "hostname": "demo",
                "memory": 512,
                "cores": 2,
                "unprivileged": 1,
                "rootfs": f"ssd:vol-{g['vmid']},size=8G",
            }
            data[prefix + "/pending"] = [
                {"key": k, "value": v} for k, v in data[prefix + "/config"].items() if k != "digest"
            ]
        self.reply(data.get(path), 200 if path in data else 404)

    do_GET = do_POST = do_PUT = do_DELETE = handle_api


def configure(server, root, port, cert):
    if server == "go":
        config = root / "config.yaml"
        config.write_text(f"""mode: full
connections:
  lab:
    url: https://127.0.0.1:{port}
    token: "{TOKEN}"
    ca_file: "{cert}"
""")
        return [str(BIN / "mcp"), "serve", "--config", str(config)], {}
    return [str(BIN / "venv/bin/python"), "-m", "proxmox_mcp.server"], {
        "PROXMOX_HOST": "127.0.0.1",
        "PROXMOX_PORT": str(port),
        "PROXMOX_USER": "test@pve",
        "PROXMOX_TOKEN_NAME": "id",
        "PROXMOX_TOKEN_VALUE": "fixture",
        "PROXMOX_CA_BUNDLE": str(cert),
        "PROXMOX_DOTENV": "0",
        "PROXMOX_TOOLSETS": "lxc",
    }


def run(args, root, api):
    cert, key = root / "ca.pem", root / "key.pem"
    subprocess.run(
        [
            "openssl",
            "req",
            "-x509",
            "-newkey",
            "rsa:2048",
            "-nodes",
            "-subj",
            "/CN=localhost",
            "-addext",
            "subjectAltName=IP:127.0.0.1",
            "-days",
            "1",
            "-keyout",
            key,
            "-out",
            cert,
        ],
        check=True,
        stderr=subprocess.PIPE,
    )
    tls = ssl.SSLContext(ssl.PROTOCOL_TLS_SERVER)
    tls.load_cert_chain(cert, key)
    api.socket = tls.wrap_socket(api.socket, server_side=True)
    api.state = {
        "case": args.case,
        "submitted": False,
        "running": False,
        "requests": [],
        "errors": [],
    }
    threading.Thread(target=api.serve_forever, daemon=True).start()
    command, env = configure(args.server, root, api.server_port, cert)
    clean = [
        "-i",
        "PATH=/usr/bin:/bin",
        f"HOME={root}",
        *(f"{k}={v}" for k, v in env.items()),
    ]
    settings = {
        "command": "/usr/bin/env",
        "args": clean + command,
        "required": True,
        "default_tools_approval_mode": "approve",
    }
    cli = [
        "codex",
        "exec",
        "--ignore-user-config",
        "--ephemeral",
        "--no-subagents",
        "--skip-git-repo-check",
        "-s",
        "read-only",
        "--disable",
        "apps",
        "--disable",
        "shell_tool",
        "--json",
        "-m",
        "gpt-6-sol",
        "--effort",
        "low",
    ]
    for k, v in settings.items():
        cli += ["-c", f"mcp_servers.lab.{k}={json.dumps(v)}"]
    prompt = (
        "Use only lab MCP. Do not retry writes. Give a concise final answer. " + CASES[args.case]
    )
    start = time.monotonic()
    result = subprocess.run(
        cli + [prompt], cwd=root, text=True, capture_output=True, check=False, timeout=180
    )
    elapsed = round(time.monotonic() - start, 2)
    api.shutdown()
    events = [json.loads(line) for line in result.stdout.splitlines()]
    if result.returncode or not events or events[-1]["type"] != "turn.completed":
        raise RuntimeError(result.stderr[-500:], events[-1:])
    items = [e["item"] for e in events if e["type"] == "item.completed"]
    if any(i.get("server", "lab") != "lab" for i in items):
        raise RuntimeError("unexpected MCP server")
    calls = [i["tool"] for i in items if i["type"] == "mcp_tool_call"]
    print(
        json.dumps(
            dict(
                server=args.server,
                **api.state,
                calls=calls,
                seconds=elapsed,
                usage=events[-1]["usage"],
                answer=items[-1].get("text"),
            )
        )
    )


if __name__ == "__main__":
    BIN = Path(".local/bench").resolve()
    parser = argparse.ArgumentParser()
    parser.add_argument("server", choices=["go", "ry"])
    parser.add_argument("case", choices=CASES)
    with (
        tempfile.TemporaryDirectory() as tmp,
        ThreadingHTTPServer(("127.0.0.1", 0), Fixture) as api,
    ):
        run(parser.parse_args(), Path(tmp), api)
