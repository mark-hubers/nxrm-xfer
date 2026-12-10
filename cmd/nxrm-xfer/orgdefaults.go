package main

import (
	"os"
	"strings"
)

// onePasswordAccount is the account an op:// reference is read from for this
// run: NXRM_XFER_OP_ACCOUNT, then the value built in, then none. With none,
// op is given no --account and uses the one it is signed in to.
//
// There is no flag and no config key on purpose. A config file can arrive
// with a git clone, and where a credential is read from is not a thing a
// cloned folder gets to choose.
func onePasswordAccount() string {
	if a := os.Getenv("NXRM_XFER_OP_ACCOUNT"); a != "" {
		return a
	}
	return defaultOnePasswordAccount
}

// Organisation defaults: every value that differs between one company's
// build and another's, in one place.
//
// They are variables, not constants, so a build sets them without a code
// change - the same mechanism defaultServer in main.go has always used:
//
//	go build -ldflags "\
//	  -X main.defaultServer=https://nexus.example.com/nexus \
//	  -X main.defaultUpdateRepo=raw-group-prod \
//	  -X main.defaultUpdatePrefix=/tools/nxrm-xfer \
//	  -X main.exampleRepo=raw-testing-hosted" .
//
// The values below are what a plain `go build` gets: no server, no update
// source, and neutral repository names in the examples. An organisation
// keeps its own values in its build, not in a fork of this code.
var (
	// defaultUpdateRepo and defaultUpdatePrefix are where -SelfUpdate and
	// -CheckUpdate look when nothing else names a source. Empty means this
	// build has no built-in source and the command says so.
	defaultUpdateRepo   = ""
	defaultUpdatePrefix = ""

	// exampleRepo is the repository the printed read and push examples
	// name. A build pointed at a server that keeps the examples/ fixture
	// in that repository prints examples that run as typed.
	exampleRepo = "raw-hosted"

	// exampleDevRepo and exampleProdRepo are the pair the promote example
	// moves a component between.
	exampleDevRepo  = "raw-dev"
	exampleProdRepo = "raw-prod"

	// sourceRepo is where this build's source lives, printed under SEE ALSO.
	sourceRepo = "github.com/mark-hubers/nxrm-xfer"

	// defaultOnePasswordAccount is the 1Password account an op:// reference
	// is read from, as a URL. Empty means name none: op uses the account it
	// is signed in to.
	defaultOnePasswordAccount = ""
)

// opAccountNote finishes the op:// line in -h. Same rule as defaultNote: a
// build with no account must not name one.
func opAccountNote() string {
	if defaultOnePasswordAccount == "" {
		return ""
	}
	return `, signed in to
                                  the ` + strings.TrimPrefix(defaultOnePasswordAccount, "https://") + ` account`
}
