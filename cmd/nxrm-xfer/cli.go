package main

import (
	"errors"
	"fmt"
	"strings"

	"github.com/mark-hubers/nxrm-xfer/internal/nexus"
	"github.com/mark-hubers/nxrm-xfer/internal/ui"
)

// exitCodeFor maps an error to its code.
func exitCodeFor(err error) int {
	switch {
	case err == nil:
		return exitOK
	case errors.Is(err, errAuthFailed):
		return exitAuth
	case errors.Is(err, errVerifyFailed):
		return exitVerify
	case errors.Is(err, errPartial):
		return exitPartial
	case errors.Is(err, errNotFound):
		return exitNotFound
	case errors.Is(err, errUsage):
		return exitUsage
	case errors.Is(err, nexus.ErrUnauthorised):
		// A 401 or 403 DURING a transfer, not just at credential
		// resolution. Exit 3 is documented as "no credential, or Nexus
		// rejected it", and a rejection mid-run is the second half of that
		// sentence. It used to exit 1, so a script could not tell a bad
		// password from a broken server - which are fixed by different
		// people.
		return exitAuth
	default:
		return exitError
	}
}

// reportToActions writes the same table and summary to the GitHub Actions job
// summary. Inert outside Actions.
func reportToActions(title string, tbl ui.Table, sum ui.Summary) {
	if !inActions() {
		return
	}
	buf := &strings.Builder{}
	tbl.Render(buf)
	buf.WriteString(sum.String())
	ghaSummary(title, buf.String())
}

func say(quiet bool, format string, a ...any) {
	if quiet {
		return
	}
	if !strings.HasSuffix(format, "\n") {
		format += "\n"
	}
	fmt.Printf(format, a...)
}
