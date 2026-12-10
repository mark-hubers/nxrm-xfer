//go:build darwin || linux

package main

import (
	"os"
	"runtime"
	"syscall"
)

// peakRSS is the high-water resident memory of a FINISHED process, in bytes.
//
// Read from the child's own rusage rather than sampled from outside: a
// transfer that briefly buffered a gigabyte between two samples would be
// missed entirely, and missing the spike is the only failure mode that
// matters here.
//
// ru_maxrss IS NOT THE SAME UNIT ON BOTH PLATFORMS. It is BYTES on darwin and
// KILOBYTES on linux. Getting that wrong scales the answer by 1024 - enough to
// turn a 40 MB reading into 40 GB, or to let real buffering pass unnoticed.
// It is converted here, once, so no test has to remember it.
func peakRSS(ps *os.ProcessState) int64 {
	ru, ok := ps.SysUsage().(*syscall.Rusage)
	if !ok || ru == nil {
		return -1
	}
	if runtime.GOOS == "linux" {
		return int64(ru.Maxrss) * 1024
	}
	return int64(ru.Maxrss)
}
