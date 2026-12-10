package main

import (
	"fmt"
	"os"
	"runtime/debug"
	"sync"

	"github.com/mark-hubers/nxrm-xfer/internal/xfer"
)

// runTransfers applies fn to each index below n, with at most workers running
// at once, and returns the outcomes in index order.
//
// # WHY THIS IS NOT THE GENERIC HELPER ANY MORE
//
// It used to be generic over any result type, which meant the recover could not
// build a failure - it had no idea what one looked like. So a panicking worker
// left its slot at the zero value, and the caller's zero value was
// {err: nil, every boolean false}, which read as a completed transfer. Nothing
// was uploaded, nothing was counted, and the process exited 0.
//
// Knowing the result type is what lets the recover write a real failure. That
// is a better trade than generality for two call sites.
//
// Results are collected BY INDEX so the table is reproducible between runs, and
// the summary is accumulated afterwards on one goroutine so the counters need
// no locking. That ordering is a promise to the reader comparing two runs, so
// it is asserted with more than one worker rather than assumed.
//
// name describes item i for a failure message, so a panic can still say WHICH
// file it happened on. Without it the debug line named ".", because
// filepath.Base("") is "." and the closure that would have filled the path in
// never ran.
func runTransfers(n, workers int, name func(i int) string,
	fn func(i int) xfer.Outcome) []xfer.Outcome {
	out := make([]xfer.Outcome, n)
	if n == 0 {
		return out
	}
	if workers < 1 {
		workers = 1
	}
	if workers > n {
		workers = n
	}

	jobs := make(chan int)
	var wg sync.WaitGroup
	for w := 0; w < workers; w++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := range jobs {
				runOne(out, i, name, fn)
			}
		}()
	}
	for i := 0; i < n; i++ {
		jobs <- i
	}
	close(jobs)
	wg.Wait()
	return out
}

// runOne executes one transfer and guarantees its slot is filled.
//
// A panic in one file must not take down the process and lose every other
// result - but it must also never be mistaken for success. The recover writes
// an explicit failure carrying the panic and the stack, so the run fails, the
// exit code reflects it, and the summary counts it.
//
// The stack goes to STDERR, not stdout, because stdout is the results stream.
func runOne(out []xfer.Outcome, i int, name func(int) string,
	fn func(int) xfer.Outcome) {
	defer func() {
		if r := recover(); r != nil {
			fmt.Fprintf(os.Stderr,
				"   -ERROR-  panic while transferring %s: %v\n%s\n",
				name(i), r, debug.Stack())
			out[i] = xfer.Failedf(name(i),
				fmt.Errorf("panic while transferring %s: %v", name(i), r))
		}
	}()
	out[i] = fn(i)
}
