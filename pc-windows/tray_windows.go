//go:build windows

package main

import (
	_ "embed"
	"fmt"
	"log"
	"time"

	"fyne.io/systray"
)

//go:embed icon.ico
var iconICO []byte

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
	systray.AddSeparator()
	mPair := systray.AddMenuItem("Pair a new phone (show PIN)", "")
	mUnpair := systray.AddMenuItem("Remove all paired phones", "")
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
			}
		}
	}()

	if a.cfg.Count() == 0 {
		showPin(a)
	}
}
