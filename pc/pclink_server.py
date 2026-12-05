#!/usr/bin/env python3
"""
PC Link - laptop companion for the PC Link Android app.

Runs in the Windows system tray and lets a paired phone on the same network
lock, sleep, hibernate, turn the display off/on, shut down, restart and sign
out of this PC, control volume/media, and read battery status.
Waking the PC from sleep is done by the phone itself with a Wake-on-LAN
magic packet (this program reports the MAC addresses during pairing).

Security model
  * A phone must be paired with a 6-digit PIN that is shown on the PC.
    Pairing is only open for 5 minutes after you click "Pair a new phone".
  * Every later request is signed with HMAC-SHA256 using a per-phone secret,
    with a timestamp and a one-time nonce, so commands can't be forged or
    replayed by someone else on the network.

Run:  pythonw pclink_server.py          (tray icon, Windows)
      python  pclink_server.py --console (no tray; prints the PIN)
"""

import argparse
import hashlib
import hmac
import json
import logging
import os
import secrets
import socket
import subprocess
import sys
import threading
import time
import uuid
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer

APP_NAME = "PC Link"
APP_VERSION = "1.0.0"
HTTP_PORT = 47821
DISCOVERY_PORT = 47820
DISCOVERY_MAGIC = b"PCLINK_DISCOVER"
PAIRING_WINDOW_S = 300
MAX_PIN_FAILURES = 5
PIN_LOCKOUT_S = 30
MAX_CLOCK_SKEW_S = 300
MAX_BODY = 64 * 1024

IS_WINDOWS = sys.platform == "win32"
CREATE_NO_WINDOW = 0x08000000

log = logging.getLogger("pclink")


# --------------------------------------------------------------------------- #
# Config / storage
# --------------------------------------------------------------------------- #
def config_dir() -> str:
    override = os.environ.get("PCLINK_CONFIG_DIR")
    if override:
        base = override
    elif IS_WINDOWS:
        base = os.path.join(os.environ.get("APPDATA") or os.path.expanduser("~"), "PCLink")
    else:
        base = os.path.join(os.path.expanduser("~"), ".config", "PCLink")
    os.makedirs(base, exist_ok=True)
    return base


class Config:
    def __init__(self):
        self.path = os.path.join(config_dir(), "config.json")
        self.lock = threading.RLock()
        self.data = {"pc_id": uuid.uuid4().hex, "devices": {}}
        if os.path.exists(self.path):
            try:
                with open(self.path, "r", encoding="utf-8") as f:
                    loaded = json.load(f)
                if isinstance(loaded, dict):
                    self.data.update(loaded)
            except Exception:
                log.exception("Could not read config; starting fresh")
        self.save()

    @property
    def pc_id(self) -> str:
        return self.data["pc_id"]

    @property
    def devices(self) -> dict:
        return self.data.setdefault("devices", {})

    def save(self):
        with self.lock:
            tmp = self.path + ".tmp"
            with open(tmp, "w", encoding="utf-8") as f:
                json.dump(self.data, f, indent=2)
            os.replace(tmp, self.path)

    def add_device(self, name: str) -> tuple:
        with self.lock:
            device_id = uuid.uuid4().hex
            token = secrets.token_hex(32)
            self.devices[device_id] = {
                "name": name[:64] or "Phone",
                "token": token,
                "paired_at": int(time.time()),
                "last_seen": int(time.time()),
            }
            self.save()
            return device_id, token

    def remove(self, device_id: str):
        with self.lock:
            self.devices.pop(device_id, None)
            self.save()

    def remove_all(self):
        with self.lock:
            self.devices.clear()
            self.save()

    def touch(self, device_id: str):
        with self.lock:
            dev = self.devices.get(device_id)
            if dev:
                dev["last_seen"] = int(time.time())


