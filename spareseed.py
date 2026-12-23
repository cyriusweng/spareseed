#!/usr/bin/env python3
"""spareseed: fill a spare disk budget with the torrents that most need seeders.

  spareseed.py setup   [--profile DIR] [--port 7474]
  spareseed.py doctor  [--url http://127.0.0.1:7474]
  spareseed.py plan    --gb 200 [--mode balanced|small|big] [--source-url URL] [--seed N] [--json]
  spareseed.py apply   --gb 200 --dir PATH [--mode ...] [--source-url URL] [--trackers-url URL] [--dry-run]
  spareseed.py status

setup turns on the WebUI of a closed qBittorrent. plan touches no torrent client.
apply adds the plan's magnets to qBittorrent under one category, so the user can watch them in the
client's own window and remove them with one filter.
"""

import argparse
import json
import os
import shutil
import sys
import time
import urllib.request

import qbt
import swarm

CATEGORY = "spareseed"
TAGS = "spareseed"
TRACKER_SCHEMES = ("udp://", "http://", "https://", "wss://")
MAX_TRACKERS = 50
GIB = 2 ** 30  # the source's "GB" and the client's sizes are binary gigabytes, so plan and status agree


def fetch_trackers(url, timeout=30):
    """Return tracker URLs from a plain list, dropping anything that is not a tracker line."""
    with urllib.request.urlopen(urllib.request.Request(url, headers={"User-Agent": "spareseed/0.1"}),
                                timeout=timeout) as response:
        lines = response.read().decode("utf-8").splitlines()
    trackers = [line.strip() for line in lines if line.strip().startswith(TRACKER_SCHEMES)]
    if not trackers:
        raise ValueError(f"no tracker lines found at {url}")
    return trackers[:MAX_TRACKERS]


def print_plan(chosen, used_gb):
    print(f"{len(chosen)} torrents, {used_gb:.2f} GB")
    for torrent in chosen:
        print(f"{torrent['size_gb']:>9.2f} GB  seeders {torrent['seeders']}  leechers {torrent['leechers']:>3}"
              f"  {torrent['name'][:70]}")


def password_file():
    return os.path.join(swarm.cache_dir(), "webui-password")


def ledger_path():
    return os.path.join(swarm.cache_dir(), f"ledger-{CATEGORY}.json")


def load_ledger():
    """Sizes of the torrents this tool added, keyed by hash. Returns {} on first use."""
    try:
        with open(ledger_path(), encoding="utf-8") as handle:
            return json.load(handle)
    except (OSError, ValueError):
        return {}


def save_ledger(ledger):
    os.makedirs(swarm.cache_dir(), exist_ok=True)
    with open(ledger_path() + ".tmp", "w", encoding="utf-8") as handle:
        json.dump(ledger, handle, indent=1, sort_keys=True)
    os.replace(ledger_path() + ".tmp", ledger_path())


def cmd_setup(args):
    """Turn on qBittorrent's WebUI for this machine. qBittorrent has to be closed while its settings change."""
    path = qbt.config_path(args.profile)
    if qbt.is_running(path):
        print("qBittorrent is running. Close it completely, then run setup again.")
        return 2
    try:
        with open(path, encoding="utf-8") as handle:
            text = handle.read()
    except OSError:
        text = ""
    password = None
    stored = qbt.find_stored_hash(text)
    if stored is None:
        password = qbt.generate_password()
        stored = qbt.password_hash(password)
    if text:
        shutil.copyfile(path, path + ".spareseed-backup")
    os.makedirs(os.path.dirname(path), exist_ok=True)
    with open(path + ".tmp", "w", encoding="utf-8") as handle:
        handle.write(qbt.merge_settings(text, args.port, stored))
    os.replace(path + ".tmp", path)
    if password is not None:
        os.makedirs(swarm.cache_dir(), exist_ok=True)
        fd = os.open(password_file(), os.O_WRONLY | os.O_CREAT | os.O_TRUNC, 0o600)
        with os.fdopen(fd, "w", encoding="ascii") as handle:
            handle.write(password)
    print(f"settings written to {path}")
    print(f"the WebUI listens on 127.0.0.1:{args.port} and needs no login from this machine")
    if password is not None:
        print(f"a random WebUI password was saved to {password_file()}")
    else:
        print("the WebUI password that was already set is kept")
    print("next: start qBittorrent, accept its first-run notice if it shows one, then run: "
          f"{os.path.basename(sys.argv[0])} doctor")
    return 0


