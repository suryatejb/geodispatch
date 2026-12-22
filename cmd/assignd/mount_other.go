//go:build !linux

package main

import "errors"

// checkDataDirs: the replica runs on Linux only (its boot-ID marker needs Linux).
func checkDataDirs(string, string) error { return errors.New("assignd runs on Linux only") }
