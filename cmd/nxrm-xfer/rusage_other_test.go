//go:build !darwin && !linux

package main

import "os"

// peakRSS is unavailable here; -1 means "no measurement", and the huge-file
// tests skip the memory assertion rather than inventing a number.
func peakRSS(_ *os.ProcessState) int64 { return -1 }