def cmd_plan(args):
    torrents, dropped = swarm.load(args.source_url, refresh=args.refresh)
    chosen, used = swarm.choose(torrents, args.gb, args.mode,
                                args.seed if args.seed is not None else swarm.install_seed())
    if args.json:
        print(json.dumps(chosen, ensure_ascii=False, indent=1))
        return 0
    print_plan(chosen, used)
    print(f"({dropped} unusable rows skipped in the source)", file=sys.stderr)
    return 0


def cmd_apply(args):
    torrents, _ = swarm.load(args.source_url)
    client = qbt.Qbt(args.url)
    client.version()  # fail early when the client is not reachable
    ledger = load_ledger()
    present = {t["hash"] for t in client.torrents(CATEGORY)}
    # A magnet carries no size, so the client reports 0 until metadata arrives: count from the ledger.
    # A torrent the user removed in the client gives its budget back.
    spent = sum(size for torrent_hash, size in ledger.items() if torrent_hash in present)
    remaining = args.gb - spent
    if remaining <= 0:
        print(f"budget used: {spent:.2f} GB of {args.gb:g} GB in category '{CATEGORY}'")
        return 0
    chosen, used = swarm.choose(torrents, remaining, args.mode,
                                args.seed if args.seed is not None else swarm.install_seed(),
                                exclude=set(ledger) | present)
    print(f"{spent:.2f} GB already used, {remaining:.2f} GB left")
    print_plan(chosen, used)
    if args.dry_run:
        return 0
    if args.trackers_url:
        client.set_preferences({"add_trackers_enabled": True,
                                "add_trackers": "\n".join(fetch_trackers(args.trackers_url))})
    client.ensure_category(CATEGORY, os.path.abspath(args.dir))
    client.add([t["magnet"] for t in chosen], CATEGORY, TAGS)
    # Magnets join the list asynchronously, so give the client a moment before judging the result.
    wanted = {t["hash"] for t in chosen}
    for _ in range(10):
        present = {t["hash"] for t in client.torrents(CATEGORY)}
        if wanted <= present:
            break
        time.sleep(0.5)
    else:
        missing = [t["name"] for t in chosen if t["hash"] not in present]
        print(f"the client did not take {len(missing)} torrents: {missing[:3]}", file=sys.stderr)
        return 2
    ledger.update({t["hash"]: t["size_gb"] for t in chosen})
    save_ledger(ledger)
    print(f"added to category '{CATEGORY}'; the client is fetching their metadata now")
    return 0


def cmd_status(_args):
    torrents = qbt.Qbt(_args.url).torrents(CATEGORY)
    if not torrents:
        print(f"category '{CATEGORY}' is empty")
        return 0
    stalled, total_gb = 0, 0.0
    for torrent in sorted(torrents, key=lambda t: t["added_on"]):
        size_gb = torrent["size"] / GIB
        total_gb += size_gb
        if torrent["state"] in qbt.STALLED_STATES:
            stalled += 1
        print(f"{torrent['progress']:>6.1%}  {torrent['state']:<12}  {size_gb:>9.2f} GB"
              f"  seeds {torrent['num_seeds']:>2}  peers {torrent['num_leechs']:>3}"
              f"  {torrent['dlspeed'] / 1024:>7.0f} KB/s  {torrent['name'][:58]}")
    print(f"{len(torrents)} torrents, {total_gb:.2f} GB, {stalled} without progress")
    return 0


