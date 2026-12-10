package main

// The User-Agent this tool sends, and what it is allowed to say.
//
// Nexus records who authenticated, what moved and when. It cannot record WHY,
// because nothing in the request says so. That has to be carried by the
// client, and the User-Agent carries it because Nexus already logs that field
// verbatim - a custom header is invisible until somebody changes the server's
// log format.
//
// Every value is a CLAIM. Nothing verifies it. Useful for working out what
// happened; not an audit record.

import (
	"crypto/rand"
	"encoding/base32"
	"fmt"
	"os"
	"runtime"
	"strings"
)

const (
	agentEnv = "NXRM_XFER_AGENT"
	hostEnv  = "NXRM_XFER_HOST"

	// hostAuto sends the real hostname; hostOff sends nothing. Any other
	// value is used literally, so one setting covers "name this box the way
	// I want" without a second flag to disagree with.
	hostAuto = "auto"
	hostOff  = "off"

	// maxUserAgent bounds the whole string, maxField one value. Jetty and
	// nginx cap request headers, and a header long enough to trip that would
	// fail the transfer for a reason nobody would guess from the error.
	maxUserAgent = 256
	maxField     = 64
)

// provenance is what this run says about itself.
type provenance struct {
	Origin string // "build" or "user"
	Agent  string // operator's label
	Host   string // empty unless asked for
	Repo   string
	Run    string
	ID     string // random per invocation, so one run's requests group in a log
}

// detectProvenance reads the environment. It fills in the kind of run and the
// job, never anything about the machine: see withHost.
//
// CI systems are checked most-specific first, because a GitHub runner also
// sets CI=true and a generic check placed first would discard the run ID.
func detectProvenance() provenance {
	p := provenance{Origin: "user", Agent: os.Getenv(agentEnv), ID: runID()}
	switch {
	case os.Getenv("GITHUB_ACTIONS") == "true":
		p.Origin, p.Repo, p.Run = "build", os.Getenv("GITHUB_REPOSITORY"), os.Getenv("GITHUB_RUN_ID")
	case os.Getenv("JENKINS_URL") != "" || os.Getenv("BUILD_URL") != "":
		p.Origin, p.Repo, p.Run = "build", os.Getenv("JOB_NAME"), os.Getenv("BUILD_NUMBER")
	case os.Getenv("CI") != "":
		p.Origin = "build"
	}
	return p
}

// withAgent applies an explicit label. Empty keeps whatever the environment
// supplied, so -Agent beats NXRM_XFER_AGENT and either beats nothing.
func (p provenance) withAgent(label string) provenance {
	if label != "" {
		p.Agent = label
	}
	return p
}

// withHost applies the Host setting: off, auto, or a literal label.
//
// EMPTY MEANS OFF, unconditionally, CI included. A hostname answers "which
// build box" and nothing useful about a person - the account already said who
// they are - so naming this machine is a choice, not a default. A build that
// wants its box named sets NXRM_XFER_HOST=auto.
func (p provenance) withHost(setting string) provenance {
	switch strings.ToLower(strings.TrimSpace(setting)) {
	case "", hostOff:
		p.Host = ""
	case hostAuto:
		p.Host = hostname()
	default:
		p.Host = setting
	}
	return p
}

// userAgent renders the string, as an RFC 7231 product token plus a comment:
//
//	nxrm-xfer/1.2.0 (linux/amd64; origin=build; agent=coral; repo=x; run=9; id=k7f2qa)
//
// Field names and order are fixed. The value of this string is that somebody
// can grep years of logs for origin=build, and a renamed key splits that
// history in two.
func (p provenance) userAgent(version string) string {
	v := cleanField(version)
	if v == "" {
		v = "dev"
	}

	parts := []string{runtime.GOOS + "/" + runtime.GOARCH}
	add := func(k, val string) {
		if val = cleanField(val); val != "" {
			parts = append(parts, k+"="+val)
		}
	}
	add("origin", p.Origin)
	add("agent", p.Agent) // the one a human chose, so it comes first
	add("host", p.Host)
	add("repo", p.Repo)
	add("run", p.Run)
	add("id", p.ID)

	ua := render(v, parts)
	for len(ua) > maxUserAgent {
		i := longestValue(parts)
		if i < 0 {
			return ua[:maxUserAgent-1] + ")"
		}
		parts[i] = shorten(parts[i])
		ua = render(v, parts)
	}
	return ua
}

