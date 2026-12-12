// PC Link - laptop companion for the PC Link Android app (Go version).
//
// Single PCLink.exe for Windows: runs in the system tray and lets a paired
// phone on the same network lock, sleep, hibernate, turn the display off/on,
// shut down, restart and sign out of this PC, control volume/media, and read
// battery status. Waking from sleep is done by the phone with Wake-on-LAN.
//
// Protocol and settings file are identical to pc/pclink_server.py.
package main

import (
	"bytes"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"log"
	"math/big"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"time"
)

const (
	appName         = "PC Link"
	appVersion      = "1.3.0"
	defaultHTTPPort = 47821
	discoveryMagic  = "PCLINK_DISCOVER"
	pairingWindow   = 5 * time.Minute
	maxPinFailures  = 5
	pinLockout      = 30 * time.Second
	maxClockSkewMs  = 5 * 60 * 1000
	maxBody         = 64 * 1024
)

var discoveryPort = 47820

var actionsList = []string{
	"lock", "display_off", "display_on", "sleep", "hibernate",
	"shutdown", "restart", "logoff", "cancel_shutdown",
	"vol_up", "vol_down", "mute", "play_pause", "next", "prev", "unlock",
}

// Actions that make the PC unreachable: reply first, then run.
var deferredActions = map[string]bool{
	"sleep": true, "hibernate": true, "display_off": true, "lock": true,
	"logoff": true, "shutdown": true, "restart": true,
}

func init() {
	// The tray and message loop must stay on the main OS thread.
	runtime.LockOSThread()
}

// Actions is implemented per platform (actions_windows.go / actions_other.go).
type Actions interface {
	Run(action string, delay int, force bool) (string, error)
	Battery() map[string]any
	UptimeS() int64
	MACs() []string
	Describe() string
}

// ---------------------------------------------------------------- helpers

func randomHex(n int) string {
	b := make([]byte, n)
	if _, err := rand.Read(b); err != nil {
		panic(err)
	}
	return hex.EncodeToString(b)
}

func randomPin() string {
	n, err := rand.Int(rand.Reader, big.NewInt(1_000_000))
	if err != nil {
		panic(err)
	}
	return fmt.Sprintf("%06d", n.Int64())
}

func sign(token, method, path, ts, nonce string, body []byte) string {
	m := hmac.New(sha256.New, []byte(token))
	m.Write([]byte(method + "\n" + path + "\n" + ts + "\n" + nonce + "\n"))
	m.Write(body)
	return hex.EncodeToString(m.Sum(nil))
}

func localIP() string {
	c, err := net.Dial("udp4", "10.255.255.255:1") // no packet is sent
	if err != nil {
		return "127.0.0.1"
	}
	defer c.Close()
	return c.LocalAddr().(*net.UDPAddr).IP.String()
}

func configDir() string {
	if d := os.Getenv("PCLINK_CONFIG_DIR"); d != "" {
		os.MkdirAll(d, 0o755)
		return d
	}
	var base string
	if runtime.GOOS == "windows" {
		base = os.Getenv("APPDATA")
		if base == "" {
			base, _ = os.UserHomeDir()
		}
		base = filepath.Join(base, "PCLink")
	} else {
		home, _ := os.UserHomeDir()
		base = filepath.Join(home, ".config", "PCLink")
	}
	os.MkdirAll(base, 0o755)
	return base
}

// ---------------------------------------------------------------- config

type Device struct {
	Name     string `json:"name"`
	Token    string `json:"token"`
	PairedAt int64  `json:"paired_at"`
	LastSeen int64  `json:"last_seen"`
}

type Config struct {
	mu                   sync.Mutex
	path                 string
	PcID                 string             `json:"pc_id"`
	Devices              map[string]*Device `json:"devices"`
	AutostartInitialized bool               `json:"autostart_initialized"`
	RelayURL             string             `json:"relay_url,omitempty"`
	Unlock               *UnlockConfig      `json:"unlock,omitempty"`
}

// UnlockConfig: phone unlock settings. Secret is DPAPI-encrypted (Windows only).
type UnlockConfig struct {
	Secret      string `json:"secret,omitempty"`
	AllowRemote bool   `json:"allow_remote"`
}

