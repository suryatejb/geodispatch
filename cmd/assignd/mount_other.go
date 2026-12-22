//go:build !linux

package main

import "errors"

// checkLogDir: the replica runs on Linux only (its boot-ID marker needs Linux).
func checkLogDir(string) error { return errors.New("assignd runs on Linux only") }
