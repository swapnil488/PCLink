//go:build windows

package main

import (
	"fmt"
	"log"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"sync"
	"syscall"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
	"golang.org/x/sys/windows/registry"
)

const (
	mbIconError = 0x10
	mbIconInfo  = 0x40
	mbTopmost   = 0x40000
	mbSetFg     = 0x10000

	createNoWindow = 0x08000000
	runKey         = `Software\Microsoft\Windows\CurrentVersion\Run`
)

var (
	user32   = windows.NewLazySystemDLL("user32.dll")
	kernel32 = windows.NewLazySystemDLL("kernel32.dll")
	powrprof = windows.NewLazySystemDLL("powrprof.dll")

	procLockWorkStation         = user32.NewProc("LockWorkStation")
	procPostMessageW            = user32.NewProc("PostMessageW")
	procMouseEvent              = user32.NewProc("mouse_event")
	procKeybdEvent              = user32.NewProc("keybd_event")
	procMessageBoxW             = user32.NewProc("MessageBoxW")
	procSetThreadExecutionState = kernel32.NewProc("SetThreadExecutionState")
	procGetTickCount64          = kernel32.NewProc("GetTickCount64")
	procGetSystemPowerStatus    = kernel32.NewProc("GetSystemPowerStatus")
	procSetSuspendState         = powrprof.NewProc("SetSuspendState")
	procGetPwrCapabilities      = powrprof.NewProc("GetPwrCapabilities")
)

// ---------------------------------------------------------------- message boxes

func messageBoxSync(text, title string, flags uint32) {
	t, _ := windows.UTF16PtrFromString(text)
	c, _ := windows.UTF16PtrFromString(title)
	procMessageBoxW.Call(0, uintptr(unsafe.Pointer(t)), uintptr(unsafe.Pointer(c)),
		uintptr(flags|mbTopmost|mbSetFg))
}

func messageBoxAsync(text, title string, flags uint32) {
	go func() {
		runtime.LockOSThread()
		defer runtime.UnlockOSThread()
		messageBoxSync(text, title, flags)
	}()
}

// ---------------------------------------------------------------- autostart / shortcut

func exePath() string {
	p, err := os.Executable()
	if err != nil {
		return ""
	}
	if r, err := filepath.EvalSymlinks(p); err == nil {
		p = r
	}
	return p
}

func autostartEnabled() bool {
	k, err := registry.OpenKey(registry.CURRENT_USER, runKey, registry.QUERY_VALUE)
	if err != nil {
		return false
	}
	defer k.Close()
	_, _, err = k.GetStringValue("PCLink")
	return err == nil
}

func setAutostart(on bool) error {
	k, _, err := registry.CreateKey(registry.CURRENT_USER, runKey, registry.SET_VALUE|registry.QUERY_VALUE)
	if err != nil {
		return err
	}
	defer k.Close()
	if on {
		return k.SetStringValue("PCLink", `"`+exePath()+`"`)
	}
	err = k.DeleteValue("PCLink")
	if err == registry.ErrNotExist {
		return nil
	}
	return err
}

func runHidden(name string, args ...string) error {
	cmd := exec.Command(name, args...)
	cmd.SysProcAttr = &syscall.SysProcAttr{HideWindow: true, CreationFlags: createNoWindow}
	return cmd.Run()
}

// stopOldPythonCompanion stops the earlier Python version of PC Link
// (pythonw pclink_server.py) if it is holding the port. Returns true if it tried.
func stopOldPythonCompanion() bool {
	ps := "$p=Get-CimInstance Win32_Process | Where-Object { $_.CommandLine -like '*pclink_server.py*' };" +
		"if($p){$p | ForEach-Object { Stop-Process -Id $_.ProcessId -Force }; exit 0} else {exit 3}"
	err := runHidden("powershell", "-NoProfile", "-NonInteractive", "-Command", ps)
	if err == nil {
		log.Printf("stopped the old Python version of PC Link")
		return true
	}
	return false
}