func loadConfig() *Config {
	c := &Config{path: filepath.Join(configDir(), "config.json")}
	if data, err := os.ReadFile(c.path); err == nil {
		if err := json.Unmarshal(data, c); err != nil {
			log.Printf("could not read config, starting fresh: %v", err)
		}
	}
	if c.PcID == "" {
		c.PcID = randomHex(16)
	}
	if c.Devices == nil {
		c.Devices = map[string]*Device{}
	}
	c.mu.Lock()
	c.saveLocked()
	c.mu.Unlock()
	return c
}

func (c *Config) saveLocked() {
	data, _ := json.MarshalIndent(c, "", "  ")
	tmp := c.path + ".tmp"
	if err := os.WriteFile(tmp, data, 0o600); err != nil {
		log.Printf("save config: %v", err)
		return
	}
	if err := os.Rename(tmp, c.path); err != nil {
		log.Printf("save config: %v", err)
	}
}

func (c *Config) AddDevice(name string) (string, string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if name == "" {
		name = "Phone"
	}
	if len(name) > 64 {
		name = name[:64]
	}
	id, token := randomHex(16), randomHex(32)
	now := time.Now().Unix()
	c.Devices[id] = &Device{Name: name, Token: token, PairedAt: now, LastSeen: now}
	c.saveLocked()
	return id, token
}

func (c *Config) Get(id string) (Device, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	d, ok := c.Devices[id]
	if !ok {
		return Device{}, false
	}
	return *d, true
}

func (c *Config) Touch(id string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if d, ok := c.Devices[id]; ok {
		d.LastSeen = time.Now().Unix()
	}
}

func (c *Config) Remove(id string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	delete(c.Devices, id)
	c.saveLocked()
}

func (c *Config) RemoveAll() {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.Devices = map[string]*Device{}
	c.saveLocked()
}

func (c *Config) Count() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return len(c.Devices)
}

func (c *Config) MarkAutostartInitialized() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.AutostartInitialized {
		return false
	}
	c.AutostartInitialized = true
	c.saveLocked()
	return true
}

// ---------------------------------------------------------------- pairing

type Pairing struct {
	mu          sync.Mutex
	pin         string
	openUntil   time.Time
	failures    int
	lockedUntil time.Time
}

func (p *Pairing) Open() string {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.pin = randomPin()
	p.openUntil = time.Now().Add(pairingWindow)
	p.failures = 0
	return p.pin
}

func (p *Pairing) IsOpen() bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.pin != "" && time.Now().Before(p.openUntil)
}

func (p *Pairing) Check(pin string) (bool, string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	now := time.Now()
	if p.pin == "" || !now.Before(p.openUntil) {
		return false, "Pairing is off. On the PC, click the PC Link tray icon and choose 'Pair a new phone'."
	}
	if now.Before(p.lockedUntil) {
		return false, "Too many wrong PINs. Wait 30 seconds and try again."
	}
	if subtle.ConstantTimeCompare([]byte(strings.TrimSpace(pin)), []byte(p.pin)) == 1 {
		p.pin, p.openUntil, p.failures = "", time.Time{}, 0 // one PIN = one phone
		return true, ""
	}
	p.failures++
	if p.failures >= maxPinFailures {
		p.failures = 0
		p.lockedUntil = now.Add(pinLockout)
		p.pin, p.openUntil = "", time.Time{}
		return false, "Too many wrong PINs, so pairing was closed. On the PC, choose 'Pair a new phone' again to get a new PIN."
	}
	return false, "Wrong PIN."
}

// ---------------------------------------------------------------- nonces

type NonceCache struct {
	mu   sync.Mutex
	seen map[string]time.Time
}

func (n *NonceCache) Use(nonce string) bool {
	n.mu.Lock()
	defer n.mu.Unlock()
	now := time.Now()
	if n.seen == nil {
		n.seen = map[string]time.Time{}
	}
	if len(n.seen) > 5000 {
		for k, t := range n.seen {
			if now.Sub(t) > 10*time.Minute {
				delete(n.seen, k)
			}
		}
	}
	if _, dup := n.seen[nonce]; dup {
		return false
	}
	n.seen[nonce] = now
	return true
}

// ---------------------------------------------------------------- app / HTTP

type App struct {
	cfg     *Config
	pairing *Pairing
	nonces  *NonceCache
	act     Actions
	port    int
	pcName  string
	notify  func(title, msg string)
	httpSrv *http.Server
	udp     *net.UDPConn
	relay   relayState
	noRelay bool
}

