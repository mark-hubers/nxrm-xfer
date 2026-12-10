// Package human formats numbers for people to read.
//
// It exists as its own package so the table, the summary and the debug output
// all use the SAME function. Two places formatting a size slightly differently
// is how a run appears to disagree with itself.
package human

import "fmt"

// unit is 1024, not 1000.
//
// Both conventions are defensible and the choice matters less than being
// consistent: du and most build tooling on these machines use 1024, and the
// summary line has reported 1024-based sizes since the beginning. Switching now
// would make new output incomparable with every log already written.
const unit = 1024

// Size renders a byte count with about three significant figures.
//
// The precision SHRINKS as the number grows, which is how people actually read
// sizes: 5.72 MB is worth two decimals, 878 KB is not, and 48 bytes is just 48
// bytes. A fixed number of decimals gives either uselessly precise large values
// or uselessly vague small ones.
func Size(n int64) string {
	if n < 0 {
		return fmt.Sprintf("%d B", n)
	}
	if n < unit {
		return fmt.Sprintf("%d B", n)
	}
	div, exp := int64(unit), 0
	for v := n / unit; v >= unit && exp < 5; v /= unit {
		div *= unit
		exp++
	}
	v := float64(n) / float64(div)
	suffix := "KMGTPE"[exp]

	switch {
	case v < 10:
		return fmt.Sprintf("%.2f %cB", v, suffix)
	case v < 100:
		return fmt.Sprintf("%.1f %cB", v, suffix)
	default:
		return fmt.Sprintf("%.0f %cB", v, suffix)
	}
}

// SizeExact gives the readable form AND the raw count.
//
// For diagnostics only. A rounded size is what a person wants when scanning,
// and the exact byte count is what they need when comparing against a server
// response or working out why a length check failed. Debug output should not
// make anyone choose.
func SizeExact(n int64) string {
	return fmt.Sprintf("%s (%d bytes)", Size(n), n)
}