// ensureStartMenuShortcut keeps a "PC Link" Start menu shortcut pointing at this exe,
// so Windows search finds the app.
func ensureStartMenuShortcut() {
	exe := exePath()
	if exe == "" {
		return
	}
	icon := filepath.Join(configDir(), "pclink.ico")
	os.WriteFile(icon, iconICO, 0o644)
	q := func(s string) string { return strings.ReplaceAll(s, "'", "''") }
	ps := "$p=[Environment]::GetFolderPath('Programs')+'\\PC Link.lnk';" +
		"$s=(New-Object -ComObject WScript.Shell).CreateShortcut($p);" +
		"$s.TargetPath='" + q(exe) + "';" +
		"$s.WorkingDirectory='" + q(filepath.Dir(exe)) + "';" +
		"$s.IconLocation='" + q(icon) + ",0';" +
		"$s.Description='Control this laptop from your phone';$s.Save()"
	if err := runHidden("powershell", "-NoProfile", "-NonInteractive", "-Command", ps); err != nil {
		log.Printf("start menu shortcut: %v", err)
		return
	}
	log.Printf("start menu shortcut -> %s", exe)
}

// ---------------------------------------------------------------- actions

type winActions struct {
	s3, modernStandby bool
	macMu             sync.Mutex
	macs              []string
	macTime           time.Time
}

func newPlatformActions() Actions {
	a := &winActions{s3: true}
	var buf [256]byte // SYSTEM_POWER_CAPABILITIES is 76 bytes
	if r, _, _ := procGetPwrCapabilities.Call(uintptr(unsafe.Pointer(&buf[0]))); r != 0 {
		a.s3 = buf[5] != 0             // SystemS3
		a.modernStandby = buf[20] != 0 // AoAc
	}
	return a
}

func (a *winActions) Describe() string {
	return fmt.Sprintf("sleep S3=%v modern-standby=%v", a.s3, a.modernStandby)
}

func (a *winActions) UptimeS() int64 {
	r, _, _ := procGetTickCount64.Call()
	return int64(r / 1000)
}

type systemPowerStatus struct {
	ACLineStatus        byte
	BatteryFlag         byte
	BatteryLifePercent  byte
	SystemStatusFlag    byte
	BatteryLifeTime     uint32
	BatteryFullLifeTime uint32
}

func (a *winActions) Battery() map[string]any {
	var st systemPowerStatus
	if r, _, _ := procGetSystemPowerStatus.Call(uintptr(unsafe.Pointer(&st))); r == 0 {
		return nil
	}
	if st.BatteryFlag == 128 || st.BatteryLifePercent == 255 {
		return nil
	}
	return map[string]any{"percent": int(st.BatteryLifePercent), "charging": st.ACLineStatus == 1}
}

var virtualAdapterWords = []string{"virtual", "hyper-v", "vmware", "virtualbox", "vethernet",
	"tap-", "npcap", "loopback", "bluetooth", "wan miniport", "teredo", "wi-fi direct", "vpn", "tunnel"}

// MACs of the physical Ethernet / Wi-Fi adapters (for Wake-on-LAN), connected ones first.
func (a *winActions) MACs() []string {
	a.macMu.Lock()
	defer a.macMu.Unlock()
	if a.macs != nil && time.Since(a.macTime) < 10*time.Minute {
		return a.macs
	}
	type entry struct {
		mac string
		up  bool
	}
	var list []entry
	size := uint32(16 * 1024)
	for i := 0; i < 3; i++ {
		buf := make([]byte, size)
		first := (*windows.IpAdapterAddresses)(unsafe.Pointer(&buf[0]))
		err := windows.GetAdaptersAddresses(windows.AF_UNSPEC, 0, 0, first, &size)
		if err == windows.ERROR_BUFFER_OVERFLOW {
			continue
		}
		if err != nil {
			log.Printf("GetAdaptersAddresses: %v", err)
			break
		}
		for ad := first; ad != nil; ad = ad.Next {
			if ad.PhysicalAddressLength != 6 || (ad.IfType != 6 && ad.IfType != 71) { // ethernet, wifi
				continue
			}
			desc := strings.ToLower(windows.UTF16PtrToString(ad.Description) + " " +
				windows.UTF16PtrToString(ad.FriendlyName))
			skip := false
			for _, w := range virtualAdapterWords {
				if strings.Contains(desc, w) {
					skip = true
					break
				}
			}
			if skip {
				continue
			}
			b := ad.PhysicalAddress[:6]
			mac := fmt.Sprintf("%02X:%02X:%02X:%02X:%02X:%02X", b[0], b[1], b[2], b[3], b[4], b[5])
			list = append(list, entry{mac, ad.OperStatus == windows.IfOperStatusUp})
		}
		break
	}
	sort.SliceStable(list, func(i, j int) bool { return list[i].up && !list[j].up })
	var macs []string
	seen := map[string]bool{}
	for _, e := range list {
		if !seen[e.mac] {
			seen[e.mac] = true
			macs = append(macs, e.mac)
		}
	}
	if len(macs) == 0 {
		macs = fallbackMACs()
	}
	a.macs, a.macTime = macs, time.Now()
	log.Printf("Wake-on-LAN adapters: %s", strings.Join(macs, ", "))
	return macs
}