# --------------------------------------------------------------------------- #
# Pairing (PIN) and request authentication
# --------------------------------------------------------------------------- #
class Pairing:
    def __init__(self):
        self.lock = threading.Lock()
        self.pin = None
        self.open_until = 0.0
        self.failures = 0
        self.locked_until = 0.0

    def open(self) -> str:
        with self.lock:
            self.pin = f"{secrets.randbelow(1_000_000):06d}"
            self.open_until = time.time() + PAIRING_WINDOW_S
            self.failures = 0
            return self.pin

    def close(self):
        with self.lock:
            self.pin = None
            self.open_until = 0.0

    def is_open(self) -> bool:
        return self.pin is not None and time.time() < self.open_until

    def check(self, pin: str):
        """Returns (ok, error_message)."""
        with self.lock:
            now = time.time()
            if self.pin is None or now >= self.open_until:
                return False, ("Pairing is off. On the PC, click the PC Link tray icon "
                               "and choose 'Pair a new phone'.")
            if now < self.locked_until:
                return False, "Too many wrong PINs. Wait 30 seconds and try again."
            if hmac.compare_digest(str(pin).strip(), self.pin):
                self.pin = None          # one PIN = one phone
                self.open_until = 0.0
                self.failures = 0
                return True, None
            self.failures += 1
            if self.failures >= MAX_PIN_FAILURES:
                self.failures = 0
                self.locked_until = now + PIN_LOCKOUT_S
                self.pin = None                 # close pairing; user must reopen it
                self.open_until = 0.0
                return False, ("Too many wrong PINs, so pairing was closed. On the PC, choose "
                               "'Pair a new phone' again to get a new PIN.")
            return False, "Wrong PIN."


def sign(token: str, method: str, path: str, ts: str, nonce: str, body: bytes) -> str:
    msg = f"{method}\n{path}\n{ts}\n{nonce}\n".encode("utf-8") + body
    return hmac.new(token.encode("utf-8"), msg, hashlib.sha256).hexdigest()


class NonceCache:
    def __init__(self):
        self.lock = threading.Lock()
        self.seen = {}

    def use(self, nonce: str) -> bool:
        now = time.time()
        with self.lock:
            if len(self.seen) > 5000:
                self.seen = {n: t for n, t in self.seen.items() if now - t < 2 * MAX_CLOCK_SKEW_S}
            if nonce in self.seen:
                return False
            self.seen[nonce] = now
            return True


# --------------------------------------------------------------------------- #
# System information
# --------------------------------------------------------------------------- #
def local_ip() -> str:
    s = socket.socket(socket.AF_INET, socket.SOCK_DGRAM)
    try:
        s.connect(("10.255.255.255", 1))   # no packet is sent
        return s.getsockname()[0]
    except Exception:
        return "127.0.0.1"
    finally:
        s.close()


_mac_cache = {"t": 0.0, "macs": [], "refreshing": False}
_mac_lock = threading.Lock()


def _fallback_mac() -> list:
    node = uuid.getnode()
    return [":".join(f"{(node >> s) & 0xFF:02X}" for s in range(40, -1, -8))]


def _read_macs() -> list:
    macs = []
    if IS_WINDOWS:
        try:
            out = subprocess.run(
                ["powershell", "-NoProfile", "-NonInteractive", "-Command",
                 "Get-NetAdapter -Physical | Select-Object Name,InterfaceDescription,"
                 "MacAddress,Status,MediaType | ConvertTo-Json -Compress"],
                capture_output=True, text=True, timeout=30, creationflags=CREATE_NO_WINDOW,
            ).stdout.strip()
            data = json.loads(out) if out else []
            if isinstance(data, dict):
                data = [data]
            # Adapters that are up first, so the phone tries them first.
            data.sort(key=lambda a: 0 if str(a.get("Status")) == "Up" else 1)
            for a in data:
                mac = str(a.get("MacAddress") or "").replace("-", ":").upper()
                if len(mac) == 17 and mac not in macs:
                    macs.append(mac)
        except Exception:
            log.exception("Could not list network adapters")
    return macs or _fallback_mac()


def refresh_macs():
    """Reads adapter MACs (slow on Windows: starts PowerShell). Runs in background."""
    with _mac_lock:
        if _mac_cache["refreshing"]:
            return
        _mac_cache["refreshing"] = True
    try:
        macs = _read_macs()
        _mac_cache.update(t=time.time(), macs=macs)
        log.info("Network adapters for Wake-on-LAN: %s", ", ".join(macs))
    finally:
        _mac_cache["refreshing"] = False


