import json, os, sys, time, secrets, socket, tempfile, http.client, threading
os.environ["PCLINK_CONFIG_DIR"] = tempfile.mkdtemp()
sys.path.insert(0, os.path.join(os.path.dirname(os.path.abspath(__file__)), ".."))
import pclink_server as S
import logging; logging.basicConfig(level=logging.WARNING)
acts = S.DryRunActions()
app = S.App(acts, port=48821)
S.DISCOVERY_PORT = 48820
S.start_servers(app); time.sleep(0.3)

def req(method, path, body=None, dev=None, ts=None, nonce=None, tamper=False):
    c = http.client.HTTPConnection("127.0.0.1", 48821, timeout=5)
    b = json.dumps(body).encode() if body is not None else b""
    h = {"Content-Type": "application/json"}
    if dev:
        ts = ts or str(int(time.time()*1000)); nonce = nonce or secrets.token_hex(12)
        h.update({"X-Device-Id": dev["device_id"], "X-Timestamp": ts, "X-Nonce": nonce,
                  "X-Signature": S.sign(dev["token"], method, path, ts, nonce, b if not tamper else b+b"x")})
    c.request(method, path, body=b if body is not None else None, headers=h)
    r = c.getresponse(); return r.status, json.loads(r.read())

if S.IS_WINDOWS:
    w = S.WindowsActions()
    print("windows caps S3/AoAc", w.s3, w.modern_standby, "battery", w.battery(), "uptime", w.uptime_s())
print("info", req("GET", "/info"))
print("pair closed", req("POST", "/pair", {"pin": "000000"}))
pin = app.pairing.open()
print("wrong pin", req("POST", "/pair", {"pin": "999999" if pin != "999999" else "111111"}))
st, dev = req("POST", "/pair", {"pin": pin, "device_name": "Test phone"}); print("pair", st, list(dev))
print("pin reuse", req("POST", "/pair", {"pin": pin})[0])
st, s = req("GET", "/status", dev=dev); print("status", st, s["name"], s["macs"], s["battery"])
print("cmd mute", req("POST", "/command", {"action": "mute"}, dev=dev))
print("cmd shutdown", req("POST", "/command", {"action": "shutdown", "delay": 60, "force": True}, dev=dev))
print("bad action", req("POST", "/command", {"action": "rm -rf"}, dev=dev))
print("tampered", req("POST", "/command", {"action": "mute"}, dev=dev, tamper=True))
n = secrets.token_hex(6); ts=str(int(time.time()*1000))
print("first", req("POST", "/command", {"action": "vol_up"}, dev=dev, ts=ts, nonce=n)[0], "replay", req("POST", "/command", {"action": "vol_up"}, dev=dev, ts=ts, nonce=n))
print("old ts", req("GET", "/status", dev=dev, ts=str(int((time.time()-1000)*1000))))
print("unpaired", req("GET", "/status", dev={"device_id": "x", "token": "y"}))
# brute force lockout
app.pairing.open()
for i in range(5): r = req("POST", "/pair", {"pin": "abc"})
print("after 5 wrong", r, req("POST", "/pair", {"pin": app.pairing.pin}))
# discovery
u = socket.socket(socket.AF_INET, socket.SOCK_DGRAM); u.settimeout(2)
u.sendto(b"PCLINK_DISCOVER", ("127.0.0.1", 48820)); print("discovery", u.recvfrom(1024)[0])
print("unpair", req("POST","/unpair",{},dev=dev), "after", req("GET","/status",dev=dev)[0])
time.sleep(1); print("history", acts.history)
S.stop_servers(app)

assert ("mute", 0, False) in acts.history and ("shutdown", 60, True) in acts.history
print("ALL OK")
