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
    a.add_argument("--noack", action="store_true")
    a.add_argument("--jopt", action="append", default=[])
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
    send(p, start)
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
    def watchdog():
        while time.time() < end:
            time.sleep(0.5)
        p.kill()
    threading.Thread(target=watchdog, daemon=True).start()
    while True:
        f = recv(p)
        if f is None:
            break
        f["_rx"] = round(time.time(), 3)
        line = json.dumps(f, separators=(",", ":"))
        if out:
            out.write(line + "\n")
        else:
            print(line[:300])
        if f.get("t") == "txn" and f.get("final"):
            final += 1
            if not args.noack:
                send(p, {"t": "ack", "upToSeq": f["seq"]})
            if args.txns and final >= args.txns:
                break
        if f.get("t") == "error":
            break
    try:
        send(p, {"t": "stop"})
    except Exception:
        pass
    time.sleep(0.5)
    p.kill()
    print("frames done, final txns:", final, file=sys.stderr)

main()
