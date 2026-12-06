//go:build cgo && !darwin

package main

import "unsafe"

// unloadOnClose: WebKitGTK destroys a window's web view with the window,
// and WebView2 its page with its parent window.
func unloadOnClose(unsafe.Pointer) {}
