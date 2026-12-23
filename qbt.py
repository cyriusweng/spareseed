"""Talk to one qBittorrent over its WebUI API on loopback, and open that WebUI in its settings.

Mechanism only: no selection rules here. The client needs its WebUI enabled and bound to 127.0.0.1.
With localhost authentication off, no secret is needed on this machine.

The settings facts below come from the qBittorrent 5.3.1 source: the main settings file is a flat
INI file of key paths (WebUI/Enabled, WebUI/Port, ...), the desktop build refuses to start its WebUI
without a password hash, and that hash is PBKDF2-HMAC-SHA512 stored as base64(salt):base64(key).
"""

import base64
import hashlib
import json
import os
import secrets
import sys
import urllib.error
import urllib.parse
import urllib.request

DEFAULT_URL = "http://127.0.0.1:7474"
DEFAULT_PORT = 7474
TIMEOUT = 15
STALLED_STATES = ("metaDL", "stalledDL", "error", "missingFiles")

PASSWORD_ALPHABET = "23456789ABCDEFGHIJKLMNPQRSTUVWXYZabcdefghjkmnpqrstuvwxyz"  # qBittorrent's own set
PBKDF2_ITERATIONS = 100000  # with a 16-byte salt and a 64-byte key, as in qBittorrent
PASSWORD_KEY = "Password_PBKDF2"
MANAGED_KEYS = ("Address", "Enabled", "LocalHostAuth", "Port", PASSWORD_KEY)


class QbtError(RuntimeError):
    """The client refused the call or could not be reached; the message names the call.

    status is the HTTP status code, or None when the client could not be reached.
    """

    def __init__(self, message, status=None):
        super().__init__(message)
        self.status = status


def config_path(profile_dir=None, platform=sys.platform):
    """Where qBittorrent keeps its main settings file, or where it keeps it inside a custom profile."""
    if profile_dir:
        name = "qBittorrent.ini" if platform in ("win32", "darwin") else "qBittorrent.conf"
        return os.path.join(profile_dir, "qBittorrent", "config", name)
    if platform == "win32":
        base = os.environ.get("APPDATA", os.path.expanduser("~"))
        return os.path.join(base, "qBittorrent", "qBittorrent.ini")
    if platform == "darwin":
        home = os.path.join(os.path.expanduser("~"), "Library", "Application Support")
        return os.path.join(home, "qBittorrent", "qBittorrent.ini")
    base = os.environ.get("XDG_CONFIG_HOME", os.path.join(os.path.expanduser("~"), ".config"))
    return os.path.join(base, "qBittorrent", "qBittorrent.conf")


def generate_password(length=20):
    """A random WebUI password from the character set qBittorrent itself uses."""
    return "".join(secrets.choice(PASSWORD_ALPHABET) for _ in range(length))


def password_hash(password, salt=None):
    """Hash a password the way qBittorrent stores it: base64(salt):base64(key)."""
    salt = os.urandom(16) if salt is None else salt
    key = hashlib.pbkdf2_hmac("sha512", password.encode(), salt, PBKDF2_ITERATIONS, dklen=64)
    return f"{base64.b64encode(salt).decode()}:{base64.b64encode(key).decode()}"


def _setting_lines(text):
    """Yield (section, key, line) for each line. Keys are lower case; section headers have key None."""
    section = ""
    for line in text.splitlines():
        stripped = line.strip()
        if stripped.startswith("["):
            section = stripped.strip("[]").lower()
            yield section, None, line
            continue
        yield section, stripped.partition("=")[0].strip().lower(), line


def _is_managed(section, key):
    """True for one of our keys, written at the top of the file (WebUI\\Key) or under [WebUI] (Key)."""
    if key is None:
        return False
    managed = tuple(k.lower() for k in MANAGED_KEYS)
    if section == "" and key.startswith("webui\\"):
        return key[6:] in managed
    return section == "webui" and key in managed


def find_stored_hash(text):
    """Return the WebUI password hash already in the settings text, or None when there is none."""
    for section, key, line in _setting_lines(text):
        if key and _is_managed(section, key) and key.endswith(PASSWORD_KEY.lower()):
            return line.partition("=")[2].strip().strip('"')
    return None


