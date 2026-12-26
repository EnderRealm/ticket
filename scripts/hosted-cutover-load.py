#!/usr/bin/env python3
"""One concurrent workload on one store, before or after the switch to `tk server`.

    scripts/hosted-cutover-load.py before <tk> <store> [--seconds 60] [--checkout <project>=<repo>]...
    scripts/hosted-cutover-load.py after  <tk> <store> ...

Nineteen `tk serve` sessions (eighteen readers and a writer), two board readers running
`tk query --all-projects`, and the machine's maintenance: `before`, every session and a
`tk watch run` on the store itself; `after`, one `tk server` with the sessions as its adapters.
<store> is only cloned: the run happens in a temporary directory with its own HOMEs and a local
bare remote. It prints one JSON object, and exits 1 if a client stopped before the end, since the
run then had less load than it claims. docs/rollout-hosted-tk.md records the runs.

TK_COUNT_READS, for a tk built to count, names a file it appends `read ...` lines to; a git
wrapper adds a `git` line per git process while it is set. The wrapper costs time, so counting
runs are not timing runs.
"""

import argparse
import contextlib
import hashlib
import json
import os
import random
import resource
import secrets
import shutil
import socket
import subprocess
import sys
import tempfile
import threading
import time

SESSIONS, BOARDS, READ_PAUSE, WRITE_PAUSE, BOARD_PAUSE = 19, 2, 2.0, 0.5, 2.0


class Session:
    """An MCP client of one `tk serve` over stdio."""

    def __init__(self, argv, env, cwd, log, children):
        self.p = subprocess.Popen(argv, env=env, cwd=cwd, stdin=subprocess.PIPE, stdout=subprocess.PIPE, stderr=log, text=True)
        children.append(self.p)
        self.n = 0
        self.request("initialize", {"protocolVersion": "2025-06-18", "capabilities": {}, "clientInfo": {"name": "load", "version": "1"}})
        self.send({"jsonrpc": "2.0", "method": "notifications/initialized"})

    def send(self, message):
        self.p.stdin.write(json.dumps(message) + "\n")
        self.p.stdin.flush()

    def request(self, method, params):
        self.n += 1
        self.send({"jsonrpc": "2.0", "id": self.n, "method": method, "params": params})
        for line in self.p.stdout:
            answer = json.loads(line)
            if answer.get("id") == self.n:
                return answer
        raise RuntimeError("tk serve closed its output")

    def call(self, tool, **arguments):
        """The call's seconds, and its error text or None."""
        start = time.monotonic()
        answer = self.request("tools/call", {"name": tool, "arguments": arguments})
        took = time.monotonic() - start
        if "error" in answer:
            return took, answer["error"]["message"]
        result = answer["result"]
        return took, result["content"][0]["text"] if result.get("isError") else None


def spread(values):
    v = sorted(values)
    at = lambda q: round(v[min(len(v) - 1, int(q * len(v)))], 3)
    return {"n": len(v), "p50": at(0.5), "p95": at(0.95), "max": round(v[-1], 3)} if v else {"n": 0}


def descendants():
    rows = [line.split(None, 2) for line in subprocess.run(["ps", "-axo", "pid=,ppid=,comm="], capture_output=True, text=True).stdout.splitlines()]
    found, names = {str(os.getpid())}, []
    for _ in range(4):
        for pid, ppid, comm in rows:
            if ppid in found and pid not in found:
                found.add(pid)
                names.append(os.path.basename(comm))
    return names


def shut_down(children):
    """Ends the sessions, by closing their input, and the daemons. Safe to repeat."""
    for p in children:
        with contextlib.suppress(OSError):
            if p.stdin:
                p.stdin.close()
            else:
                p.terminate()
    for p in children:
        try:
            p.wait(30)
        except subprocess.TimeoutExpired:
            p.kill()
            p.wait()


