//go:build !windows

package main

import (
	"fmt"
	"os"
)

const trayAvailable = false

const (
	mbIconError = 0x10
	mbIconInfo  = 0x40
)

func newPlatformActions() Actions                      { return &dryRunActions{} }
func setAutostart(bool) error                          { return nil }
func autostartEnabled() bool                           { return false }
func ensureStartMenuShortcut()                         {}
func runTray(a *App)                                   {}
func messageBoxSync(text, title string, flags uint32)  { fmt.Fprintln(os.Stderr, title+": "+text) }
func messageBoxAsync(text, title string, flags uint32) { messageBoxSync(text, title, flags) }

func stopOldPythonCompanion() bool { return false }

func unlockInstalled() bool                         { return false }
func handleAdminFlags(install, uninstall bool) bool { return false }
func (a *App) unlockConfigured() bool               { return false }
func (a *App) unlock(viaRelay bool) (string, error) {
	return "", fmt.Errorf("Phone unlock is only available on Windows.")
}