func newApp(act Actions, port int) *App {
	name, _ := os.Hostname()
	return &App{
		cfg:     loadConfig(),
		pairing: &Pairing{},
		nonces:  &NonceCache{},
		act:     act,
		port:    port,
		pcName:  name,
		notify:  func(title, msg string) { log.Printf("%s: %s", title, msg) },
	}
}

func writeJSON(w http.ResponseWriter, code int, v any) {
	body, _ := json.Marshal(v)
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Content-Length", strconv.Itoa(len(body)))
	w.Header().Set("Connection", "close")
	w.WriteHeader(code)
	w.Write(body)
}

func errJSON(w http.ResponseWriter, code int, msg string) {
	writeJSON(w, code, map[string]any{"error": msg})
}

type authError struct {
	code int
	msg  string
}

func (a *App) auth(r *http.Request, body []byte) (string, Device, *authError) {
	devID := r.Header.Get("X-Device-Id")
	ts := r.Header.Get("X-Timestamp")
	nonce := r.Header.Get("X-Nonce")
	sig := r.Header.Get("X-Signature")
	dev, ok := a.cfg.Get(devID)
	if !ok {
		return "", dev, &authError{401, "This phone is not paired with this PC. Pair it again."}
	}
	tsMs, err := strconv.ParseInt(ts, 10, 64)
	if err != nil {
		return "", dev, &authError{401, "Bad timestamp"}
	}
	diff := time.Now().UnixMilli() - tsMs
	if diff < 0 {
		diff = -diff
	}
	if diff > maxClockSkewMs {
		return "", dev, &authError{401, "Phone and PC clocks differ by more than 5 minutes."}
	}
	if nonce == "" || len(nonce) > 64 {
		return "", dev, &authError{401, "Bad nonce"}
	}
	expected := sign(dev.Token, r.Method, r.RequestURI, ts, nonce, body)
	if !hmac.Equal([]byte(expected), []byte(sig)) {
		return "", dev, &authError{401, "Bad signature"}
	}
	if !a.nonces.Use(nonce) {
		return "", dev, &authError{401, "Replayed request"}
	}
	a.cfg.Touch(devID)
	return devID, dev, nil
}

func (a *App) status() map[string]any {
	var battery any
	if b := a.act.Battery(); b != nil {
		battery = b
	}
	return map[string]any{
		"name":      a.pcName,
		"id":        a.cfg.PcID,
		"version":   appVersion,
		"ip":        localIP(),
		"battery":   battery,
		"uptime_s":  a.act.UptimeS(),
		"macs":      a.act.MACs(),
		"actions":   actionsList,
		"relay_url": a.relayBase(),
		"unlock":    a.unlockConfigured() && unlockInstalled(),
	}
}

func readJSONBody(body []byte) (map[string]any, error) {
	req := map[string]any{}
	if len(bytes.TrimSpace(body)) == 0 {
		return req, nil
	}
	if err := json.Unmarshal(body, &req); err != nil {
		return nil, err
	}
	return req, nil
}

func asString(v any) string {
	switch t := v.(type) {
	case nil:
		return ""
	case string:
		return t
	case float64:
		return strconv.FormatFloat(t, 'f', -1, 64)
	default:
		return fmt.Sprint(t)
	}
}

func asInt(v any) int {
	switch t := v.(type) {
	case float64:
		return int(t)
	case string:
		n, _ := strconv.Atoi(t)
		return n
	}
	return 0
}

func asBool(v any) bool {
	b, _ := v.(bool)
	return b
}

func isKnownAction(a string) bool {
	for _, x := range actionsList {
		if x == a {
			return true
		}
	}
	return false
}