def main():
    ap = argparse.ArgumentParser(description=__doc__, formatter_class=argparse.RawDescriptionHelpFormatter)
    ap.add_argument("mode", choices=["before", "after"])
    ap.add_argument("tk")
    ap.add_argument("store")
    ap.add_argument("--seconds", type=int, default=60)
    ap.add_argument("--warmup", type=int, default=20)
    ap.add_argument("--checkout", action="append", default=[], metavar="PROJECT=REPO")
    a = ap.parse_args()

    root = os.path.realpath(tempfile.mkdtemp(prefix="tk-load-"))
    children = []
    try:
        return run(a, root, children)
    finally:
        shut_down(children)
        shutil.rmtree(root, ignore_errors=True)


def run(a, root, children):
    git = lambda *args: subprocess.run(["git", *args], check=True, stdout=subprocess.DEVNULL, stderr=subprocess.DEVNULL)
    git("clone", "--bare", "--no-hardlinks", a.store, f"{root}/store.git")
    git("clone", f"{root}/store.git", f"{root}/store")
    os.makedirs(f"{root}/bin")
    os.symlink(os.path.realpath(a.tk), f"{root}/bin/tk")
    tk = f"{root}/bin/tk"

    path = f"{root}/bin:" + os.environ["PATH"]
    counts = os.environ.get("TK_COUNT_READS")
    if counts:
        with open(f"{root}/bin/git", "w") as f:
            f.write(f'#!/bin/sh\necho git >> "$TK_COUNT_READS"\nexec {shutil.which("git")} "$@"\n')
        os.chmod(f"{root}/bin/git", 0o755)

    def home(name, lines):
        os.makedirs(f"{root}/{name}/.ticket")
        with open(f"{root}/{name}/.gitconfig", "w") as f:
            f.write("[user]\n\tname = load\n\temail = load@example.invalid\n[maintenance]\n\tauto = false\n")
        with open(f"{root}/{name}/.ticket/config.yaml", "w") as f:
            f.write("\n".join(lines) + "\nprojects:\n" + "".join(f"    {p}:\n        path: {r}\n" for p, r in checkouts))
        # From here every process has this HOME and nothing of the caller's.
        env = {"HOME": f"{root}/{name}", "PATH": path, "TMPDIR": root}
        return {**env, "TK_COUNT_READS": counts} if counts else env

    checkouts = []
    for spec in a.checkout:
        name, repo = spec.split("=", 1)
        git("clone", "--bare", "--no-hardlinks", repo, f"{root}/{name}.git")
        git("clone", f"{root}/{name}.git", f"{root}/{name}")
        checkouts.append((name, f"{root}/{name}"))

    before_cpu = resource.getrusage(resource.RUSAGE_CHILDREN)
    started = time.monotonic()
    logs = open(f"{root}/log", "w+")
    if a.mode == "before":
        client = home("operator", [f"central_root: {root}/store"])
        children.append(subprocess.Popen([tk, "watch", "run", "--interval=5s"], env=client, cwd=root, stdout=logs, stderr=logs))
    else:
        service = home("service", [f"central_root: {root}/store"])
        with socket.socket() as s:
            s.bind(("127.0.0.1", 0))
            address = "127.0.0.1:%d" % s.getsockname()[1]
        clients = f"{root}/clients.yaml"
        # Any local user can reach the port, and the store is a copy of private tickets.
        token = secrets.token_hex(32)
        with open(os.open(clients, os.O_WRONLY | os.O_CREAT, 0o600), "w") as f:
            f.write("clients:\n  - name: load\n    owner: true\n    token_sha256: %s\n" % hashlib.sha256(token.encode()).hexdigest())
        children.append(subprocess.Popen([tk, "server", "--listen", address, "--clients", clients], env=service, cwd=root, stdout=logs, stderr=logs))
        client = home("operator", [f"server: http://{address}"])
        with open(os.open(f"{root}/operator/.ticket/server-token", os.O_WRONLY | os.O_CREAT, 0o600), "w") as f:
            f.write(token)
        for _ in range(100):
            with socket.socket() as s:
                if children[0].poll() is not None or s.connect_ex(("127.0.0.1", int(address.split(":")[1]))) == 0:
                    break
            time.sleep(0.2)
        else:
            children[0].kill()
            children[0].wait()
        if children[0].poll() is not None:
            logs.seek(0)
            sys.exit("tk server is not listening:\n" + logs.read())

    sessions = [Session([tk, "serve"], client, root, logs, children) for _ in range(SESSIONS)]
    files = [os.path.join(d, f) for d, _, names in os.walk(f"{root}/store/tickets") for f in names if f.endswith(".md")]
    ids = sorted(os.path.basename(os.path.dirname(f)) + "/" + os.path.basename(f)[:-3] for f in files)
    random.seed(1)
    ids = random.sample(ids, min(200, len(ids)))

    time.sleep(a.warmup)
    counted = lambda: open(counts).read().split("\n") if counts and os.path.exists(counts) else []
    base = len(counted())
    stop = time.monotonic() + a.seconds
    reads, writes, boards, errors, procs, stopped = [], [], [], [], [], []
    record = lambda into, result: (into.append(result[0]), errors.append(result[1]) if result[1] else None)

    def reader(s, seed):
        r = random.Random(seed)
        while time.monotonic() < stop:
            ticket = r.choice(ids)
            record(reads, s.call("ticket_show", id=ticket))
            record(reads, s.call("ticket_list", project=ticket.split("/")[0]))
            record(reads, s.call("ticket_frontier", project=ticket.split("/")[0]))
            time.sleep(READ_PAUSE)

    def writer(s):
        n = 0
        while time.monotonic() < stop:
            n += 1
            record(writes, s.call("ticket_add_note", id=ids[n % len(ids)], text=f"load {n}"))
            time.sleep(WRITE_PAUSE)

    def board():
        while time.monotonic() < stop:
            start = time.monotonic()
            r = subprocess.run([tk, "query", "--all-projects"], env=client, cwd=root, stdout=subprocess.DEVNULL, stderr=subprocess.PIPE, text=True)
            boards.append(time.monotonic() - start)
            if r.returncode:
                errors.append(r.stderr.strip()[-200:])
            time.sleep(BOARD_PAUSE)

    def client_loop(loop, *args):
        try:
            loop(*args)
        except Exception as e:
            stopped.append(f"{loop.__name__}: {e!r}")

    threads = [threading.Thread(target=client_loop, args=(reader, s, i)) for i, s in enumerate(sessions[1:])]
    threads += [threading.Thread(target=client_loop, args=(writer, sessions[0]))] + [threading.Thread(target=client_loop, args=(board,)) for _ in range(BOARDS)]
    for t in threads:
        t.start()
    while time.monotonic() < stop:
        procs.append(descendants())
        time.sleep(1)
    for t in threads:
        t.join()
    window = counted()[base:]

    shut_down(children)
    ran = time.monotonic() - started
    after_cpu = resource.getrusage(resource.RUSAGE_CHILDREN)
    logs.seek(0)
    log = logs.read()
    print(json.dumps({
        "mode": a.mode, "tk": subprocess.run([tk, "--version"], capture_output=True, text=True).stdout.strip(),
        "tickets": len(files), "seconds": a.seconds, "load_average": [round(x, 1) for x in os.getloadavg()],
        "tk_processes_max": max(sum(n == "tk" for n in names) for names in procs),
        "git_processes_max": max(sum(n.startswith("git") for n in names) for names in procs),
        "cpu_seconds": round(after_cpu.ru_utime + after_cpu.ru_stime - before_cpu.ru_utime - before_cpu.ru_stime, 1),
        "cpu_cores_mean": round((after_cpu.ru_utime + after_cpu.ru_stime - before_cpu.ru_utime - before_cpu.ru_stime) / ran, 2),
        "read_s": spread(reads), "write_s": spread(writes), "board_s": spread(boards),
        "errors": len(errors), "error_sample": errors[:2], "clients_stopped": stopped,
        "lock_timeouts": sum("lock timed out" in e for e in errors) + log.count("lock timed out"),
        "sync_warnings": sum("sync" in line and ("blocked" in line or "failed" in line or "skipped" in line) for line in log.splitlines()),
        **({"full_store_reads": sum(l.startswith("read") for l in window), "git_processes": sum(l == "git" for l in window)} if counts else {}),
    }))
    return 1 if stopped else 0


if __name__ == "__main__":
    sys.exit(main())
