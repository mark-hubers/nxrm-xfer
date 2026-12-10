package main

import (
	"fmt"
	"os"
	"path/filepath"
	"runtime"
)

// Writing a starter config when there is none.
//
// A tool with a config file nobody knows about has a config file nobody uses.
//
// Four guards, each a real failure it avoids:
//
//   - HOME ONLY, never the working directory. findProfileFile looks there
//     first, so writing there is the tempting choice - and it drops a dotfile
//     into whatever git repository somebody is standing in, which then gets
//     committed and read by everyone who clones it.
//   - NEVER IN CI. A runner throws the file away, and several jobs can share
//     one home directory.
//   - ONLY WITH A PERSON PRESENT, to read the line saying it happened.
//   - BEST EFFORT. A read-only home in a container is not a reason to fail a
//     transfer that would otherwise have worked.
//
// An existing file is never rewritten, however broken: replacing settings
// somebody typed because the replacement is "only defaults" is silent and
// destroys work.

// starterConfig is written as-is. Every SETTING is commented out, so creating
// it changes no behaviour. The [default] section header is live because that
// is the section applied when no -Profile is given; it carries no keys.
//
// The Password line is present as a refusal, because somebody will try it.
const starterConfig = `## nxrm-xfer configuration
##
## Created automatically because no config file existed. Every SETTING here is
## commented out, so this file changes nothing until you edit one.
##
## Looked for in this order:
##    $NXRM_XFER_CONF
##    ./.nxrm-xfer.conf        (project settings beat personal ones)
##    ~/.nxrm-xfer.conf        (this file)
##
## A FLAG ON THE COMMAND LINE ALWAYS WINS over anything written here.

[default]

## -- Agent: a free label for THIS machine or job. It reaches Nexus in the
## -- User-Agent, so the server log can say which box a transfer came from
## -- and not just which account.
##
## --   Agent = coral-nightly
## --   Agent = fleet-arm64-pool
## --   Agent = marks-laptop
##
## -- Also settable as NXRM_XFER_AGENT, which is usually easier in CI.
# Agent =

## -- Host: what to say about THIS MACHINE in the server log.
## --
## --   off                  the DEFAULT. Nothing about this machine is sent
## --   auto                 send this machine's real hostname
## --   uip-win-build-01     send that literal text instead
##
## -- There is no CI exception. A build that wants its box named sets
## -- NXRM_XFER_HOST=auto in the workflow, which is one explicit line.
##
## -- Host = auto is IGNORED, with a warning, from a .nxrm-xfer.conf in the
## -- WORKING DIRECTORY, because that file arrives with a git clone and would
## -- turn on hostname reporting for everyone who checks the repository out.
# Host = off

## -- CertWarnDays: warn when the server's TLS certificate expires within this
## -- many days. 10 by default; 0 turns it off. Also NXRM_XFER_CERT_WARN_DAYS.
# CertWarnDays = 10

## -- The Nexus base URL, if you do not want to type -RepoServerUrl.
# RepoServerUrl = https://nexus.example.com/nexus

## -- Default repository.
# RepositoryName =

## -- How many files to transfer at once. 1 is the default; 4 is reasonable
## -- over a fast link.
# Concurrency = 4

## -- The account. A plain name, or a secret reference - the tool resolves
## -- op:// and arn:aws:secretsmanager: itself.
# UserName = arn:aws:secretsmanager:us-east-2:ACCOUNT:secret:NAME

## -- NO PASSWORDS. A Password key here is REFUSED, not ignored. Use UserName
## -- with a secret reference, or the NXRM_XFER_PASSWORD environment variable.

## -- Named sections are profiles, selected with -Profile NAME:
##
## --   [testing]
## --   RepositoryName = raw-hosted
## --   Concurrency    = 4
`

// presentCheck is personPresent behind a variable so a test can pin the
// branch it means, rather than depending on whether go test was run from a
// terminal.
var presentCheck = personPresent

// personPresent reports whether a human is attached to this process.
//
// It opens /dev/tty and does NOT look at stdin, because /dev/null is itself a
// character device - the usual ModeCharDevice test answers "a person is here"
// for `cmd < /dev/null`, which is the cron job the guard exists to exclude.
// /dev/tty is the controlling terminal: it opens when the process has one.
//
// Windows has no /dev/tty and falls back to the weaker stdin test. NUL is
// also a character device, so a scheduled task reading from NUL would be
// mistaken for a person; the CI guard covers the unattended Windows machines
// this tool actually runs on.
func personPresent() bool {
	if runtime.GOOS == "windows" {
		fi, err := os.Stdin.Stat()
		return err == nil && fi.Mode()&os.ModeCharDevice != 0
	}
	f, err := os.OpenFile("/dev/tty", os.O_RDONLY, 0)
	if err != nil {
		return false
	}
	_ = f.Close()
	return true
}

// ensureStarterConfig writes a commented config file when none exists.
//
// It returns nothing: no caller should branch on whether this worked.
func ensureStarterConfig() {
	if findProfileFile() != "" {
		return
	}
	if inActions() || os.Getenv("CI") != "" || os.Getenv("JENKINS_URL") != "" {
		return
	}
	if !presentCheck() {
		return
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return
	}
	path := filepath.Join(home, profileFileName)

	// O_EXCL, not Stat-then-Create: two runs starting at once would both see
	// "no file" and the second would truncate the first.
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return
	}
	if _, err := f.WriteString(starterConfig); err != nil {
		_ = f.Close()
		// A half-written config is worse than none: the parser would read
		// whatever landed and act on it.
		_ = os.Remove(path)
		return
	}
	if err := f.Close(); err != nil {
		_ = os.Remove(path)
		return
	}
	fmt.Fprintf(os.Stderr,
		"   -INFO-   no config found, so one was created: %s\n"+
			"            It is commented out and changes nothing. Set Agent in it\n"+
			"            to name this machine in the Nexus server log.\n", path)
}
