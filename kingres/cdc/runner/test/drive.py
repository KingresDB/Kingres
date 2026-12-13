#!/usr/bin/env python3
# SPDX-License-Identifier: AGPL-3.0-only
# Copyright (c) 2026, RooyeKhat Media Co
#
# Test driver of the runner protocol (stands in for kingresd): starts the runner on pipes, sends hello and start,
# acknowledges every transaction, prints or stores the frames it receives.
#
#   drive.py --java JAVA --cp CLASSPATH --start start.json [--token token.json] [--frames N] [--secs S] [--out frames.jsonl]
#            [--sql-after SECS "shell command"]  [--stop-after-txns N]
import argparse, json, os, struct, subprocess, sys, threading, time

def send(p, obj):
    b = json.dumps(obj).encode()
    p.stdin.write(struct.pack(">I", len(b)) + b)
    p.stdin.flush()

def recv(p):
    h = p.stdout.read(4)
    if len(h) < 4:
        return None
    n = struct.unpack(">I", h)[0]
    return json.loads(p.stdout.read(n))

def main():
    a = argparse.ArgumentParser()
    a.add_argument("--java")
    a.add_argument("--socket", help="connect to this unix socket instead of starting a process (the socket unit or the image launcher)")
    a.add_argument("--launcher", help="run this launcher script instead of java -cp (the package test)")
    a.add_argument("--cp")
    a.add_argument("--start", required=True)
    a.add_argument("--token")
    a.add_argument("--secs", type=float, default=30)
    a.add_argument("--out")
    a.add_argument("--txns", type=int, default=0, help="stop after this many final txn frames")
    a.add_argument("--after", action="append", default=[], help="SECS:command run in a shell after SECS seconds")
    a.add_argument("--signal", action="append", default=[], help="SECS:json signal frame")
    a.add_argument("--level", action="append", default=[], help="SECS:command whose output is the target of a level frame")
    a.add_argument("--kill-frames", type=int, default=0, help="end the run (as a kill of the runner) after this many txn frames, fragments included")
    a.add_argument("--noack", action="store_true")
    a.add_argument("--jopt", action="append", default=[])
    a.add_argument("--observe", help="WHAT[,WHAT] (retention,head,structure): an observer session instead of a stream; the tables come from the start file")
    a.add_argument("--verify", help="JSON of the verify field of the observe frame (use with --observe verify[,catalog,writers])")
    a.add_argument("--sr1", help="write a throughput and lag summary (JSON) to this file instead of storing frames")
    args = a.parse_args()
    start = json.load(open(args.start))
    start["t"] = "start"
    if args.token:
        start["token"] = json.load(open(args.token))
    env = dict(os.environ)
    env["KINGRES_CDC_TEST_PLAINTEXT"] = "1"
    if args.socket:
        import socket
        s = socket.socket(socket.AF_UNIX)
        s.connect(args.socket)
        class P:
            stdin = s.makefile("wb")
            stdout = s.makefile("rb")
            def kill(self):
                s.close()
        p = P()
        cmd = None
    else:
        cmd = None
    cmd = [args.launcher] if args.launcher else [args.java] + args.jopt + ["-cp", args.cp, "org.kingres.cdc.runner.Runner"]
    if not args.socket:
      p = subprocess.Popen(cmd,
                         stdin=subprocess.PIPE, stdout=subprocess.PIPE, env=env)
    send(p, {"t": "hello", "cceVersion": 1})
    if args.observe:
        req = {"t": "observe", "id": 1, "kind": start["kind"], "mirrorId": start["mirrorId"], "properties": start["properties"],
               "what": args.observe.split(","), "tables": start["properties"]["tables"]}
        if args.verify:
            req["verify"] = json.loads(args.verify)
        send(p, req)
    else:
        send(p, start)
    stats = {"events": 0, "txns": 0, "lag": [], "rss": [], "first": None, "last": None, "bytes": 0}
    def sample_rss():
        while time.time() < end:
            try:
                for l in open("/proc/%d/status" % p.pid):
                    if l.startswith("VmRSS"):
                        stats["rss"].append(int(l.split()[1]) * 1024)
            except Exception:
                pass
            time.sleep(1)
    for spec in args.after:
        secs, cmd = spec.split(":", 1)
        threading.Timer(float(secs), lambda c=cmd: subprocess.call(c, shell=True)).start()
    for spec in args.signal:
        secs, js = spec.split(":", 1)
        threading.Timer(float(secs), lambda j=js: send(p, json.loads(j))).start()
    def do_level(cmd):
        t = subprocess.check_output(cmd, shell=True).decode().strip()
        send(p, {"t": "level", "nonce": "n%d" % int(time.time()), "target": t, "sentAt": time.time()})
    for spec in args.level:
        secs, cmd = spec.split(":", 1)
        threading.Timer(float(secs), lambda c=cmd: do_level(c)).start()
    out = open(args.out, "w") if args.out else None
    end = time.time() + args.secs
    final = 0
    nframes = 0
    def watchdog():
        while time.time() < end:
            time.sleep(0.5)
        p.kill()
    threading.Thread(target=watchdog, daemon=True).start()
    if args.sr1 and hasattr(p, "pid"):
        threading.Thread(target=sample_rss, daemon=True).start()
    while True:
        f = recv(p)
        if f is None:
            break
        f["_rx"] = round(time.time(), 3)
        if args.sr1:
            if f.get("t") == "txn":
                stats["events"] += len(f.get("events", []))
                if f.get("final"):
                    stats["txns"] += 1
                    stats["lag"].append(f["_rx"] - f["commitTime"] / 1e6)
                    b = stats.setdefault("series", {}).setdefault(int(f["_rx"] - (stats["first"] or f["_rx"])) // 5 * 5, [0, 0.0])
                    b[0] += len(f.get("events", [])); b[1] = max(b[1], f["_rx"] - f["commitTime"] / 1e6)
                    stats["first"] = stats["first"] or f["_rx"]
                    stats["last"] = f["_rx"]
            line = None
        else:
            line = json.dumps(f, separators=(",", ":"))
        if line is None:
            pass
        elif out:
            out.write(line + "\n")
        else:
            print(line[:300])
        if f.get("t") == "txn":
            nframes += 1
            if args.kill_frames and nframes >= args.kill_frames:
                break
        if f.get("t") == "txn" and f.get("final"):
            final += 1
            if not args.noack:
                send(p, {"t": "ack", "upToSeq": f["seq"]})
            if args.txns and final >= args.txns:
                break
        if f.get("t") == "error":
            break
        if f.get("t") == "observed":
            break
    try:
        send(p, {"t": "stop"})
    except Exception:
        pass
    time.sleep(0.5)
    p.kill()
    print("frames done, final txns:", final, file=sys.stderr)
    if args.sr1:
        lag = sorted(stats["lag"])
        span = (stats["last"] - stats["first"]) if stats["first"] and stats["last"] and stats["last"] > stats["first"] else 0
        json.dump({"events": stats["events"], "txns": stats["txns"], "seconds": span,
                   "eventsPerSec": stats["events"] / span if span else 0, "txnsPerSec": stats["txns"] / span if span else 0,
                   "lagP50": lag[len(lag) // 2] if lag else None, "lagP99": lag[int(len(lag) * 0.99)] if lag else None, "lagMax": lag[-1] if lag else None,
                   "rssMaxBytes": max(stats["rss"]) if stats["rss"] else None,
                   "series": [[k, v[0], round(v[1], 2)] for k, v in sorted(stats.get("series", {}).items())]}, open(args.sr1, "w"))

main()