def cmd_doctor(args):
    """Check the one thing the tool depends on and the settings that matter for long seeding."""
    client = qbt.Qbt(args.url)
    try:
        version = client.version()
        prefs = client.preferences()
    except qbt.QbtError as error:
        print(f"FAIL   no qBittorrent WebUI at {args.url} ({error})")
        print("       run 'spareseed.py setup' while qBittorrent is closed, then start it")
        return 2
    print(f"ok     qBittorrent {version} answers at {args.url}")
    checks = [
        ("WebUI bound to loopback only", prefs.get("web_ui_address") in ("127.0.0.1", "localhost", "::1")),
        ("disk pre-allocation off (lets dead torrents sit on disk for free)", prefs.get("preallocate_all") is False),
        ("share ratio limit off", prefs.get("max_ratio_enabled") is False),
        ("seeding time limit off", prefs.get("max_seeding_time_enabled") is False),
        ("DHT on", prefs.get("dht") is True),
    ]
    for label, passed in checks:
        print(f"{'ok    ' if passed else 'WARN  '} {label}")
    return 0


def main(argv=None):
    parser = argparse.ArgumentParser(prog="spareseed", description=__doc__,
                                     formatter_class=argparse.RawDescriptionHelpFormatter)
    commands = parser.add_subparsers(dest="command", required=True)

    def add_url(target):
        target.add_argument("--url", default=qbt.DEFAULT_URL, help="qBittorrent WebUI base URL")

    def add_source(target):
        target.add_argument("--source-url", default=swarm.DEFAULT_SOURCE_URL,
                            help="a CSV with the swarm health columns")

    def add_choice(target):
        target.add_argument("--gb", type=float, required=True, help="disk budget in GB")
        target.add_argument("--mode", choices=swarm.MODES, default="balanced")
        target.add_argument("--seed", type=int, help="random seed; defaults to the install's own")

    setup = commands.add_parser("setup", help="turn on the WebUI of a closed qBittorrent")
    setup.add_argument("--profile", help="a folder given to qBittorrent with --profile; default is its own")
    setup.add_argument("--port", type=int, default=qbt.DEFAULT_PORT, help="WebUI port")

    add_url(commands.add_parser("doctor"))
    add_url(commands.add_parser("status"))

    plan = commands.add_parser("plan", help="choose torrents without touching any client")
    add_choice(plan)
    add_source(plan)
    plan.add_argument("--refresh", action="store_true", help="download the swarm data again")
    plan.add_argument("--json", action="store_true", help="print the plan as JSON")

    apply = commands.add_parser("apply", help="add the chosen magnets to qBittorrent")
    add_choice(apply)
    add_source(apply)
    add_url(apply)
    apply.add_argument("--dir", required=True, help="folder the torrents are downloaded into")
    apply.add_argument("--trackers-url", help="plain tracker list added to every new torrent")
    apply.add_argument("--dry-run", action="store_true", help="print the plan and stop")

    args = parser.parse_args(argv)
    if args.command == "apply" and not os.path.isdir(args.dir):
        parser.error(f"--dir {args.dir} does not exist")
    if args.command == "apply" and not args.dry_run:
        free_gb = shutil.disk_usage(args.dir).free / GIB
        if free_gb < args.gb * 1.1:
            parser.error(f"only {free_gb:.1f} GB free in {args.dir}, budget is {args.gb} GB")
    handlers = {"setup": cmd_setup, "plan": cmd_plan, "apply": cmd_apply, "status": cmd_status,
                "doctor": cmd_doctor}
    try:
        return handlers[args.command](args)
    except (ValueError, qbt.QbtError, OSError) as error:
        print(f"error: {error}", file=sys.stderr)
        return 2


if __name__ == "__main__":
    sys.exit(main())
