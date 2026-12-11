package main

import (
	"flag"
	"fmt"
	"strconv"
	"strings"
	"time"
)

// unitDuration is a length of time typed on the command line or in a config.
// It is time.Duration with one difference: a number with no unit is refused
// with the reason. The flag package's own duration says only "parse error".
type unitDuration struct{ to *time.Duration }

func (d unitDuration) String() string {
	if d.to == nil {
		return "0s"
	}
	return d.to.String()
}

func (d unitDuration) Set(text string) error {
	parsed, err := time.ParseDuration(text)
	if err == nil {
		*d.to = parsed
		return nil
	}
	if _, numErr := strconv.ParseFloat(text, 64); numErr == nil {
		return fmt.Errorf("a time needs a unit: write %ss or %sm, not %s", text, text, text)
	}
	return fmt.Errorf("not a length of time. Write it like 30s, 2m or 1m30s")
}

// durationVar registers a flag that takes a length of time. The help names
// the unit, because the commonest mistake is to leave it off.
func durationVar(fs *flag.FlagSet, to *time.Duration, name string, def time.Duration, usage string) {
	*to = def
	if !strings.HasSuffix(usage, ".") {
		usage += "."
	}
	fs.Var(unitDuration{to}, name, usage+" A `duration` with a unit: 30s, 2m")
}
