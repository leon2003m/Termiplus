#!/usr/bin/env python3
"""Stub "docker" for test_integration_cleanup.sh: containers, volumes and networks
in $DOCKER_STUB/db.json. Files there that change the stub:
fail (number of inventory calls that fail first), events (own_watch gets one
event), on-build.json (docker build replaces the database with it and fails).
"""
import json
import os
import sys

DIR = os.environ["DOCKER_STUB"]
DB = os.path.join(DIR, "db.json")
args = sys.argv[1:]
db = json.load(open(DB))
ctrs, vols, nets = db["containers"], db["volumes"], db["networks"]


def save():
    with open(DB + ".new", "w") as f:
        json.dump(db, f)
    os.replace(DB + ".new", DB)


def filters():
    out = {}
    for i, a in enumerate(args):
        if a == "--filter":
            key, _, val = args[i + 1].partition("=")
            out.setdefault(key, []).append(val)
    return out


def inventory():
    path = os.path.join(DIR, "fail")
    left = int(open(path).read()) if os.path.exists(path) else 0
    if left:
        with open(path, "w") as f:
            f.write(str(left - 1))
        sys.exit("Cannot connect to the Docker daemon")


def positional(skip):
    return [a for a in args[skip:] if not a.startswith("-")]


managed = "termiplus.managed=true" in filters().get("label", [])
fmt = next((args[i + 1] for i, a in enumerate(args) if a in ("-f", "--format")), "")
cmd = args[0]
two = " ".join(args[:2])

if cmd == "info":
    inventory()
    print(db["id"] if ".ID" in fmt else '{"runsc":{},"sysbox-runc":{}}')
elif cmd == "ps":
    inventory()
    want = filters().get("network")
    for cid, c in ctrs.items():
        if managed and not c.get("managed", True) or want and not set(want) & set(c["nets"]):
            continue
        print(fmt.replace("{{.Names}}", cid) if fmt else cid)
elif cmd == "inspect":
    if args[-1] not in ctrs:
        sys.exit(1)
    if ".Mounts" in fmt:
        print("\n".join(ctrs[args[-1]]["vols"]) + "\n")
    elif "termiplus.user" in fmt:
        print(ctrs[args[-1]].get("user", ""))
elif cmd == "rm":
    for cid in positional(1):
        ctrs.pop(cid, None)
    save()
elif two == "volume ls":
    inventory()
    for v in vols:
        print(fmt.replace("{{.Name}}", v) if fmt else v)
elif two == "volume rm":
    for v in positional(2):
        if v not in vols or any(v in c["vols"] for c in ctrs.values()):
            sys.exit(1)
        del vols[v]
    save()
elif two == "network ls":
    inventory()
    want = [x.split("=", 1)[1] for x in filters().get("label", [])]
    for nid, n in nets.items():
        if not want or n["project"] in want:
            print(fmt.replace("{{.Name}}", n["name"]).replace("{{.ID}}", nid))
elif two == "network inspect":
    inventory()
    hit = [nid for nid, n in nets.items() if args[-1] in (nid, n["name"])]
    if not hit:
        sys.exit(1)
    print(hit[0])
elif two == "network rm":
    for x in positional(2):
        for nid in [k for k, n in nets.items() if x in (k, n["name"])]:
            if any(nid in c["nets"] for c in ctrs.values()):
                sys.exit(1)
            del nets[nid]
    save()
elif cmd == "compose":
    if "down" in args:
        project = args[args.index("-p") + 1]
        for nid in [k for k, n in nets.items() if n["project"] == project]:
            if not any(nid in c["nets"] for c in ctrs.values()):
                del nets[nid]
        save()
elif cmd == "build":
    with open(os.path.join(DIR, "on-build.json")) as f:
        db = json.load(f)
    save()
    sys.exit("stub: build failed")
elif cmd == "events":
    if os.path.exists(os.path.join(DIR, "events")):
        print("started")
elif cmd == "exec":
    print(200)
elif cmd != "run":
    sys.exit("stub: unknown command " + " ".join(args))