def merge_settings(text, port, stored_hash):
    """Return the settings text with our WebUI keys in it, replacing any earlier copy of those keys.

    qBittorrent reads every key as a flat path. Ours appear either at the top of the file
    (WebUI\\Key=...) or under a [WebUI] heading (Key=...). They are written once, right under the
    [WebUI] heading, which is created when the file has none. Every other line stays as it is.
    """
    block = ["Address=127.0.0.1", "Enabled=true", "LocalHostAuth=false", f"Port={port}",
             f'{PASSWORD_KEY}="{stored_hash}"']
    kept, placed = [], False
    for section, key, line in _setting_lines(text):
        if _is_managed(section, key):
            continue
        kept.append(line)
        if section == "webui" and key is None:  # the [WebUI] heading
            kept.extend(block)
            placed = True
    if not placed:
        kept += (["", "[WebUI]"] if kept else ["[WebUI]"]) + block
    return "\n".join(kept).lstrip("\n") + "\n"


def _process_exists(pid):
    if os.name == "nt":
        # shortcut: os.kill(pid, 0) would terminate the process on Windows, so ask the system instead.
        import ctypes
        handle = ctypes.windll.kernel32.OpenProcess(0x1000, False, pid)  # PROCESS_QUERY_LIMITED_INFORMATION
        if not handle:
            return False
        ctypes.windll.kernel32.CloseHandle(handle)
        return True
    try:
        os.kill(pid, 0)
    except ProcessLookupError:
        return False
    except PermissionError:
        return True
    return True


def is_running(settings_path):
    """True while qBittorrent holds the lock file next to its settings. Its first line is the PID."""
    lock = os.path.join(os.path.dirname(settings_path), "lockfile")
    try:
        with open(lock, encoding="ascii") as handle:
            pid = int(handle.readline().strip())
    except (OSError, ValueError):
        return False
    return _process_exists(pid)


class Qbt:
    """One loopback qBittorrent."""

    def __init__(self, base_url=DEFAULT_URL):
        self.api = base_url.rstrip("/") + "/api/v2"

    def _request(self, path, form=None):
        """GET, or POST the form, and return the response text. Errors name the call."""
        data = urllib.parse.urlencode(form).encode() if form is not None else None
        request = urllib.request.Request(self.api + path, data=data, method="POST" if data else "GET")
        try:
            with urllib.request.urlopen(request, timeout=TIMEOUT) as response:
                return response.read().decode("utf-8")
        except urllib.error.HTTPError as error:
            raise QbtError(f"{path} returned HTTP {error.code}", error.code) from error
        except (urllib.error.URLError, OSError) as error:
            raise QbtError(f"{path} failed: {error}") from error

    def _json(self, path, form=None):
        """Return the decoded JSON body. An empty body is a broken call, so it is an error."""
        body = self._request(path, form)
        if not body:
            raise QbtError(f"{path} returned an empty body")
        try:
            return json.loads(body)
        except ValueError as error:
            raise QbtError(f"{path} returned text that is not JSON") from error

    # Every call below answers with an HTTP status only, so _request already raises on a failure.

    def version(self):
        return self._request("/app/version").strip()

    def preferences(self):
        return self._json("/app/preferences")

    def set_preferences(self, prefs):
        self._request("/app/setPreferences", {"json": json.dumps(prefs)})

    def ensure_category(self, name, save_path):
        """Create the category, or when it already exists (409), point it at the save folder."""
        try:
            self._request("/torrents/createCategory", {"category": name, "savePath": save_path})
        except QbtError as error:
            if error.status != 409:
                raise
            self._request("/torrents/editCategory", {"category": name, "savePath": save_path})

    def add(self, magnets, category, tags):
        """Add magnet links at once. Callers confirm by reading the torrent list afterwards.

        autoTMM makes each torrent follow its category, which is where the save folder lives.
        """
        form = {"urls": "\n".join(magnets), "category": category, "tags": tags, "autoTMM": "true"}
        self._request("/torrents/add", form)

    def torrents(self, category):
        query = urllib.parse.urlencode({"category": category})
        return self._json(f"/torrents/info?{query}")
