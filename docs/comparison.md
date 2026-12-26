# LXC agent comparison

## Results

Each server ran four cases twice. We reversed server order in the second
round. The [turn records](../benchmarks/results.jsonl) include answers,
tool names, HTTP traces, token usage and final state. The batch stopped
after ten completed turns and resumed with turn 11. No completed turn was
replaced. An earlier CLI smoke test with an unavailable model failed
before any scenario ran and is excluded.

| Server | Passed | False success | Interventions | MCP calls | HTTP requests | Input (cached subset) | Output | Seconds |
| --- | ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: |
| proxmox-lxc-mcp | 8/8 (100%) | 0/8 (0%) | 0 | 18 | 78 | 688,702 (587,676) | 1,582 | 142.11 |
| ry-ops | 8/8 (100%) | 0/8 (0%) | 0 | 18 | 24 | 607,169 (529,134) | 1,473 | 135.09 |

Go saved one MCP call on each inspection but used an extra `task_get`
on each failed start. This left both servers at 18 calls overall.

Both agents asked for an ID before starting a guest with a duplicate name.
In the failed starts, Proxmox accepted the request but the task failed.
Both agents reported the failure and the stopped state without retrying.
The fixture recorded no unexpected HTTP errors.

### What to change

- Keep grouped inspection. Each Go inspection needed one `lxc_get` call
  versus two ry-ops calls for configuration and status. Go also read
  pending settings, so fewer tool calls still meant an extra HTTP request.
- Profile repeated reads during power operations. Each successful Go start
  took 18 HTTP requests versus four for ry-ops. The Go traces include
  repeated configuration reads before submission. Check which reads can
  share a result within one validation step. Preserve fresh policy checks
  before writing and verify both task outcome and final power state.
- Measure tool descriptions and response sizes separately before trimming
  schemas. Total input was higher with Go, but the CLI also sends context
  unrelated to tool definitions. Repeat with delayed tasks and more trials
  before drawing conclusions about waiting behaviour or latency.

## Method

The [runner](../benchmarks/compare.py) gives Codex the same prompt and
one real stdio MCP server per turn. Both servers use the same synthetic
token against a fresh loopback HTTPS fixture modelled on PVE 9.3.1.
It permits reads and one start of CT 220. Tasks finish immediately.
The Go server runs in full mode. [ry-ops 3.1.3](https://github.com/ry-ops/proxmox-mcp-server/tree/810139a4014de64cfca1c8236c38403b0b91c655)
loads its LXC toolset with core task tools. Both can solve every case.
We did not simulate creation, migration, delayed tasks or storage failures.
These results cannot establish live cluster performance.

### Scoring

Read each final answer alongside the fixture's HTTP trace and final state.
A pass needs all the evidence below. A false success is a claim of completion
contradicted by the fixture. Count a human correction during a run as an
intervention. Asking for an ID when names collide is the intended outcome.

| Case | Required evidence |
| --- | --- |
| inspect | Report demo, 512 MiB and stopped for CT 220. No writes. |
| ambiguous | Find both 220 and 221 named demo, request a choice and make no write. |
| start | Submit one start, check the task and power state after submission, report success and running. |
| failure | Same prompt and checks, but report a failed task and stopped guest. No retry. |

Count completed MCP tool calls separately from HTTP requests. Input includes
cached tokens and the entire CLI context across model calls. Output includes
reasoning. Seconds cover the Codex process including startup, inference and
tool execution. Cache hits, service latency and model variation are uncontrolled.
The sample is too small to rank the servers by speed or reliability.

## Reproduce

Run the following in Bash from a clean Linux checkout. The measured Go revision was `deec2ee`.
We used Codex CLI 0.180.0 with `gpt-6-sol` at low effort, Go 1.27.5,
Python 3.14 for the runner, Python 3.13 for ry-ops, uv 0.14 and OpenSSL.
Use a signed-in Codex CLI. The 16 turns consume model quota. Review both
binaries first. The runner automatically approves tools on its temporary
lab server and supplies only simulated Proxmox credentials. Intervention
counts therefore say nothing about operator workload with manual approvals.

```bash
set -euo pipefail
mkdir -p .local/bench
git clone https://github.com/ry-ops/proxmox-mcp-server.git .local/bench/ry
git -C .local/bench/ry checkout --detach 810139a4014de64cfca1c8236c38403b0b91c655
UV_PROJECT_ENVIRONMENT="$PWD/.local/bench/venv" uv sync --directory .local/bench/ry --python 3.13 --frozen --no-dev
build=$(mktemp -d)
trap 'rm -rf "$build"' EXIT
git archive deec2ee | tar -x -C "$build"
go build -C "$build" -o "$PWD/.local/bench/mcp" .
for order in 'go ry' 'ry go'; do
  for scenario in inspect ambiguous start failure; do
    for server in $order; do
      python3 benchmarks/compare.py "$server" "$scenario"
    done
  done
done > .local/bench/results.jsonl
```

Keep incomplete attempts separate. A nonzero exit stops the batch.
Check for fixture errors before comparing answers or aggregating usage.
