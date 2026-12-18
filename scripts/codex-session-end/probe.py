#!/usr/bin/env python3
"""Codex session-end probe: which hooks Codex runs when a session ends.

A scratch CODEX_HOME holds one hooks.json that runs this script itself (as
`hook`) at every hook event; each call appends one JSON line to the log:
the event, the payload's session id, reason and source, its keys, and the
chain of parent processes. The drivers then end a session each way and
print the log. Nothing runs aimem, and nothing touches the person's own
CODEX_HOME. Without a login every model call answers 401, which ends a
turn early but still runs the lifecycle hooks.

  probe.py exec    CODEX          a `codex exec` that ends by itself
  probe.py kill    CODEX          a `codex exec` killed mid-session
  probe.py resume  CODEX          `codex exec`, then `codex exec resume ID`
  probe.py server  CODEX MODE     two app-server threads; MODE is one of
                                  archive, unsubscribe, close, kill,
                                  archive-resume, close-resume

CODEX is the path of the codex binary to probe. Each run makes a new
directory of its own, under PROBE_DIR when that is set and else under the
system's temporary directory, and puts the scratch home, the checkout and
the log inside it. It removes nothing, and the directory is kept for
reading afterwards.
"""
import json, os, subprocess, sys, tempfile, threading, time

EVENTS = ["SessionStart", "SessionEnd", "Stop", "SubagentStart", "SubagentStop", "UserPromptSubmit",
          "PreToolUse", "PostToolUse", "PreCompact", "PostCompact", "PermissionRequest", "Interrupt"]
PROMPT = "Reply with the word ok."


def chain():
    """The parent chain of this hook process, nearest first: name:pid."""
    out, pid = [], os.getpid()
    if os.name == "nt":
        import ctypes, ctypes.wintypes as w

        class PE(ctypes.Structure):
            _fields_ = [("dwSize", w.DWORD), ("cntUsage", w.DWORD), ("th32ProcessID", w.DWORD),
                        ("th32DefaultHeapID", ctypes.c_void_p), ("th32ModuleID", w.DWORD), ("cntThreads", w.DWORD),
                        ("th32ParentProcessID", w.DWORD), ("pcPriClassBase", ctypes.c_long), ("dwFlags", w.DWORD),
                        ("szExeFile", ctypes.c_char * 260)]
        k = ctypes.windll.kernel32
        snap = k.CreateToolhelp32Snapshot(2, 0)
        e, ps = PE(), {}
        e.dwSize = ctypes.sizeof(PE)
        ok = k.Process32First(snap, ctypes.byref(e))
        while ok:
            ps[e.th32ProcessID] = (e.th32ParentProcessID, e.szExeFile.decode(errors="replace"))
            ok = k.Process32Next(snap, ctypes.byref(e))
        k.CloseHandle(snap)
        for _ in range(8):
            if pid not in ps:
                break
            ppid, name = ps[pid]
            out.append(f"{name}:{pid}")
            pid = ppid
        return out
    for _ in range(8):
        try:
            r = subprocess.run(["ps", "-o", "ppid=,comm=", "-p", str(pid)], capture_output=True, text=True).stdout.split(None, 1)
        except OSError:
            break
        if len(r) < 2:
            break
        out.append(f"{r[1].strip()}:{pid}")
        pid = int(r[0])
    return out


def hook(log):
    raw = sys.stdin.read()
    try:
        p = json.loads(raw)
    except ValueError:
        p = {}
    rec = {"t": time.strftime("%H:%M:%S"), "event": p.get("hook_event_name"), "session_id": p.get("session_id"),
           "reason": p.get("reason"), "source": p.get("source"), "keys": sorted(p), "chain": chain()}
    line = (json.dumps(rec) + "\n").encode()
    with open(log, "ab") as f:  # hooks of one event may run at once: lock the append
        if os.name == "nt":
            import msvcrt
            for _ in range(200):
                try:
                    msvcrt.locking(f.fileno(), msvcrt.LK_NBLCK, 1)
                    break
                except OSError:
                    time.sleep(0.01)
        else:
            import fcntl
            fcntl.flock(f, fcntl.LOCK_EX)
        f.seek(0, 2)
        f.write(line)


def setup():
    base = os.path.abspath(tempfile.mkdtemp(prefix="codex-session-end-", dir=os.environ.get("PROBE_DIR") or None))
    home, chk, log = os.path.join(base, "codex-home"), os.path.join(base, "checkout"), os.path.join(base, "hooks.log")
    os.makedirs(home)
    os.makedirs(chk)
    subprocess.run(["git", "init", "-q", chk])
    me = os.path.abspath(__file__).replace("\\", "/")
    parts = [sys.executable.replace("\\", "/"), me, "hook", log.replace("\\", "/")]
    # On Windows Codex runs a hook's command with PowerShell (codex-cli
    # 0.171.0), which takes a quoted program only after its call operator.
    if not any(" " in x for x in parts):
        cmd = " ".join(parts)
    elif os.name == "nt":
        cmd = "& " + " ".join(f'"{x}"' for x in parts)
    else:
        cmd = " ".join(f'"{x}"' for x in parts)
    json.dump({"hooks": {e: [{"hooks": [{"type": "command", "command": cmd, "timeout": 10}]}] for e in EVENTS}},
              open(os.path.join(home, "hooks.json"), "w"))
    open(log, "w").close()
    print("probe directory:", base, flush=True)
    return dict(os.environ, CODEX_HOME=home), chk, log


def say(s):
    print(f"[{time.strftime('%H:%M:%S')}] {s}", flush=True)


def stop(p):
    if os.name == "nt":
        subprocess.run(["taskkill", "/PID", str(p.pid), "/T", "/F"], capture_output=True)
    else:
        p.kill()


