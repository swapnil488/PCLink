//go:build windows

package main

// Phone unlock: PCLink.exe keeps the Windows password encrypted with DPAPI
// (only this Windows account can decrypt it). When a paired phone sends a
// signed "unlock" command after verifying its owner (fingerprint / face / PIN),
// PCLink.exe hands the credentials to the PC Link credential provider on the
// lock screen through a local named pipe, after checking that the pipe belongs
// to SYSTEM (i.e. really is the lock screen). Windows then verifies them.

import (
	_ "embed"
	"encoding/base64"
	"errors"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"time"
	"unicode/utf16"
	"unsafe"

	"golang.org/x/sys/windows"
	"golang.org/x/sys/windows/registry"
)

//go:embed PCLinkCP.dll
var credentialProviderDLL []byte

const (
	cpCLSID    = "{6F3C2E1A-8B5D-4C7E-9A21-3D4F5B6C7E81}"
	unlockPipe = `\\.\pipe\PCLinkUnlock`
	cpKey      = `SOFTWARE\Microsoft\Windows\CurrentVersion\Authentication\Credential Providers\` + cpCLSID
	clsidKey   = `SOFTWARE\Classes\CLSID\` + cpCLSID
)

var (
	credui   = windows.NewLazySystemDLL("credui.dll")
	shell32  = windows.NewLazySystemDLL("shell32.dll")
	ole32    = windows.NewLazySystemDLL("ole32.dll")
	advapi32 = windows.NewLazySystemDLL("advapi32.dll")

	procCredUIPromptForWindowsCredentialsW = credui.NewProc("CredUIPromptForWindowsCredentialsW")
	procCredUnPackAuthenticationBufferW    = credui.NewProc("CredUnPackAuthenticationBufferW")
	procCredPackAuthenticationBufferW      = credui.NewProc("CredPackAuthenticationBufferW")
	procShellExecuteExW                    = shell32.NewProc("ShellExecuteExW")
	procCoTaskMemFree                      = ole32.NewProc("CoTaskMemFree")
	procLogonUserW                         = advapi32.NewProc("LogonUserW")
)

// ---------------------------------------------------------------- state

func unlockInstalled() bool {
	k, err := registry.OpenKey(registry.LOCAL_MACHINE, cpKey, registry.QUERY_VALUE)
	if err != nil {
		return false
	}
	k.Close()
	return true
}

func (a *App) unlockConfigured() bool {
	a.cfg.mu.Lock()
	defer a.cfg.mu.Unlock()
	return a.cfg.Unlock != nil && a.cfg.Unlock.Secret != ""
}

// ---------------------------------------------------------------- DPAPI

func dpapiProtect(data []byte) (string, error) {
	in := windows.DataBlob{Size: uint32(len(data)), Data: &data[0]}
	var out windows.DataBlob
	desc, _ := windows.UTF16PtrFromString("PC Link phone unlock")
	if err := windows.CryptProtectData(&in, desc, nil, 0, nil, windows.CRYPTPROTECT_UI_FORBIDDEN, &out); err != nil {
		return "", err
	}
	defer windows.LocalFree(windows.Handle(unsafe.Pointer(out.Data)))
	return base64.StdEncoding.EncodeToString(unsafe.Slice(out.Data, out.Size)), nil
}

func dpapiUnprotect(s string) ([]byte, error) {
	data, err := base64.StdEncoding.DecodeString(s)
	if err != nil || len(data) == 0 {
		return nil, errors.New("bad secret")
	}
	in := windows.DataBlob{Size: uint32(len(data)), Data: &data[0]}
	var out windows.DataBlob
	if err := windows.CryptUnprotectData(&in, nil, nil, 0, nil, windows.CRYPTPROTECT_UI_FORBIDDEN, &out); err != nil {
		return nil, err
	}
	defer windows.LocalFree(windows.Handle(unsafe.Pointer(out.Data)))
	src := unsafe.Slice(out.Data, out.Size)
	res := make([]byte, len(src))
	copy(res, src)
	for i := range src {
		src[i] = 0
	}
	return res, nil
}

func zero(b []byte) {
	for i := range b {
		b[i] = 0
	}
}

func zero16(b []uint16) {
	for i := range b {
		b[i] = 0
	}
}

// ---------------------------------------------------------------- setup

type credUIInfo struct {
	CbSize         uint32
	HwndParent     uintptr
	PszMessageText *uint16
	PszCaptionText *uint16
	HbmBanner      uintptr
}

const (
	creduiwinGeneric        = 0x1
	errorCancelled          = 1223
	logon32LogonInteractive = 2
)

// defaultUserName guesses how this account signs in: MicrosoftAccount\email or COMPUTER\user.
func defaultUserName() string {
	if k, err := registry.OpenKey(registry.CURRENT_USER, `Software\Microsoft\IdentityCRL\UserExtendedProperties`,
		registry.ENUMERATE_SUB_KEYS); err == nil {
		names, _ := k.ReadSubKeyNames(-1)
		k.Close()
		for _, n := range names {
			if strings.Contains(n, "@") {
				return `MicrosoftAccount\` + n
			}
		}
	}
	return os.Getenv("USERDOMAIN") + `\` + os.Getenv("USERNAME")
}

// promptCredentials shows the standard Windows credential dialog.
func promptCredentials(userHint string) (user string, pass []uint16, err error) {
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()

	msg, _ := windows.UTF16PtrFromString("Enter the password you use to sign in to Windows " +
		"(your Microsoft account password if you sign in with one - not your PIN). " +
		"It is stored encrypted on this PC and only used to unlock it from your phone.")
	caption, _ := windows.UTF16PtrFromString("PC Link - Set up phone unlock")
	info := credUIInfo{PszMessageText: msg, PszCaptionText: caption}
	info.CbSize = uint32(unsafe.Sizeof(info))

	// Pre-fill the user name.
	var inBuf []byte
	u16, _ := windows.UTF16PtrFromString(userHint)
	empty, _ := windows.UTF16PtrFromString("")
	var inSize uint32
	procCredPackAuthenticationBufferW.Call(0, uintptr(unsafe.Pointer(u16)), uintptr(unsafe.Pointer(empty)), 0,
		uintptr(unsafe.Pointer(&inSize)))
	if inSize > 0 {
		inBuf = make([]byte, inSize)
		if r, _, _ := procCredPackAuthenticationBufferW.Call(0, uintptr(unsafe.Pointer(u16)), uintptr(unsafe.Pointer(empty)),
			uintptr(unsafe.Pointer(&inBuf[0])), uintptr(unsafe.Pointer(&inSize))); r == 0 {
			inBuf = nil
		}
	}

	var authPkg uint32
	var outBuf unsafe.Pointer // allocated by CredUI (CoTaskMemAlloc)
	var outSize uint32
	var save int32
	var inPtr uintptr
	if len(inBuf) > 0 {
		inPtr = uintptr(unsafe.Pointer(&inBuf[0]))
	}
	r, _, _ := procCredUIPromptForWindowsCredentialsW.Call(uintptr(unsafe.Pointer(&info)), 0,
		uintptr(unsafe.Pointer(&authPkg)), inPtr, uintptr(len(inBuf)),
		uintptr(unsafe.Pointer(&outBuf)), uintptr(unsafe.Pointer(&outSize)), uintptr(unsafe.Pointer(&save)), creduiwinGeneric)
	if r == errorCancelled {
		return "", nil, errors.New("cancelled")
	}
	if r != 0 {
		return "", nil, fmt.Errorf("credential dialog failed (%d)", r)
	}
	defer func() {
		zero(unsafe.Slice((*byte)(outBuf), outSize))
		procCoTaskMemFree.Call(uintptr(outBuf))
	}()

	userBuf := make([]uint16, 514)
	domBuf := make([]uint16, 514)
	passBuf := make([]uint16, 514)
	nu, nd, np := uint32(len(userBuf)), uint32(len(domBuf)), uint32(len(passBuf))
	if r, _, e := procCredUnPackAuthenticationBufferW.Call(0, uintptr(outBuf), uintptr(outSize),
		uintptr(unsafe.Pointer(&userBuf[0])), uintptr(unsafe.Pointer(&nu)),
		uintptr(unsafe.Pointer(&domBuf[0])), uintptr(unsafe.Pointer(&nd)),
		uintptr(unsafe.Pointer(&passBuf[0])), uintptr(unsafe.Pointer(&np))); r == 0 {
		zero16(passBuf)
		return "", nil, fmt.Errorf("could not read the credentials: %v", e)
	}
	user = windows.UTF16ToString(userBuf)
	if d := windows.UTF16ToString(domBuf); d != "" && !strings.Contains(user, `\`) {
		user = d + `\` + user
	}
	n := 0
	for n < len(passBuf) && passBuf[n] != 0 {
		n++
	}
	pass = make([]uint16, n)
	copy(pass, passBuf[:n])
	zero16(passBuf)
	return user, pass, nil
}

func splitUser(user string) (domain, name string) {
	if i := strings.Index(user, `\`); i >= 0 {
		return user[:i], user[i+1:]
	}
	if strings.Contains(user, "@") {
		return "MicrosoftAccount", user
	}
	return os.Getenv("COMPUTERNAME"), user
}

// checkPassword asks Windows whether the credentials are valid.
func checkPassword(domain, name string, pass []uint16) bool {
	p := append(append([]uint16{}, pass...), 0)
	defer zero16(p)
	try := func(u, d string) bool {
		up, _ := windows.UTF16PtrFromString(u)
		var dp *uint16
		if d != "" {
			dp, _ = windows.UTF16PtrFromString(d)
		}
		var tok windows.Handle
		r, _, _ := procLogonUserW.Call(uintptr(unsafe.Pointer(up)), uintptr(unsafe.Pointer(dp)),
			uintptr(unsafe.Pointer(&p[0])), logon32LogonInteractive, 0, uintptr(unsafe.Pointer(&tok)))
		if r != 0 {
			windows.CloseHandle(tok)
			return true
		}
		return false
	}
	if strings.EqualFold(domain, "MicrosoftAccount") {
		return try(name, "") || try(name, domain)
	}
	return try(name, domain) || try(name, ".")
}

// encodeSecret: "domain\0user\0password" as UTF-16 bytes.
func encodeSecret(domain, name string, pass []uint16) []byte {
	var u []uint16
	u = append(u, utf16.Encode([]rune(domain))...)
	u = append(u, 0)
	u = append(u, utf16.Encode([]rune(name))...)
	u = append(u, 0)
	u = append(u, pass...)
	u = append(u, 0)
	b := make([]byte, len(u)*2)
	for i, c := range u {
		b[2*i] = byte(c)
		b[2*i+1] = byte(c >> 8)
	}
	zero16(u)
	return b
}

type shellExecuteInfo struct {
	CbSize       uint32
	FMask        uint32
	Hwnd         uintptr
	LpVerb       *uint16
	LpFile       *uint16
	LpParameters *uint16
	LpDirectory  *uint16
	NShow        int32
	HInstApp     uintptr
	LpIDList     uintptr
	LpClass      *uint16
	HkeyClass    uintptr
	DwHotKey     uint32
	HIconMonitor uintptr
	HProcess     windows.Handle
}

// runElevated runs this exe with args as administrator and waits for it.
func runElevated(args string) error {
	verb, _ := windows.UTF16PtrFromString("runas")
	file, _ := windows.UTF16PtrFromString(exePath())
	params, _ := windows.UTF16PtrFromString(args)
	sei := shellExecuteInfo{FMask: 0x40 /* SEE_MASK_NOCLOSEPROCESS */, LpVerb: verb, LpFile: file, LpParameters: params}
	sei.CbSize = uint32(unsafe.Sizeof(sei))
	if r, _, e := procShellExecuteExW.Call(uintptr(unsafe.Pointer(&sei))); r == 0 {
		return e
	}
	if sei.HProcess != 0 {
		windows.WaitForSingleObject(sei.HProcess, 120000)
		var code uint32
		windows.GetExitCodeProcess(sei.HProcess, &code)
		windows.CloseHandle(sei.HProcess)
		if code != 0 {
			return fmt.Errorf("installer exited with code %d", code)
		}
	}
	return nil
}

func (a *App) setupUnlock() {
	user, pass, err := promptCredentials(defaultUserName())
	if err != nil {
		if err.Error() != "cancelled" {
			messageBoxAsync("Phone unlock was not set up: "+err.Error(), appName, mbIconError)
		}
		return
	}
	defer zero16(pass)
	domain, name := splitUser(user)
	if len(pass) == 0 {
		messageBoxAsync("Phone unlock needs your Windows password (a PIN can't be used).", appName, mbIconError)
		return
	}
	if !checkPassword(domain, name, pass) {
		if !messageBoxYesNo("Windows didn't confirm that password for "+domain+`\`+name+".\n\n"+
			"If you sign in with a Microsoft account, use that account's password (not your PIN).\n\n"+
			"Save it anyway?", appName) {
			return
		}
	}
	secret := encodeSecret(domain, name, pass)
	enc, err := dpapiProtect(secret)
	zero(secret)
	if err != nil {
		messageBoxAsync("Could not encrypt the password: "+err.Error(), appName, mbIconError)
		return
	}
	a.cfg.mu.Lock()
	if a.cfg.Unlock == nil {
		a.cfg.Unlock = &UnlockConfig{}
	}
	a.cfg.Unlock.Secret = enc
	a.cfg.saveLocked()
	a.cfg.mu.Unlock()

	if !unlockInstalled() || !cpFileCurrent() {
		if err := runElevated("--install-unlock"); err != nil {
			messageBoxAsync("The password is saved, but the lock screen part couldn't be installed "+
				"(administrator permission is needed): "+err.Error(), appName, mbIconError)
			return
		}
	}
	messageBoxAsync("Phone unlock is ready.\n\nLock the PC (Windows + L), then tap Unlock in the PC Link app "+
		"and confirm with your fingerprint, face or phone PIN.", appName, mbIconInfo)
}

func (a *App) removeUnlock() {
	a.cfg.mu.Lock()
	a.cfg.Unlock = nil
	a.cfg.saveLocked()
	a.cfg.mu.Unlock()
	if unlockInstalled() {
		if err := runElevated("--uninstall-unlock"); err != nil {
			messageBoxAsync("The saved password was deleted, but the lock screen tile couldn't be removed: "+err.Error(),
				appName, mbIconError)
			return
		}
	}
	messageBoxAsync("Phone unlock was removed and the saved password deleted.", appName, mbIconInfo)
}

// ---------------------------------------------------------------- install (runs elevated)

func cpDLLPath() string {
	pf := os.Getenv("ProgramFiles")
	if pf == "" {
		pf = `C:\Program Files`
	}
	return filepath.Join(pf, "PCLink", "PCLinkCP.dll")
}

func cpFileCurrent() bool {
	b, err := os.ReadFile(cpDLLPath())
	return err == nil && string(b) == string(credentialProviderDLL)
}

func installUnlock() error {
	dll := cpDLLPath()
	if err := os.MkdirAll(filepath.Dir(dll), 0o755); err != nil {
		return err
	}
	if !cpFileCurrent() {
		if err := os.WriteFile(dll, credentialProviderDLL, 0o644); err != nil {
			// In use by the lock screen: move it aside, then write the new one.
			old := dll + ".old-" + fmt.Sprint(time.Now().Unix())
			if err2 := os.Rename(dll, old); err2 != nil {
				return err
			}
			if err := os.WriteFile(dll, credentialProviderDLL, 0o644); err != nil {
				return err
			}
		}
	}
	k, _, err := registry.CreateKey(registry.LOCAL_MACHINE, clsidKey, registry.SET_VALUE)
	if err != nil {
		return err
	}
	k.SetStringValue("", "PC Link Credential Provider")
	k.Close()
	k, _, err = registry.CreateKey(registry.LOCAL_MACHINE, clsidKey+`\InprocServer32`, registry.SET_VALUE)
	if err != nil {
		return err
	}
	k.SetStringValue("", dll)
	k.SetStringValue("ThreadingModel", "Apartment")
	k.Close()
	k, _, err = registry.CreateKey(registry.LOCAL_MACHINE, cpKey, registry.SET_VALUE)
	if err != nil {
		return err
	}
	k.SetStringValue("", "PC Link")
	k.Close()
	return nil
}

func uninstallUnlock() error {
	registry.DeleteKey(registry.LOCAL_MACHINE, cpKey)
	registry.DeleteKey(registry.LOCAL_MACHINE, clsidKey+`\InprocServer32`)
	registry.DeleteKey(registry.LOCAL_MACHINE, clsidKey)
	os.Remove(cpDLLPath()) // may be in use until the next lock screen; harmless
	return nil
}

// handleAdminFlags runs the elevated install/uninstall steps. Returns true if it handled one.
func handleAdminFlags(install, uninstall bool) bool {
	var err error
	switch {
	case install:
		err = installUnlock()
	case uninstall:
		err = uninstallUnlock()
	default:
		return false
	}
	if err != nil {
		log.Printf("unlock install/uninstall: %v", err)
		messageBoxSync("PC Link: "+err.Error(), appName, mbIconError)
		os.Exit(1)
	}
	return true
}

// ---------------------------------------------------------------- unlock

func (a *App) unlock(viaRelay bool) (string, error) {
	a.cfg.mu.Lock()
	uc := a.cfg.Unlock
	var secret string
	allowRemote := false
	if uc != nil {
		secret, allowRemote = uc.Secret, uc.AllowRemote
	}
	a.cfg.mu.Unlock()
	if secret == "" || !unlockInstalled() {
		return "", errors.New("Phone unlock isn't set up on this PC. Right-click the PC Link tray icon and choose 'Set up phone unlock'.")
	}
	if viaRelay && !allowRemote {
		return "", errors.New("Unlocking over the internet is turned off. Connect to the same Wi-Fi, or allow it in the PC Link tray menu.")
	}
	name, _ := windows.UTF16PtrFromString(unlockPipe)
	h, err := windows.CreateFile(name, windows.GENERIC_WRITE|windows.READ_CONTROL, 0, nil, windows.OPEN_EXISTING, 0, 0)
	if err != nil {
		if err == windows.ERROR_FILE_NOT_FOUND {
			return "", errors.New("The PC isn't locked (or its lock screen hasn't loaded PC Link yet).")
		}
		return "", fmt.Errorf("Couldn't reach the lock screen: %v", err)
	}
	defer windows.CloseHandle(h)
	// Only hand the password to the real lock screen: the pipe must be owned by SYSTEM.
	sd, err := windows.GetSecurityInfo(h, windows.SE_KERNEL_OBJECT, windows.OWNER_SECURITY_INFORMATION)
	if err != nil {
		return "", fmt.Errorf("Couldn't verify the lock screen: %v", err)
	}
	owner, _, err := sd.Owner()
	if err != nil || owner == nil || !owner.IsWellKnown(windows.WinLocalSystemSid) {
		log.Printf("unlock refused: pipe not owned by SYSTEM")
		return "", errors.New("Refused: the lock screen connection isn't genuine.")
	}
	data, err := dpapiUnprotect(secret)
	if err != nil {
		return "", errors.New("The saved password couldn't be decrypted. Set up phone unlock again.")
	}
	defer zero(data)
	var written uint32
	if err := windows.WriteFile(h, data, &written, nil); err != nil {
		return "", fmt.Errorf("Couldn't send to the lock screen: %v", err)
	}
	go func() { // wake the display once Windows has unlocked
		time.Sleep(1500 * time.Millisecond)
		displayOn()
	}()
	return "Unlocking", nil
}

func (a *App) setAllowRemoteUnlock(on bool) {
	a.cfg.mu.Lock()
	defer a.cfg.mu.Unlock()
	if a.cfg.Unlock == nil {
		a.cfg.Unlock = &UnlockConfig{}
	}
	a.cfg.Unlock.AllowRemote = on
	a.cfg.saveLocked()
}

func (a *App) allowRemoteUnlock() bool {
	a.cfg.mu.Lock()
	defer a.cfg.mu.Unlock()
	return a.cfg.Unlock != nil && a.cfg.Unlock.AllowRemote
}

const (
	mbYesNo = 0x4
	idYes   = 6
)

func messageBoxYesNo(text, title string) bool {
	t, _ := windows.UTF16PtrFromString(text)
	c, _ := windows.UTF16PtrFromString(title)
	r, _, _ := procMessageBoxW.Call(0, uintptr(unsafe.Pointer(t)), uintptr(unsafe.Pointer(c)),
		uintptr(mbYesNo|0x30|mbTopmost|mbSetFg))
	return r == idYes
}