func (a *App) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	defer func() {
		if rec := recover(); rec != nil {
			log.Printf("handler panic: %v", rec)
			errJSON(w, 500, fmt.Sprint(rec))
		}
	}()
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, maxBody))
	if err != nil {
		errJSON(w, 400, "Body too large")
		return
	}
	path := r.URL.Path
	switch {
	case r.Method == http.MethodGet && path == "/info":
		writeJSON(w, 200, map[string]any{
			"app": "pclink", "name": a.pcName, "id": a.cfg.PcID,
			"version": appVersion, "pairing_open": a.pairing.IsOpen(),
		})
	case r.Method == http.MethodGet && path == "/status":
		if _, _, ae := a.auth(r, body); ae != nil {
			errJSON(w, ae.code, ae.msg)
			return
		}
		writeJSON(w, 200, a.status())
	case r.Method == http.MethodPost && path == "/pair":
		req, err := readJSONBody(body)
		if err != nil {
			errJSON(w, 400, err.Error())
			return
		}
		if ok, msg := a.pairing.Check(asString(req["pin"])); !ok {
			errJSON(w, 403, msg)
			return
		}
		name := asString(req["device_name"])
		if name == "" {
			name = "Phone"
		}
		devID, token := a.cfg.AddDevice(name)
		go a.notify(appName, "Paired with "+name)
		writeJSON(w, 200, map[string]any{
			"device_id": devID, "token": token, "pc_id": a.cfg.PcID,
			"pc_name": a.pcName, "port": a.port, "macs": a.act.MACs(),
			"relay_url": a.relayBase(),
		})
	case r.Method == http.MethodPost && path == "/unpair":
		devID, dev, ae := a.auth(r, body)
		if ae != nil {
			errJSON(w, ae.code, ae.msg)
			return
		}
		a.cfg.Remove(devID)
		log.Printf("%s was unpaired", dev.Name)
		writeJSON(w, 200, map[string]any{"ok": true})
	case r.Method == http.MethodPost && path == "/command":
		_, dev, ae := a.auth(r, body)
		if ae != nil {
			errJSON(w, ae.code, ae.msg)
			return
		}
		req, err := readJSONBody(body)
		if err != nil {
			errJSON(w, 400, err.Error())
			return
		}
		action := asString(req["action"])
		if !isKnownAction(action) {
			errJSON(w, 400, "Unknown action: "+action)
			return
		}
		delay, force := asInt(req["delay"]), asBool(req["force"])
		viaRelay := r.RemoteAddr == "relay:0"
		log.Printf("%s requested %s (delay=%d force=%v relay=%v)", dev.Name, action, delay, force, viaRelay)
		if action == "unlock" {
			msg, err := a.unlock(viaRelay)
			if err != nil {
				errJSON(w, 400, err.Error())
				return
			}
			writeJSON(w, 200, map[string]any{"ok": true, "message": msg})
			return
		}
		if deferredActions[action] {
			time.AfterFunc(600*time.Millisecond, func() {
				if _, err := a.act.Run(action, delay, force); err != nil {
					log.Printf("action %s failed: %v", action, err)
				}
			})
			writeJSON(w, 200, map[string]any{"ok": true, "message": "Sent"})
			return
		}
		msg, err := a.act.Run(action, delay, force)
		if err != nil {
			errJSON(w, 400, err.Error())
			return
		}
		writeJSON(w, 200, map[string]any{"ok": true, "message": msg})
	default:
		errJSON(w, 404, "Not found")
	}
}

func (a *App) discoveryLoop() {
	buf := make([]byte, 1024)
	for {
		n, addr, err := a.udp.ReadFromUDP(buf)
		if err != nil {
			if errors.Is(err, net.ErrClosed) {
				return
			}
			continue
		}
		if !bytes.HasPrefix(buf[:n], []byte(discoveryMagic)) {
			continue
		}
		reply, _ := json.Marshal(map[string]any{
			"app": "pclink", "name": a.pcName, "id": a.cfg.PcID,
			"port": a.port, "version": appVersion,
		})
		a.udp.WriteToUDP(reply, addr)
	}
}

func (a *App) Start() error {
	ln, err := net.Listen("tcp4", fmt.Sprintf("0.0.0.0:%d", a.port))
	if err != nil {
		return err
	}
	udp, err := net.ListenUDP("udp4", &net.UDPAddr{Port: discoveryPort})
	if err != nil {
		ln.Close()
		return err
	}
	a.udp = udp
	a.httpSrv = &http.Server{Handler: a, ReadHeaderTimeout: 10 * time.Second}
	go a.httpSrv.Serve(ln)
	go a.discoveryLoop()
	if !a.noRelay {
		go a.relayLoop()
	}
	log.Printf("%s %s listening on %s:%d (discovery UDP %d); %s",
		appName, appVersion, localIP(), a.port, discoveryPort, a.act.Describe())
	return nil
}

