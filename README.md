# PC Link

Control your Windows laptop from your Android phone over Wi-Fi: **lock, display off/on, sleep, hibernate, wake up, restart, shut down, sign out**, plus volume and media keys and a live battery/uptime readout.

It has two parts:

| Part | Folder | What it is |
|---|---|---|
| Android app | `android/` | Kotlin + Jetpack Compose app. Finds the laptop on your Wi-Fi, pairs with a PIN, sends commands, and sends Wake-on-LAN packets. |
| Laptop companion | `pc-windows/` (build with `pc-windows/build.sh`) | `PCLink.exe` (Go, no install needed) that sits in the Windows system tray, receives the phone's commands and carries them out. It adds a **PC Link** Start menu entry and starts with Windows. |
| Python companion | `pc/` | Same companion in Python (reference/dev version, plus `setup_windows.ps1`). |

## Download

Ready-to-install files are in [`downloads/`](downloads/): **PCLink.apk** (phone) and **PCLink.exe** (laptop).

## Setup

1. **Laptop:** put `PCLink.exe` somewhere permanent (e.g. `E:\PCLink`). Get it from the latest release, the *Actions* artifacts, or build it: `cd pc-windows && GOOS=windows go build -ldflags "-H windowsgui" -o PCLink.exe .`
2. Run **`setup_windows.bat`** once and click *Yes* on the admin prompt. It:
   - opens the firewall for PC Link (TCP 47821, UDP 47820) on private networks
   - offers to mark your home Wi-Fi as *Private* (Windows blocks it on *Public* networks)
   - enables Wake-on-LAN on your network adapters
   - optionally turns off Fast Startup (only needed to wake the PC from a full shutdown)
3. Run **`PCLink.exe`**. A laptop icon appears in the tray, and the first time it shows a pairing PIN. It also adds itself to *Start with Windows* (you can switch that off from the tray menu).
4. **Phone:** install `PCLink.apk`, open it, tap **Scan network**, tap your laptop and enter the PIN.

To pair another phone later, right-click the tray icon and choose **Pair a new phone (show PIN)**.

## Using it from anywhere (different networks)

At home the phone talks to the laptop directly over Wi-Fi. When they're on different networks (mobile data, college Wi-Fi, etc.) the app switches by itself to an **internet relay**: both the phone and `PCLink.exe` connect out to the free public [ntfy](https://ntfy.sh) server, so nothing needs to be opened on your router.

- Pair once on the same Wi-Fi. After that it works from anywhere.
- Messages are end-to-end encrypted (AES-256-GCM) and signed with your phone's pairing key. The relay only ever sees random topic names and encrypted text, and can't read, fake or replay commands.
- ntfy.sh's free tier allows about **250 messages per day** per network. Each button press or status check over the internet uses one, so the app refreshes the status every 1–2 minutes over the internet (every 3 s at home). Tap ⟳ to refresh right away.
- **Wake up doesn't work over the internet**: a sleeping laptop isn't connected to anything, and Wake-on-LAN packets only travel on the local network. Waking it remotely needs a small always-on device at home (e.g. an ESP32) that forwards the wake signal.
- To use your own ntfy server instead, add `"relay_url": "https://your-server"` to `%APPDATA%\PCLink\config.json`; the phone picks it up automatically.

## Unlock with your phone (fingerprint / face / phone PIN)

**Unlock** in the app signs you in on the laptop's lock screen after you confirm on the phone with your fingerprint, face or the phone's PIN/pattern/password.

Set it up once on the laptop: right-click the PC Link tray icon, choose **Set up phone unlock…**, enter your Windows password (your Microsoft account password if you sign in with one, not your Windows PIN), then click **Yes** on the admin prompt. That adds a small **PC Link** tile to the lock screen.

How it stays safe:
- The Windows password is stored encrypted with Windows DPAPI, so only your Windows account can decrypt it. It never leaves the laptop: the phone only sends a signed "unlock" request.
- The phone asks for your fingerprint, face or phone PIN every time you tap Unlock.
- `PCLink.exe` only hands the password to the real lock screen: the local pipe it uses has to belong to SYSTEM, and only local programs can connect to it. Windows then checks the password as usual.
- By default unlocking only works on the same network (so you're near the laptop). **Allow unlock over the internet** in the tray menu turns on remote unlocking.
- Your normal password and PIN sign-in options stay on the lock screen. **Remove phone unlock** in the tray deletes the saved password and the tile.

The tile is a Windows credential provider (`pc-windows/cp/pclinkcp.c`). It only handles unlocking a locked session: after a restart or sign-out you still sign in normally, because PC Link isn't running yet.

## What each button does on Windows

| Button | How it is done |
|---|---|
| Lock | `LockWorkStation()` |
| Display off / on | `SC_MONITORPOWER` broadcast / a 1-pixel mouse nudge |
| Sleep | `SetSuspendState` (S3 sleep). On *Modern Standby* laptops, which have no S3, it turns the display off, which is how Windows enters standby on them. |
| Hibernate | `shutdown /h` (hibernation must be enabled: `powercfg /h on`) |
| Shut down / Restart | `shutdown /s` or `/r`, now or after 1 min to 1 hour, optionally forcing apps closed. **Cancel scheduled shutdown** runs `shutdown /a`. |
| Sign out | `shutdown /l` |
| Volume / media | Windows media keys |
| Wake up | The **phone** sends a Wake-on-LAN magic packet to the laptop's network adapters (MACs are learned when pairing). |

## About waking the laptop

Once the laptop is asleep, the companion isn't running, so waking it relies on the network card's Wake-on-LAN support:

- **Ethernet:** most reliable. Wake from sleep works once `setup_windows.ps1` has run. To wake from a full shutdown, also enable *Wake on LAN* in the BIOS and turn off Fast Startup.
- **Wi-Fi:** depends on the laptop and its Wi-Fi driver. Many laptops can't wake from S3 sleep over Wi-Fi. On Modern Standby laptops Wi-Fi often stays connected during standby, so the packet usually does wake them.
- The phone must be on the same network as the laptop.

`powercfg /a` (also printed at the end of the setup script) shows which sleep states your laptop supports.

## Security

- Pairing needs the 6-digit PIN shown on the laptop. Pairing is only open for 5 minutes after you ask for a PIN, each PIN works for one phone, and 5 wrong tries close pairing.
- After pairing, every request is signed with HMAC-SHA256 using a secret that is unique to each phone, plus a timestamp and a one-time nonce. Others on the network can't send commands or replay old ones.
- Traffic isn't encrypted (plain HTTP on your LAN), so someone watching the network could see *which* buttons you press, but they can't send commands themselves. Only use it on networks you trust.
- **Forget this PC** in the app (or **Remove all paired phones** in the tray) revokes access.

Settings and the log are in `%APPDATA%\PCLink\`.

## Building

- **GitHub Actions** builds both parts on every push to `main` (download them from the run's *Artifacts*). Pushing a tag like `v1.0.0` publishes a release with `PCLink.apk` and `PCLink-Windows.zip`.
- **Android Studio:** open the `android/` folder and run. The project's signing key (`app/pclink.keystore`) is used for both debug and release, so locally built and CI-built APKs can update each other.
- **Companion from source:** `pc/run_from_source.bat` (needs Python 3.9+), or `python pclink_server.py --console --dry-run` to try it without actually running any commands.

Ports: TCP **47821** (commands), UDP **47820** (discovery).
