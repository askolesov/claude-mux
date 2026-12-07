//go:build cgo && !darwin

package main

// nativeMenu: Windows and Linux web views copy and paste without one.
func nativeMenu() {}

// badge: the taskbar has no count to set from here.
func badge(string) {}

// raise: not done here yet; the page's tab is still selected.
func raise() {}