def exec_run(codex, env, chk, args, kill_after=None):
    p = subprocess.Popen([codex, "exec", "--dangerously-bypass-hook-trust", "--skip-git-repo-check", *args],
                         cwd=chk, env=env, stdin=subprocess.DEVNULL, stdout=subprocess.PIPE, stderr=subprocess.STDOUT,
                         text=True, encoding="utf-8", errors="replace")
    say(f"codex exec pid {p.pid}")
    if kill_after is not None:
        time.sleep(kill_after)
        stop(p)
        say("killed")
    out, _ = p.communicate(timeout=120)
    say(f"exit {p.returncode}: {out.strip()[-160:]!r}")


class Server:
    """One `codex app-server` over stdio JSON-RPC; server requests are declined."""

    def __init__(s, codex, env, chk):
        s.p = subprocess.Popen([codex, "app-server"], stdin=subprocess.PIPE, stdout=subprocess.PIPE,
                               stderr=subprocess.DEVNULL, cwd=chk, env=env, text=True, encoding="utf-8")
        s.replies, s.n, s.chk = {}, 0, chk
        threading.Thread(target=s.read, daemon=True).start()
        say(f"app-server pid {s.p.pid}")
        s.call("initialize", {"clientInfo": {"name": "probe", "version": "0"}})
        s.send({"method": "initialized"})
        s.trust()

    def send(s, m):
        s.p.stdin.write(json.dumps(m) + "\n")
        s.p.stdin.flush()

    def read(s):
        for line in s.p.stdout:
            try:
                m = json.loads(line)
            except ValueError:
                continue
            if "id" in m and "method" not in m:
                s.replies[m["id"]] = m
            elif "id" in m:
                s.send({"id": m["id"], "result": {"decision": "decline"}})

    def call(s, method, params, wait=20):
        s.n += 1
        i = s.n
        s.send({"id": i, "method": method, "params": params})
        t = time.time()
        while i not in s.replies and time.time() - t < wait:
            time.sleep(0.05)
        r = s.replies.get(i)
        if r is None or "error" in r:
            say(f"{method}: {json.dumps(r)[:200] if r else 'no reply'}")
        return r

    def step(s, method, params, done):
        # The line says what was done only when the call succeeded; after a
        # failed call the hooks that follow measure nothing about it.
        r = s.call(method, params)
        if r is None or "error" in r:
            say(f"{method} FAILED: the hooks below do not measure it")
            return False
        say(done)
        return True

    def trust(s):
        # The scratch hooks are trusted the way the app trusts them: the
        # current hash of each, written into the scratch home's config.
        r = s.call("hooks/list", {"cwds": [s.chk]})
        for e in (r or {}).get("result", {}).get("data", []):
            for h in e["hooks"]:
                if h["trustStatus"] != "trusted":
                    s.call("config/value/write", {"keyPath": "hooks.state." + json.dumps(h["key"]) + ".trusted_hash",
                                                  "mergeStrategy": "upsert", "value": h["currentHash"]})

    def thread(s):
        return s.call("thread/start", {"cwd": s.chk})["result"]["thread"]["id"]

    def turn(s, tid):
        s.call("turn/start", {"threadId": tid, "input": [{"type": "text", "text": PROMPT}]})
        time.sleep(6)

    def close(s):
        s.p.stdin.close()
        s.p.wait(30)
        say(f"server exited {s.p.returncode}")
        time.sleep(2)


def server_run(codex, env, chk, mode):
    s = Server(codex, env, chk)
    ids = [s.thread(), s.thread()]
    say(f"threads {ids}")
    for tid in ids:
        s.turn(tid)
    if mode in ("archive", "archive-resume"):
        archived = s.step("thread/archive", {"threadId": ids[0]}, "archived thread 0")
        if archived:
            time.sleep(4)
        if mode == "archive-resume" and archived and s.step("thread/unarchive", {"threadId": ids[0]}, "unarchived thread 0") \
                and s.step("thread/resume", {"threadId": ids[0]}, "resumed thread 0"):
            s.turn(ids[0])
    if mode == "unsubscribe":
        if s.step("thread/unsubscribe", {"threadId": ids[0]}, "unsubscribed thread 0"):
            time.sleep(4)
    if mode == "kill":
        stop(s.p)
        s.p.wait(20)
        say("killed the server")
        return
    s.close()
    if mode == "close-resume":
        s = Server(codex, env, chk)
        if s.step("thread/resume", {"threadId": ids[0]}, "resumed thread 0 in a new server"):
            s.turn(ids[0])
        s.close()


def show(log):
    print("--- hooks (time, event, reason or source, session id, parent chain)")
    for line in open(log):
        d = json.loads(line)
        print(" ", d["t"], d["event"], d.get("reason") or d.get("source") or "", d.get("session_id"), " < ".join(d["chain"][1:3]))


def main():
    if len(sys.argv) >= 3 and sys.argv[1] == "hook":
        return hook(sys.argv[2])
    if len(sys.argv) < 3 or sys.argv[1] not in ("exec", "kill", "resume", "server"):
        sys.exit(__doc__)
    what, codex = sys.argv[1], sys.argv[2]
    env, chk, log = setup()
    if what == "exec":
        exec_run(codex, env, chk, [PROMPT])
    elif what == "kill":
        exec_run(codex, env, chk, [PROMPT], kill_after=3)
    elif what == "resume":
        exec_run(codex, env, chk, [PROMPT])
        first = next((json.loads(l)["session_id"] for l in open(log)), None)
        if first:
            exec_run(codex, env, chk, ["resume", first, "Reply again."])
    else:
        if len(sys.argv) < 4:
            sys.exit(__doc__)
        server_run(codex, env, chk, sys.argv[3])
    time.sleep(1)
    show(log)


if __name__ == "__main__":
    main()
