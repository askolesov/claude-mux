//go:build !darwin && !linux

package backend

// procArgs can't read another process's command line here.
func procArgs(int) []string { return nil }
