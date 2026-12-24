//go:build !faultinject

package main

// wantFaults is geodispatch_server_info's faults label in a build without fault
// injection.
const wantFaults = "none (built without faultinject)"
