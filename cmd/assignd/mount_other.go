//go:build !linux

package main

import "errors"

// notAVolumeRoot: the replica runs on Linux only (its boot-ID marker needs Linux).
func notAVolumeRoot(string) error { return errors.New("assignd runs on Linux only") }