func render(version string, parts []string) string {
	return fmt.Sprintf("nxrm-xfer/%s (%s)", version, strings.Join(parts, "; "))
}

// longestValue picks the field to shrink, or -1 when none may be.
//
// The tail is never cut. Cutting it and re-appending ")" produces a string
// that is syntactically perfect and quietly missing whatever was rendered
// last.
func longestValue(parts []string) int {
	best, bestLen := -1, 0
	for i, p := range parts {
		k, val, ok := strings.Cut(p, "=")
		if !ok || k == "origin" || len(val) <= 4 {
			continue
		}
		if len(val) > bestLen {
			best, bestLen = i, len(val)
		}
	}
	return best
}

// shorten removes one character from a field's value and marks it with "~",
// so a reader and a grep can both tell a clipped value from a whole one.
//
// The marker costs a character, so the FIRST shortening removes two.
// Removing one and appending "~" leaves the string exactly as long as it was,
// and the caller's loop then never ends.
func shorten(part string) string {
	k, val, _ := strings.Cut(part, "=")
	base := strings.TrimSuffix(val, "~")
	cut := 1
	if !strings.HasSuffix(val, "~") {
		cut = 2
	}
	if len(base) <= cut {
		return k + "=" + base
	}
	return k + "=" + strings.TrimRight(base[:len(base)-cut], " ") + "~"
}

// cleanField makes one value safe to put in a header and safe to parse back.
//
// Three hazards, and only the first is obvious. Control characters would make
// Go reject the header outright. Parentheses, semicolons and EQUALS SIGNS are
// the structure of the string, so a branch called "fix(push); origin=user"
// would otherwise put the literal text origin=user on a line whose origin is
// build, and a grep would believe it. Length, so one runaway value cannot
// crowd out the rest.
//
// Anything outside printable ASCII goes too: these lines are read with grep
// and awk on a terminal.
func cleanField(s string) string {
	var b strings.Builder
	for _, r := range s {
		switch {
		case r == '(' || r == ')' || r == ';' || r == '=' || r == ',' || r == '\\' || r == '"':
			b.WriteByte('_')
		case r < 0x20 || r > 0x7e:
			// dropped
		default:
			b.WriteRune(r)
		}
	}
	out := strings.TrimSpace(b.String())
	if len(out) > maxField {
		// Marked, like the whole-string pass. This clip happens first, so
		// without a marker here a value arrives as a prefix that reads as a
		// whole name.
		out = strings.TrimRight(out[:maxField-1], " ") + "~"
	}
	return out
}

// runID is six random characters identifying this invocation. A push of fifty
// files is fifty log lines, and this is what ties them together. Random, so it
// says nothing about anybody. A failure omits the field, never fails the run.
func runID() string {
	var b [4]byte
	if _, err := rand.Read(b[:]); err != nil {
		return ""
	}
	enc := base32.StdEncoding.WithPadding(base32.NoPadding)
	return strings.ToLower(enc.EncodeToString(b[:]))[:6]
}

// hostname is the short form; the domain is identical on every line and is
// length spent on nothing. A failure costs one field, never the transfer.
func hostname() string {
	h, err := os.Hostname()
	if err != nil {
		return ""
	}
	if i := strings.Index(h, "."); i > 0 {
		h = h[:i]
	}
	return h
}

// hostSetting resolves what to say about this machine: the flag if given,
// otherwise the environment, otherwise nothing.
func hostSetting(flagValue string) string {
	if flagValue != "" {
		return flagValue
	}
	return os.Getenv(hostEnv)
}
