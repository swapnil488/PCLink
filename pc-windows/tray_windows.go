//go:build windows

package main

import (
	_ "embed"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"time"

	"fyne.io/systray"
	"golang.org/x/sys/windows"
)

//go:embed icon.ico
var iconICO []byte

//go:embed setup_windows.ps1
var setupPS1 []byte

// runWakeSetup runs the Wake-on-LAN / firewall setup script as administrator
// (Windows shows its normal admin prompt).
func runWakeSetup() {
	path := filepath.Join(configDir(), "setup_windows.ps1")
	if err := os.WriteFile(path, setupPS1, 0o644); err != nil {
		log.Printf("write setup script: %v", err)
		return
	}
	verb, _ := windows.UTF16PtrFromString("runas")
	exe, _ := windows.UTF16PtrFromString("powershell.exe")
	args, _ := windows.UTF16PtrFromString(`-NoProfile -ExecutionPolicy Bypass -File "` + path + `"`)
	if err := windows.ShellExecute(0, verb, exe, args, nil, windows.SW_SHOWNORMAL); err != nil {
		log.Printf("wake setup: %v", err)
	}
}

const trayAvailable = true

func showPin(a *App) {
	pin := a.pairing.Open()
	messageBoxAsync(a.pinMessage(pin), appName+" - Pair a new phone", mbIconInfo)
}

func runTray(a *App) {
	a.notify = func(title, msg string) {
		log.Printf("%s: %s", title, msg)
		messageBoxAsync(msg, title, mbIconInfo)
	}
	systray.Run(func() { onTrayReady(a) }, func() { a.Stop() })
}

func onTrayReady(a *App) {
	systray.SetIcon(iconICO)
	systray.SetTitle(appName)
	systray.SetTooltip(appName + " - control this PC from your phone")

	mInfo := systray.AddMenuItem(fmt.Sprintf("%s - %s", appName, localIP()), "")
	mInfo.Disable()
	mCount := systray.AddMenuItem(fmt.Sprintf("Paired phones: %d", a.cfg.Count()), "")
	mCount.Disable()
	mRelay := systray.AddMenuItem(a.relay.Describe(), "")
	mRelay.Disable()
	systray.AddSeparator()
	mPair := systray.AddMenuItem("Pair a new phone (show PIN)", "")
	mUnpair := systray.AddMenuItem("Remove all paired phones", "")
	systray.AddSeparator()
	unlockTitle := func() string {
		if a.unlockConfigured() && unlockInstalled() {
			return "Phone unlock: on (set up again...)"
		}
		return "Set up phone unlock..."
	}
	mUnlock := systray.AddMenuItem(unlockTitle(), "")
	mUnlockRemove := systray.AddMenuItem("Remove phone unlock", "")
	mUnlockRemote := systray.AddMenuItemCheckbox("Allow unlock over the internet", "", a.allowRemoteUnlock())
	systray.AddSeparator()
	mWake := systray.AddMenuItem("Set up Wake-on-LAN and firewall (admin)...", "")
	mAuto := systray.AddMenuItemCheckbox("Start with Windows", "", autostartEnabled())
	systray.AddSeparator()
	mQuit := systray.AddMenuItem("Quit", "")

	go func() {
		t := time.NewTicker(5 * time.Second)
		defer t.Stop()
		for {
			select {
			case <-mPair.ClickedCh:
				showPin(a)
			case <-mUnpair.ClickedCh:
				a.cfg.RemoveAll()
				mCount.SetTitle("Paired phones: 0")
				messageBoxAsync("All phones were removed. Pair again to reconnect.", appName, mbIconInfo)
			case <-mUnlock.ClickedCh:
				go func() {
					a.setupUnlock()
					mUnlock.SetTitle(unlockTitle())
				}()
			case <-mUnlockRemove.ClickedCh:
				go func() {
					a.removeUnlock()
					mUnlock.SetTitle(unlockTitle())
				}()
			case <-mUnlockRemote.ClickedCh:
				on := !a.allowRemoteUnlock()
				if on && !messageBoxYesNo("Allow unlocking this PC from anywhere over the internet?\n\n"+
					"Anyone who is near this PC when you unlock it remotely could use it.", appName) {
					break
				}
				a.setAllowRemoteUnlock(on)
				if on {
					mUnlockRemote.Check()
				} else {
					mUnlockRemote.Uncheck()
				}
			case <-mWake.ClickedCh:
				runWakeSetup()
			case <-mAuto.ClickedCh:
				on := !autostartEnabled()
				if err := setAutostart(on); err != nil {
					log.Printf("autostart: %v", err)
				}
				if autostartEnabled() {
					mAuto.Check()
				} else {
					mAuto.Uncheck()
				}
			case <-mQuit.ClickedCh:
				systray.Quit()
				return
			case <-t.C:
				mInfo.SetTitle(fmt.Sprintf("%s - %s", appName, localIP()))
				mCount.SetTitle(fmt.Sprintf("Paired phones: %d", a.cfg.Count()))
				mRelay.SetTitle(a.relay.Describe())
			}
		}
	}()

	if a.cfg.Count() == 0 {
		showPin(a)
	}
}