def mac_addresses() -> list:
    """MACs of the physical network adapters (Ethernet + Wi-Fi) for Wake-on-LAN.
    Never blocks a request: returns the cached list and refreshes it in the background."""
    if time.time() - _mac_cache["t"] > 600:
        threading.Thread(target=refresh_macs, daemon=True).start()
    return _mac_cache["macs"] or _fallback_mac()


# --------------------------------------------------------------------------- #
# Actions
# --------------------------------------------------------------------------- #
class ActionError(Exception):
    pass


class BaseActions:
    """Defines the action list. Subclasses implement the platform part."""

    ACTIONS = (
        "lock", "display_off", "display_on", "sleep", "hibernate",
        "shutdown", "restart", "logoff", "cancel_shutdown",
        "vol_up", "vol_down", "mute", "play_pause", "next", "prev",
    )
    # Actions that make the PC unreachable: reply first, then run.
    DEFERRED = {"sleep", "hibernate", "display_off", "lock", "logoff", "shutdown", "restart"}

    def battery(self):
        return None

    def uptime_s(self) -> int:
        return int(time.monotonic())

    def run(self, action: str, delay: int = 0, force: bool = False) -> str:
        raise NotImplementedError


class DryRunActions(BaseActions):
    """Used on non-Windows systems (for testing): logs instead of acting."""

    def __init__(self):
        self.history = []

    def run(self, action, delay=0, force=False):
        self.history.append((action, delay, force))
        log.info("[dry-run] %s delay=%s force=%s", action, delay, force)
        return f"{action} (dry run)"


