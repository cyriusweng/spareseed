"""Swarm health data: download a CSV, validate each row, and choose torrents for a disk budget.

The default source is the public-domain swarm_triage.csv of the ATor project
(https://github.com/Project-ELYX/ATor, data branch, refreshed every 2 hours).
Any CSV with the same columns can serve as a source.
"""

import csv
import hashlib
import io
import math
import os
import random
import sys
import urllib.error
import urllib.request

DEFAULT_SOURCE_URL = "https://raw.githubusercontent.com/Project-ELYX/ATor/data/swarm_triage.csv"
REQUIRED_COLUMNS = ("btih", "display_name", "data_size_gb", "live_seeders", "live_leechers",
                    "magnet_link", "obsolete")
MIN_ROWS = 1000  # the default file holds about 25,000 rows, so far fewer means the source broke

# Selection rules: take swarms with 1 to 5 seeders and leave dead ones for later.
# Skip a lone seeder facing a crowd: nobody there is serving the full file.
MIN_SEEDERS, MAX_SEEDERS = 1, 5
MAX_LEECHERS = 10
MAX_LEECHERS_SMALL = 20  # small torrents naturally show more leechers
SMALL_TORRENT_GB = 10.0

MODES = ("balanced", "small", "big")
BIG_SHARE = 0.25  # in balanced mode this share of the budget goes to the largest torrents
BIG_MIN_GB = 5.0  # below this the big share stays unused instead of being filled with small torrents


def cache_dir():
    """One folder per OS for the cached data, the ledger and the install's random seed."""
    if os.name == "nt":
        base = os.environ.get("LOCALAPPDATA", os.path.expanduser("~"))
        return os.path.join(base, "spareseed", "cache")
    if sys.platform == "darwin":
        return os.path.expanduser("~/Library/Caches/spareseed")
    return os.path.join(os.environ.get("XDG_CACHE_HOME", os.path.expanduser("~/.cache")), "spareseed")


def load_text(url=DEFAULT_SOURCE_URL, refresh=False, timeout=60):
    """Return the CSV text, reusing the cached copy while the source is unchanged."""
    tag = hashlib.sha1(url.encode()).hexdigest()[:12]
    path = os.path.join(cache_dir(), f"source-{tag}.csv")
    etag_path = path + ".etag"
    headers = {"User-Agent": "spareseed/0.1"}
    if not refresh and os.path.exists(etag_path):
        with open(etag_path, encoding="ascii") as handle:
            headers["If-None-Match"] = handle.read().strip()
    try:
        with urllib.request.urlopen(urllib.request.Request(url, headers=headers), timeout=timeout) as response:
            text = response.read().decode("utf-8")
            etag = response.headers.get("ETag", "")
    except urllib.error.HTTPError as error:
        if error.code == 304 and os.path.exists(path):  # not modified: the cache is current
            with open(path, encoding="utf-8") as handle:
                return handle.read()
        raise
    except (urllib.error.URLError, OSError):
        if not os.path.exists(path):
            raise
        # The data moves over hours, so an older copy still chooses well. Say so and carry on.
        print(f"warning: could not fetch {url}; using the cached copy", file=sys.stderr)
        with open(path, encoding="utf-8") as handle:
            return handle.read()
    os.makedirs(cache_dir(), exist_ok=True)
    with open(path + ".tmp", "w", encoding="utf-8") as handle:
        handle.write(text)
    os.replace(path + ".tmp", path)
    with open(etag_path, "w", encoding="ascii") as handle:
        handle.write(etag)
    return text


def _parse_row(row):
    """Return one typed torrent, or None when the row is broken."""
    try:
        torrent = {
            "hash": row["btih"].strip().lower(),
            "name": row["display_name"].strip(),
            "size_gb": float(row["data_size_gb"]),
            "seeders": int(row["live_seeders"]),
            "leechers": int(row["live_leechers"]),
            "magnet": row["magnet_link"].strip(),
            "obsolete": row["obsolete"].strip().lower() == "true",
        }
    except (AttributeError, TypeError, ValueError):
        return None
    if len(torrent["hash"]) != 40 or not math.isfinite(torrent["size_gb"]):
        return None
    if not torrent["magnet"].startswith("magnet:?xt=urn:btih:"):
        return None
    return torrent


