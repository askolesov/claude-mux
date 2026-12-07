//go:build cgo

package main

import (
	"context"
	"runtime"
	"sync"

	"github.com/askolesov/claude-mux/internal/hub"
	webview "github.com/webview/webview_go"
)

// The windows are made and run on the main thread, as macOS insists.
func init() { runtime.LockOSThread() }

// mainThread runs functions on the main thread for the page's requests
// (desktop): window sets it as it makes the first window, before any page
// loads, so before a page can ask for anything. newWindow, which opens
// another window, is called only there.
var mainThread struct {
	sync.Mutex
	dispatch  func(func())
	newWindow func()
}

// onMain runs f on the main thread, through the first window's message loop.
func onMain(f func()) {
	mainThread.Lock()
	dispatch := mainThread.dispatch
	mainThread.Unlock()
	if dispatch != nil {
		dispatch(f)
	}
}

// desktop is what the window does for its page, which asks the hub over
// HTTP (hub.Desktop). Nothing is bound into the web view: webview runs a
// bound function's answer as script in the page, and takes calls from any
// frame, a browser tab's page among them, whose call id would land in that
// script. With no binding it runs nothing a frame sends.
func desktop() *hub.Desktop {
	return &hub.Desktop{
		Notify: notify,
		Open:   openLink,
		// The pasteboard is read on the main thread, as AppKit wants.
		Paths: func(from string) []string {
			paths := make(chan []string, 1)
			onMain(func() { paths <- filePaths(from) })
			return <-paths
		},
		Badge:     func(label string) { onMain(func() { badge(label) }) },
		NewWindow: func() { onMain(func() { mainThread.newWindow() }) },
		Raise:     func() { onMain(raise) },
	}
}

// window shows the page in a window of its own, the system's web view, and
// in any more the page opens (New window, ⌘N), until the last is closed or
// ctx ends.
func window(ctx context.Context, url string) {
	// Everything here runs on the main thread: the first open below, and
	// every later one through Dispatch, which runs it on the main thread's
	// message loop. So no locks; the hazard is re-entry, not threads.
	var all []webview.WebView
	// Making a window waits for its web view inside a message loop of its
	// own, which runs dispatched calls too: a New window handled there would
	// start a web view inside another's setup. So a call while one is being
	// made only counts itself (queued), and the outer call makes it once the
	// window before is done.
	making, queued := false, 0
	var open, make1 func()
	open = func() {
		if making {
			queued++
			return
		}
		making = true
		for make1(); queued > 0; queued-- {
			make1()
		}
		making = false
	}
	make1 = func() {
		w := webview.New(false)
		if len(all) == 0 {
			mainThread.Lock()
			mainThread.dispatch, mainThread.newWindow = w.Dispatch, open
			mainThread.Unlock()
		}
		all = append(all, w)
		unloadOnClose(w.Window())
		w.SetTitle("claude-mux")
		w.SetSize(1400, 900, webview.HintNone)
		w.Navigate(url)
	}
	open()
	nativeMenu()
	first := all[0]
	closed := make(chan struct{})
	defer close(closed)
	go func() {
		select {
		case <-ctx.Done():
			first.Dispatch(first.Terminate)
		case <-closed:
		}
	}()
	// Returns once the last window is closed, or on Quit or Terminate.
	first.Run()
	for _, w := range all {
		w.Destroy()
	}
}
