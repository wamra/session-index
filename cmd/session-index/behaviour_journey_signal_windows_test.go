//go:build windows

package main

import "os"

// signalNamed is the signal a scenario names; the scenarios that send one are
// skipped on Windows, which cannot deliver it to another process.
func signalNamed(string) os.Signal { return os.Interrupt }