func enableShutdownPrivilege() {
	var tok windows.Token
	if err := windows.OpenProcessToken(windows.CurrentProcess(),
		windows.TOKEN_ADJUST_PRIVILEGES|windows.TOKEN_QUERY, &tok); err != nil {
		return
	}
	defer tok.Close()
	var luid windows.LUID
	name, _ := windows.UTF16PtrFromString("SeShutdownPrivilege")
	if err := windows.LookupPrivilegeValue(nil, name, &luid); err != nil {
		return
	}
	tp := windows.Tokenprivileges{PrivilegeCount: 1}
	tp.Privileges[0] = windows.LUIDAndAttributes{Luid: luid, Attributes: windows.SE_PRIVILEGE_ENABLED}
	windows.AdjustTokenPrivileges(tok, false, &tp, 0, nil, nil)
}

func displayOff() {
	// HWND_BROADCAST, WM_SYSCOMMAND, SC_MONITORPOWER, 2 = off
	procPostMessageW.Call(0xFFFF, 0x0112, 0xF170, 2)
}

func displayOn() {
	procSetThreadExecutionState.Call(0x80000000 | 0x00000002) // ES_CONTINUOUS | ES_DISPLAY_REQUIRED
	minus1 := int32(-1)
	procMouseEvent.Call(0x0001, 1, 0, 0, 0) // tiny mouse move wakes the screen
	procMouseEvent.Call(0x0001, uintptr(uint32(minus1)), 0, 0, 0)
	procSetThreadExecutionState.Call(0x80000000)
}

func pressKey(vk byte) {
	procKeybdEvent.Call(uintptr(vk), 0, 0, 0)
	procKeybdEvent.Call(uintptr(vk), 0, 0x0002, 0) // KEYEVENTF_KEYUP
}

func (a *winActions) Run(action string, delay int, force bool) (string, error) {
	if delay < 0 {
		delay = 0
	}
	if delay > 24*3600 {
		delay = 24 * 3600
	}
	switch action {
	case "lock":
		procLockWorkStation.Call()
		return "Locked", nil
	case "display_off":
		displayOff()
		return "Display off", nil
	case "display_on":
		displayOn()
		return "Display on", nil
	case "sleep":
		if a.modernStandby || !a.s3 {
			// Modern Standby laptops have no S3 sleep; turning the screen off
			// is how Windows enters standby on them.
			displayOff()
			return "Sleeping (Modern Standby)", nil
		}
		enableShutdownPrivilege()
		if r, _, _ := procSetSuspendState.Call(0, 0, 0); r == 0 {
			displayOff()
			return "Sleep was refused by Windows; turned the display off instead", nil
		}
		return "Sleeping", nil
	case "hibernate":
		return "Hibernating", runHidden("shutdown", "/h")
	case "shutdown", "restart":
		flagArg := "/s"
		if action == "restart" {
			flagArg = "/r"
		}
		args := []string{flagArg, "/t", fmt.Sprint(delay)}
		if force {
			args = append(args, "/f")
		}
		title := strings.ToUpper(action[:1]) + action[1:]
		if delay > 0 {
			args = append(args, "/c", title+" requested from PC Link")
		}
		err := runHidden("shutdown", args...)
		if delay > 0 {
			return fmt.Sprintf("%s in %ds", title, delay), err
		}
		return title + " now", err
	case "logoff":
		return "Signing out", runHidden("shutdown", "/l")
	case "cancel_shutdown":
		runHidden("shutdown", "/a")
		return "Scheduled shutdown/restart cancelled", nil
	}
	keys := map[string]byte{"vol_up": 0xAF, "vol_down": 0xAE, "mute": 0xAD,
		"play_pause": 0xB3, "next": 0xB0, "prev": 0xB1}
	if vk, ok := keys[action]; ok {
		n := 1
		if action == "vol_up" || action == "vol_down" {
			n = 2 // 2 presses = 4%
		}
		for i := 0; i < n; i++ {
			pressKey(vk)
		}
		return "OK", nil
	}
	return "", fmt.Errorf("Unknown action: %s", action)
}