func (a *App) Stop() {
	if a.httpSrv != nil {
		a.httpSrv.Close()
	}
	if a.udp != nil {
		a.udp.Close()
	}
}

func (a *App) pinMessage(pin string) string {
	return fmt.Sprintf("Pairing PIN:   %s %s\n\n"+
		"On your phone, open PC Link, tap Scan network, pick \"%s\" "+
		"(or enter %s) and type this PIN.\n\n"+
		"The PIN works for 5 minutes and for one phone.", pin[:3], pin[3:], a.pcName, localIP())
}

// ---------------------------------------------------------------- main

func main() {
	console := flag.Bool("console", false, "run without tray icon; print the PIN")
	port := flag.Int("port", defaultHTTPPort, "HTTP port")
	flag.IntVar(&discoveryPort, "discovery-port", discoveryPort, "UDP discovery port")
	dryRun := flag.Bool("dry-run", false, "log actions instead of running them")
	autostart := flag.String("autostart", "", "on/off: start with Windows")
	noRelay := flag.Bool("no-relay", false, "disable access over the internet")
	installUnlockFlag := flag.Bool("install-unlock", false, "install the lock screen tile (admin)")
	uninstallUnlockFlag := flag.Bool("uninstall-unlock", false, "remove the lock screen tile (admin)")
	flag.Parse()

	logFile, err := os.OpenFile(filepath.Join(configDir(), "pclink.log"), os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o644)
	if err == nil {
		if *console {
			log.SetOutput(io.MultiWriter(logFile, os.Stderr))
		} else {
			log.SetOutput(logFile)
		}
	}

	if handleAdminFlags(*installUnlockFlag, *uninstallUnlockFlag) {
		return
	}

	if *autostart != "" {
		if err := setAutostart(*autostart == "on"); err != nil {
			log.Printf("autostart: %v", err)
		}
		return
	}

	var act Actions
	if *dryRun {
		act = &dryRunActions{}
	} else {
		act = newPlatformActions()
	}
	app := newApp(act, *port)
	app.noRelay = *noRelay
	err = app.Start()
	if err != nil && stopOldPythonCompanion() {
		time.Sleep(1500 * time.Millisecond)
		err = app.Start()
	}
	if err != nil {
		msg := fmt.Sprintf("PC Link could not start on port %d. Is it already running "+
			"(check the tray, or quit the older Python version)?\n\n%v", *port, err)
		log.Print(msg)
		if *console {
			fmt.Fprintln(os.Stderr, msg)
		} else {
			messageBoxSync(msg, appName, mbIconError)
		}
		os.Exit(1)
	}

	if *console || !trayAvailable {
		pin := app.pairing.Open()
		fmt.Printf("%s running on %s:%d\n", appName, localIP(), app.port)
		fmt.Printf("Pairing PIN (valid 5 min): %s\n", pin)
		select {}
	}

	// Desktop (tray) mode.
	go ensureStartMenuShortcut()
	if autostartEnabled() {
		setAutostart(true) // keep the path current if the exe moved
	}
	if app.cfg.MarkAutostartInitialized() {
		setAutostart(true) // first run: start with Windows by default
	}
	runTray(app)
}

// dryRunActions logs instead of acting (testing, --dry-run).
type dryRunActions struct {
	mu      sync.Mutex
	History []string
}

func (d *dryRunActions) Run(action string, delay int, force bool) (string, error) {
	d.mu.Lock()
	d.History = append(d.History, fmt.Sprintf("%s/%d/%v", action, delay, force))
	d.mu.Unlock()
	log.Printf("[dry-run] %s delay=%d force=%v", action, delay, force)
	return action + " (dry run)", nil
}
func (d *dryRunActions) Battery() map[string]any { return nil }
func (d *dryRunActions) UptimeS() int64          { return int64(time.Since(startTime).Seconds()) }
func (d *dryRunActions) MACs() []string          { return fallbackMACs() }
func (d *dryRunActions) Describe() string        { return "dry run" }

var startTime = time.Now()

func fallbackMACs() []string {
	ifs, _ := net.Interfaces()
	var out []string
	for _, i := range ifs {
		if len(i.HardwareAddr) == 6 && i.Flags&net.FlagLoopback == 0 {
			out = append(out, strings.ToUpper(i.HardwareAddr.String()))
		}
	}
	return out
}