class WindowsActions(BaseActions):
    def __init__(self):
        import ctypes
        from ctypes import wintypes
        self.ctypes = ctypes
        self.wt = wintypes
        self.user32 = ctypes.WinDLL("user32", use_last_error=True)
        self.kernel32 = ctypes.WinDLL("kernel32", use_last_error=True)
        self.advapi32 = ctypes.WinDLL("advapi32", use_last_error=True)
        self.powrprof = ctypes.WinDLL("powrprof", use_last_error=True)
        self.kernel32.GetTickCount64.restype = ctypes.c_ulonglong
        self.kernel32.GetCurrentProcess.restype = wintypes.HANDLE
        self.user32.PostMessageW.argtypes = [wintypes.HWND, wintypes.UINT, wintypes.WPARAM, wintypes.LPARAM]
        self.powrprof.SetSuspendState.argtypes = [wintypes.BOOLEAN, wintypes.BOOLEAN, wintypes.BOOLEAN]
        self.powrprof.SetSuspendState.restype = wintypes.BOOLEAN
        self.s3, self.modern_standby = self._sleep_capabilities()
        log.info("Sleep capabilities: S3=%s ModernStandby=%s", self.s3, self.modern_standby)

    # ---- helpers ---------------------------------------------------------
    def _sleep_capabilities(self):
        try:
            buf = self.ctypes.create_string_buffer(256)   # SYSTEM_POWER_CAPABILITIES (76 bytes)
            if self.powrprof.GetPwrCapabilities(buf):
                raw = buf.raw
                return bool(raw[5]), bool(raw[20])        # SystemS3, AoAc
        except Exception:
            log.exception("GetPwrCapabilities failed")
        return True, False

    def _enable_shutdown_privilege(self):
        ctypes, wt = self.ctypes, self.wt

        class LUID(ctypes.Structure):
            _fields_ = [("LowPart", wt.DWORD), ("HighPart", wt.LONG)]

        class LUID_AND_ATTRIBUTES(ctypes.Structure):
            _fields_ = [("Luid", LUID), ("Attributes", wt.DWORD)]

        class TOKEN_PRIVILEGES(ctypes.Structure):
            _fields_ = [("PrivilegeCount", wt.DWORD), ("Privileges", LUID_AND_ATTRIBUTES * 1)]

        adv, k32 = self.advapi32, self.kernel32
        adv.OpenProcessToken.argtypes = [wt.HANDLE, wt.DWORD, ctypes.POINTER(wt.HANDLE)]
        adv.OpenProcessToken.restype = wt.BOOL
        adv.LookupPrivilegeValueW.argtypes = [wt.LPCWSTR, wt.LPCWSTR, ctypes.POINTER(LUID)]
        adv.LookupPrivilegeValueW.restype = wt.BOOL
        adv.AdjustTokenPrivileges.argtypes = [wt.HANDLE, wt.BOOL, ctypes.POINTER(TOKEN_PRIVILEGES),
                                              wt.DWORD, ctypes.c_void_p, ctypes.c_void_p]
        adv.AdjustTokenPrivileges.restype = wt.BOOL
        k32.CloseHandle.argtypes = [wt.HANDLE]

        token = wt.HANDLE()
        if not self.advapi32.OpenProcessToken(self.kernel32.GetCurrentProcess(),
                                              0x0020 | 0x0008, ctypes.byref(token)):
            return
        try:
            luid = LUID()
            if not self.advapi32.LookupPrivilegeValueW(None, "SeShutdownPrivilege", ctypes.byref(luid)):
                return
            tp = TOKEN_PRIVILEGES()
            tp.PrivilegeCount = 1
            tp.Privileges[0].Luid = luid
            tp.Privileges[0].Attributes = 0x00000002   # SE_PRIVILEGE_ENABLED
            self.advapi32.AdjustTokenPrivileges(token, False, ctypes.byref(tp), 0, None, None)
        finally:
            self.kernel32.CloseHandle(token)

    def _key(self, vk: int):
        self.user32.keybd_event(vk, 0, 0, 0)
        self.user32.keybd_event(vk, 0, 0x0002, 0)       # KEYEVENTF_KEYUP

    def _shutdown_exe(self, *args):
        subprocess.run(["shutdown", *args], creationflags=CREATE_NO_WINDOW, check=False)

    def _display_off(self):
        # HWND_BROADCAST, WM_SYSCOMMAND, SC_MONITORPOWER, 2 = off
        self.user32.PostMessageW(0xFFFF, 0x0112, 0xF170, 2)

    def _display_on(self):
        self.kernel32.SetThreadExecutionState(0x80000000 | 0x00000002)  # ES_CONTINUOUS|DISPLAY_REQUIRED
        self.user32.mouse_event(0x0001, 1, 0, 0, 0)     # tiny mouse move wakes the screen
        self.user32.mouse_event(0x0001, -1, 0, 0, 0)
        self.kernel32.SetThreadExecutionState(0x80000000)

    # ---- status ----------------------------------------------------------
    def battery(self):
        ctypes, wt = self.ctypes, self.wt

        class SYSTEM_POWER_STATUS(ctypes.Structure):
            _fields_ = [("ACLineStatus", wt.BYTE), ("BatteryFlag", wt.BYTE),
                        ("BatteryLifePercent", wt.BYTE), ("SystemStatusFlag", wt.BYTE),
                        ("BatteryLifeTime", wt.DWORD), ("BatteryFullLifeTime", wt.DWORD)]

        st = SYSTEM_POWER_STATUS()
        if not self.kernel32.GetSystemPowerStatus(ctypes.byref(st)):
            return None
        if st.BatteryFlag == 128 or st.BatteryLifePercent == 255:
            return None
        return {"percent": int(st.BatteryLifePercent), "charging": st.ACLineStatus == 1}

    def uptime_s(self):
        return int(self.kernel32.GetTickCount64() // 1000)

    # ---- actions ---------------------------------------------------------
    def run(self, action, delay=0, force=False):
        delay = max(0, min(int(delay or 0), 24 * 3600))
        if action == "lock":
            self.user32.LockWorkStation()
            return "Locked"
        if action == "display_off":
            self._display_off()
            return "Display off"
        if action == "display_on":
            self._display_on()
            return "Display on"
        if action == "sleep":
            if self.modern_standby or not self.s3:
                # Modern Standby laptops have no S3 sleep; turning the screen
                # off is how Windows enters standby on them.
                self._display_off()
                return "Sleeping (Modern Standby)"
            self._enable_shutdown_privilege()
            if not self.powrprof.SetSuspendState(False, False, False):
                self._display_off()
                return "Sleep was refused by Windows; turned the display off instead"
            return "Sleeping"
        if action == "hibernate":
            self._shutdown_exe("/h")
            return "Hibernating"
        if action in ("shutdown", "restart"):
            args = ["/s" if action == "shutdown" else "/r", "/t", str(delay)]
            if force:
                args.append("/f")
            if delay:
                args += ["/c", f"{action.title()} requested from PC Link"]
            self._shutdown_exe(*args)
            return f"{action.title()} {'in %ds' % delay if delay else 'now'}"
        if action == "logoff":
            self._shutdown_exe("/l")
            return "Signing out"
        if action == "cancel_shutdown":
            self._shutdown_exe("/a")
            return "Scheduled shutdown/restart cancelled"
        keys = {"vol_up": 0xAF, "vol_down": 0xAE, "mute": 0xAD,
                "play_pause": 0xB3, "next": 0xB0, "prev": 0xB1}
        if action in keys:
            presses = 2 if action in ("vol_up", "vol_down") else 1   # 2 presses = 4%
            for _ in range(presses):
                self._key(keys[action])
            return "OK"
        raise ActionError(f"Unknown action: {action}")


# --------------------------------------------------------------------------- #
# HTTP server
# --------------------------------------------------------------------------- #
class App:
    def __init__(self, actions: BaseActions, notifier=None, port=HTTP_PORT):
        self.config = Config()
        self.pairing = Pairing()
        self.nonces = NonceCache()
        self.actions = actions
        self.notify = notifier or (lambda title, msg: log.info("%s: %s", title, msg))
        self.port = port
        self.pc_name = socket.gethostname()
        self.httpd = None
        self.udp = None


def make_handler(app: App):
    class Handler(BaseHTTPRequestHandler):
        server_version = f"PCLink/{APP_VERSION}"
        protocol_version = "HTTP/1.1"

        def log_message(self, fmt, *args):
            log.debug("%s - %s", self.address_string(), fmt % args)

        # -- helpers --
        def _send(self, code: int, obj: dict):
            body = json.dumps(obj).encode("utf-8")
            self.send_response(code)
            self.send_header("Content-Type", "application/json")
            self.send_header("Content-Length", str(len(body)))
            self.send_header("Connection", "close")
            self.end_headers()
            self.wfile.write(body)
            self.close_connection = True

        def _body(self) -> bytes:
            n = int(self.headers.get("Content-Length") or 0)
            if n > MAX_BODY:
                raise ValueError("Body too large")
            return self.rfile.read(n) if n > 0 else b""

        def _auth(self, body: bytes):
            dev_id = self.headers.get("X-Device-Id", "")
            ts = self.headers.get("X-Timestamp", "")
            nonce = self.headers.get("X-Nonce", "")
            sig = self.headers.get("X-Signature", "")
            dev = app.config.devices.get(dev_id)
            if not dev:
                return None, (401, "This phone is not paired with this PC. Pair it again.")
            try:
                ts_ms = int(ts)
            except ValueError:
                return None, (401, "Bad timestamp")
            if abs(time.time() * 1000 - ts_ms) > MAX_CLOCK_SKEW_S * 1000:
                return None, (401, "Phone and PC clocks differ by more than 5 minutes.")
            if not nonce or len(nonce) > 64:
                return None, (401, "Bad nonce")
            expected = sign(dev["token"], self.command, self.path, ts, nonce, body)
            if not hmac.compare_digest(expected, sig):
                return None, (401, "Bad signature")
            if not app.nonces.use(nonce):
                return None, (401, "Replayed request")
            app.config.touch(dev_id)
            return dev, None

        def _status(self):
            return {
                "name": app.pc_name,
                "id": app.config.pc_id,
                "version": APP_VERSION,
                "ip": local_ip(),
                "battery": app.actions.battery(),
                "uptime_s": app.actions.uptime_s(),
                "macs": mac_addresses(),
                "actions": list(BaseActions.ACTIONS),
            }

        # -- routes --
        def do_GET(self):
            try:
                if self.path == "/info":
                    return self._send(200, {"app": "pclink", "name": app.pc_name,
                                            "id": app.config.pc_id, "version": APP_VERSION,
                                            "pairing_open": app.pairing.is_open()})
                if self.path == "/status":
                    dev, err = self._auth(b"")
                    if err:
                        return self._send(err[0], {"error": err[1]})
                    return self._send(200, self._status())
                self._send(404, {"error": "Not found"})
            except Exception as e:
                log.exception("GET failed")
                self._send(500, {"error": str(e)})

        def do_POST(self):
            try:
                body = self._body()
                if self.path == "/pair":
                    req = json.loads(body or b"{}")
                    ok, msg = app.pairing.check(str(req.get("pin", "")))
                    if not ok:
                        return self._send(403, {"error": msg})
                    name = str(req.get("device_name") or "Phone")
                    dev_id, token = app.config.add_device(name)
                    app.notify(APP_NAME, f"Paired with {name}")
                    return self._send(200, {
                        "device_id": dev_id, "token": token,
                        "pc_id": app.config.pc_id, "pc_name": app.pc_name,
                        "port": app.port, "macs": mac_addresses(),
                    })
                if self.path == "/unpair":
                    dev, err = self._auth(body)
                    if err:
                        return self._send(err[0], {"error": err[1]})
                    app.config.remove(self.headers.get("X-Device-Id", ""))
                    app.notify(APP_NAME, f"{dev['name']} was unpaired")
                    return self._send(200, {"ok": True})
                if self.path == "/command":
                    dev, err = self._auth(body)
                    if err:
                        return self._send(err[0], {"error": err[1]})
                    req = json.loads(body or b"{}")
                    action = str(req.get("action", ""))
                    if action not in BaseActions.ACTIONS:
                        return self._send(400, {"error": f"Unknown action: {action}"})
                    delay = int(req.get("delay") or 0)
                    force = bool(req.get("force"))
                    if action in ("shutdown", "restart", "logoff", "sleep", "hibernate"):
                        app.notify(APP_NAME, f"{action.replace('_', ' ').title()} requested by {dev['name']}")
                    if action in BaseActions.DEFERRED:
                        # Answer first; the PC may be gone a moment later.
                        threading.Timer(0.6, self._run_safely, args=(action, delay, force)).start()
                        return self._send(200, {"ok": True, "message": "Sent"})
                    msg = app.actions.run(action, delay=delay, force=force)
                    return self._send(200, {"ok": True, "message": msg})
                self._send(404, {"error": "Not found"})
            except (ValueError, json.JSONDecodeError) as e:
                self._send(400, {"error": str(e)})
            except ActionError as e:
                self._send(400, {"error": str(e)})
            except Exception as e:
                log.exception("POST failed")
                self._send(500, {"error": str(e)})

        @staticmethod
        def _run_safely(action, delay, force):
            try:
                app.actions.run(action, delay=delay, force=force)
            except Exception:
                log.exception("Action %s failed", action)

    return Handler


def discovery_loop(app: App):
    s = socket.socket(socket.AF_INET, socket.SOCK_DGRAM)
    s.setsockopt(socket.SOL_SOCKET, socket.SO_REUSEADDR, 1)
    s.setsockopt(socket.SOL_SOCKET, socket.SO_BROADCAST, 1)
    s.bind(("", DISCOVERY_PORT))
    app.udp = s
    while True:
        try:
            data, addr = s.recvfrom(1024)
        except OSError:
            if app.udp is None:
                return
            continue
        if data.startswith(DISCOVERY_MAGIC):
            reply = json.dumps({"app": "pclink", "name": app.pc_name, "id": app.config.pc_id,
                                "port": app.port, "version": APP_VERSION}).encode("utf-8")
            try:
                s.sendto(reply, addr)
            except OSError:
                pass


def start_servers(app: App):
    app.httpd = ThreadingHTTPServer(("0.0.0.0", app.port), make_handler(app))
    app.httpd.daemon_threads = True
    threading.Thread(target=app.httpd.serve_forever, name="http", daemon=True).start()
    threading.Thread(target=discovery_loop, args=(app,), name="discovery", daemon=True).start()
    threading.Thread(target=refresh_macs, name="macs", daemon=True).start()
    log.info("Listening on %s:%d (discovery UDP %d)", local_ip(), app.port, DISCOVERY_PORT)


def stop_servers(app: App):
    if app.httpd:
        app.httpd.shutdown()
    if app.udp:
        u, app.udp = app.udp, None
        u.close()


# --------------------------------------------------------------------------- #
# Windows: tray icon, autostart, message boxes
# --------------------------------------------------------------------------- #
RUN_KEY = r"Software\Microsoft\Windows\CurrentVersion\Run"


def autostart_command() -> str:
    if getattr(sys, "frozen", False):
        return f'"{sys.executable}"'
    exe = sys.executable
    pythonw = os.path.join(os.path.dirname(exe), "pythonw.exe")
    if os.path.exists(pythonw):
        exe = pythonw
    return f'"{exe}" "{os.path.abspath(__file__)}"'


def autostart_enabled() -> bool:
    import winreg
    try:
        with winreg.OpenKey(winreg.HKEY_CURRENT_USER, RUN_KEY) as k:
            winreg.QueryValueEx(k, "PCLink")
            return True
    except OSError:
        return False


def set_autostart(enabled: bool):
    import winreg
    with winreg.OpenKey(winreg.HKEY_CURRENT_USER, RUN_KEY, 0, winreg.KEY_SET_VALUE) as k:
        if enabled:
            winreg.SetValueEx(k, "PCLink", 0, winreg.REG_SZ, autostart_command())
        else:
            try:
                winreg.DeleteValue(k, "PCLink")
            except OSError:
                pass


def ensure_start_menu_shortcut():
    """When running as PCLink.exe, keep a 'PC Link' Start menu shortcut pointing at it."""
    if not getattr(sys, "frozen", False):
        return
    exe = sys.executable.replace("'", "''")
    ps = (
        "$p=[Environment]::GetFolderPath('Programs')+'\\PC Link.lnk';"
        "$s=(New-Object -ComObject WScript.Shell).CreateShortcut($p);"
        f"$s.TargetPath='{exe}';$s.WorkingDirectory=[IO.Path]::GetDirectoryName('{exe}');"
        f"$s.IconLocation='{exe},0';$s.Description='Control this laptop from your phone';$s.Save()"
    )
    try:
        subprocess.run(["powershell", "-NoProfile", "-NonInteractive", "-Command", ps],
                       timeout=60, creationflags=CREATE_NO_WINDOW, check=False)
        log.info("Start menu shortcut updated: %s", sys.executable)
    except Exception:
        log.exception("Could not create Start menu shortcut")


def message_box(text: str, title: str = APP_NAME, icon: int = 0x40):
    """Non-blocking, topmost Windows message box."""
    def show():
        import ctypes
        ctypes.windll.user32.MessageBoxW(None, text, title, icon | 0x40000 | 0x10000)
    threading.Thread(target=show, daemon=True).start()


def make_icon_image():
    from PIL import Image, ImageDraw
    img = Image.new("RGBA", (64, 64), (0, 0, 0, 0))
    d = ImageDraw.Draw(img)
    d.rounded_rectangle((8, 10, 56, 42), radius=4, fill=(37, 99, 235, 255))
    d.rectangle((13, 15, 51, 37), fill=(219, 234, 254, 255))
    d.rounded_rectangle((2, 44, 62, 52), radius=3, fill=(30, 64, 175, 255))
    d.ellipse((26, 20, 38, 32), outline=(37, 99, 235, 255), width=3)
    d.line((32, 18, 32, 26), fill=(37, 99, 235, 255), width=3)
    return img


def show_pin(app: App):
    pin = app.pairing.open()
    message_box(
        f"Pairing PIN:   {pin[:3]} {pin[3:]}\n\n"
        f"On your phone, open PC Link → Add a PC → pick \"{app.pc_name}\" "
        f"(or enter {local_ip()}) and type this PIN.\n\n"
        f"The PIN works for 5 minutes and for one phone.",
        f"{APP_NAME} - Pair a new phone")


def run_tray(app: App):
    import pystray
    from pystray import Menu, MenuItem as Item

    icon = pystray.Icon("PCLink", make_icon_image(), APP_NAME)

    def notifier(title, msg):
        try:
            icon.notify(msg, title)
        except Exception:
            pass

    app.notify = notifier

    def on_pair(_icon, _item):
        show_pin(app)

    def on_unpair(_icon, _item):
        app.config.remove_all()
        notifier(APP_NAME, "All phones were removed. Pair again to reconnect.")

    def on_autostart(_icon, _item):
        set_autostart(not autostart_enabled())

    def on_quit(_icon, _item):
        stop_servers(app)
        icon.stop()

    icon.menu = Menu(
        Item(lambda _i: f"{APP_NAME} - {local_ip()}", None, enabled=False),
        Item(lambda _i: f"Paired phones: {len(app.config.devices)}", None, enabled=False),
        Menu.SEPARATOR,
        Item("Pair a new phone (show PIN)", on_pair, default=True),
        Item("Remove all paired phones", on_unpair),
        Item("Start with Windows", on_autostart, checked=lambda _i: autostart_enabled()),
        Menu.SEPARATOR,
        Item("Quit", on_quit),
    )

    def setup(ic):
        ic.visible = True
        if not app.config.devices:
            show_pin(app)

    icon.run(setup=setup)


# --------------------------------------------------------------------------- #
def main():
    parser = argparse.ArgumentParser(description="PC Link companion")
    parser.add_argument("--console", action="store_true", help="run without tray icon")
    parser.add_argument("--port", type=int, default=HTTP_PORT)
    parser.add_argument("--dry-run", action="store_true", help="log actions instead of running them")
    parser.add_argument("--autostart", choices=["on", "off"], help="enable/disable start with Windows")
    args = parser.parse_args()

    logging.basicConfig(
        level=logging.INFO, format="%(asctime)s %(levelname)s %(message)s",
        handlers=[logging.FileHandler(os.path.join(config_dir(), "pclink.log"), encoding="utf-8")]
        + ([logging.StreamHandler()] if sys.stderr else []),
    )

    if args.autostart and IS_WINDOWS:
        set_autostart(args.autostart == "on")
        print(f"Start with Windows: {args.autostart}")
        return

    actions = WindowsActions() if IS_WINDOWS and not args.dry_run else DryRunActions()
    app = App(actions, port=args.port)
    try:
        start_servers(app)
    except OSError as e:
        msg = f"PC Link could not start on port {args.port}. Is it already running?\n\n{e}"
        if IS_WINDOWS and not args.console:
            import ctypes
            ctypes.windll.user32.MessageBoxW(None, msg, APP_NAME, 0x10)
        else:
            print(msg, file=sys.stderr)
        sys.exit(1)

    if IS_WINDOWS and not args.console:
        threading.Thread(target=ensure_start_menu_shortcut, daemon=True).start()
        try:
            if autostart_enabled():
                set_autostart(True)   # keep the path current if the exe was moved
        except OSError:
            pass
        if not app.config.data.get("autostart_initialized"):
            try:
                set_autostart(True)   # first run only: start with Windows by default
            except OSError:
                pass
            app.config.data["autostart_initialized"] = True
            app.config.save()
        run_tray(app)
        return

    pin = app.pairing.open()
    print(f"{APP_NAME} running on {local_ip()}:{app.port}")
    print(f"Pairing PIN (valid 5 min): {pin}")
    try:
        while True:
            time.sleep(1)
    except KeyboardInterrupt:
        stop_servers(app)


if __name__ == "__main__":
    main()