def parse_rows(text):
    """Validate rows where the data enters: keep typed rows, count the broken ones, fail on a new format."""
    reader = csv.DictReader(io.StringIO(text))
    missing = [column for column in REQUIRED_COLUMNS if column not in (reader.fieldnames or [])]
    if missing:
        raise ValueError(f"the source CSV lacks the columns {missing}, so its format changed")
    torrents, dropped = [], 0
    for row in reader:
        torrent = _parse_row(row)
        if torrent is None:
            dropped += 1
        else:
            torrents.append(torrent)
    if len(torrents) < MIN_ROWS:
        raise ValueError(f"only {len(torrents)} usable rows in the source CSV, expected about 25,000")
    return torrents, dropped


def load(url=DEFAULT_SOURCE_URL, refresh=False):
    """Return (torrents, dropped_count) from the source URL."""
    return parse_rows(load_text(url, refresh))


def install_seed():
    """A stable random seed per install: each volunteer shuffles differently, and the same on every run."""
    path = os.path.join(cache_dir(), "seed")
    os.makedirs(cache_dir(), exist_ok=True)
    try:
        with open(path, encoding="ascii") as handle:
            return int(handle.read().strip())
    except (OSError, ValueError):
        seed = random.SystemRandom().getrandbits(32)
        with open(path, "w", encoding="ascii") as handle:
            handle.write(str(seed))
        return seed


def is_candidate(torrent):
    """Apply the selection rules to one torrent."""
    if torrent["obsolete"] or not MIN_SEEDERS <= torrent["seeders"] <= MAX_SEEDERS:
        return False
    leecher_cap = MAX_LEECHERS_SMALL if torrent["size_gb"] <= SMALL_TORRENT_GB else MAX_LEECHERS
    return torrent["leechers"] <= leecher_cap


def _strata(pool, rng):
    """Group by seeder count and size band, shuffled inside each group."""
    groups = {}
    for torrent in pool:
        size = torrent["size_gb"]
        band = int(math.log2(size)) if size >= 1 else -1
        groups.setdefault((torrent["seeders"], band), []).append(torrent)
    for members in groups.values():
        rng.shuffle(members)
    return groups


def _small_first(groups):
    """Fewest seeders first, then smallest band first."""
    ordered = []
    for key in sorted(groups):
        ordered.extend(groups[key])
    return ordered


def _fill(ordered, budget_gb):
    """Take torrents in the given order while they fit."""
    chosen, used = [], 0.0
    for torrent in ordered:
        if used + torrent["size_gb"] <= budget_gb:
            chosen.append(torrent)
            used += torrent["size_gb"]
    return chosen, used


def _big_first(groups, budget_gb):
    """Take the largest torrents that fit, fewest seeders first, and stop before filling with small ones."""
    chosen, used = [], 0.0
    for key in sorted(groups, key=lambda item: (item[0], -item[1])):
        for torrent in sorted(groups[key], key=lambda item: -item["size_gb"]):
            if budget_gb - used < BIG_MIN_GB:
                return chosen, used
            if used + torrent["size_gb"] <= budget_gb:
                chosen.append(torrent)
                used += torrent["size_gb"]
    return chosen, used


def choose(torrents, budget_gb, mode="balanced", seed=0, exclude=()):
    """Pick torrents that fit the budget. A pure function: same inputs give the same list.

    small: as many torrents as fit. big: the largest ones first.
    balanced: BIG_SHARE of the budget goes to big torrents and the rest to small ones.
    """
    if mode not in MODES:
        raise ValueError(f"mode must be one of {MODES}, got {mode!r}")
    rng = random.Random(seed)
    skipped = set(exclude)
    pool = [t for t in torrents if t["hash"] not in skipped and 0 < t["size_gb"] <= budget_gb
            and is_candidate(t)]
    groups = _strata(pool, rng)
    if mode == "small":
        return _fill(_small_first(groups), budget_gb)
    if mode == "big":
        return _big_first(groups, budget_gb)
    big, used_big = _big_first(groups, budget_gb * BIG_SHARE)
    taken = {t["hash"] for t in big}
    rest = _small_first(_strata([t for t in pool if t["hash"] not in taken], rng))
    small, used_small = _fill(rest, budget_gb - used_big)
    return big + small, used_big + used_small
