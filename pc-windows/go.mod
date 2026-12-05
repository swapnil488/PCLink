module pclink

go 1.24.0

toolchain go1.24.7

require (
	fyne.io/systray v1.12.2
	golang.org/x/sys v0.15.0
)

require github.com/godbus/dbus/v5 v5.1.0 // indirect

replace (
	fyne.io/systray => github.com/fyne-io/systray v1.12.2
	golang.org/x/sys => github.com/golang/sys v0.38.0
)
