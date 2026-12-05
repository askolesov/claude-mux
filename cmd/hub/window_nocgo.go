//go:build !cgo

package main

import (
	"context"

	"github.com/askolesov/claude-mux/internal/hub"
)

// window: a build without cgo has no web view of its own, and desktop is
// nil, so main opens the page in the browser instead and never calls it.
func window(context.Context, string) {}

// desktop: without a window of its own, the page uses the browser's.
func desktop() *hub.Desktop { return nil }
