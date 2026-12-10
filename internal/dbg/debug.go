// Package dbg is the diagnostic output, in two levels.
//
// The convention follows the PowerShell tools so a person reading either sees
// the same shapes:
//
//	-d-    what it is about to do, and why it decided something
//	-d2-   the values, the URLs, and the raw bodies that came back
//
// Two levels because they answer different questions. -d- answers "what is it
// doing", which is what you want when a run behaves oddly. -d2- answers "what
// exactly did it see", which is what you want when the answer is wrong and you
// no longer trust your own assumptions.
//
// # EVERYTHING GOES TO STDERR
//
// The PowerShell writes debug with write-host, which lands on stdout. That
// means redirecting a run to a file mixes diagnosis into the results. Here the
// table and the summary are stdout, diagnosis is stderr, so:
//
//	nxrm-xfer pull ... -Debug2 2>debug.log
//
// keeps the readable output readable and the diagnosis complete.
//
// # A CREDENTIAL IS NEVER WRITTEN HERE
//
// Not truncated, not masked, not a prefix - never passed in at all. A debug log
// outlives the run that made it and gets pasted into tickets.
package dbg

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"net/url"
	"os"
	"runtime"
	"strings"
	"time"

	"github.com/mark-hubers/nxrm-xfer/internal/human"
)

// Level controls how much is written.
type Level int

const (
	Off    Level = iota
	Flow         // -Debug1
	Values       // -Debug2
)

// Writer emits diagnostics at a level.
type Writer struct {
	Level Level
	Out   io.Writer // defaults to stderr
}

// New builds a writer from the two flags. Debug2 implies Debug1: asking for
// detail and then not seeing the flow around it is not useful.
func New(debug1, debug2 bool) *Writer {
	switch {
	case debug2:
		return &Writer{Level: Values, Out: os.Stderr}
	case debug1:
		return &Writer{Level: Flow, Out: os.Stderr}
	default:
		return &Writer{Level: Off, Out: os.Stderr}
	}
}

func (w *Writer) out() io.Writer {
	if w == nil || w.Out == nil {
		return os.Stderr
	}
	return w.Out
}

func (w *Writer) enabled(l Level) bool { return w != nil && w.Level >= l }

// D1 narrates flow. indent nests a sub-step under the line above it, which is
// how the PowerShell shows that one thing happened inside another.
func (w *Writer) D1(indent int, format string, a ...any) {
	if !w.enabled(Flow) {
		return
	}
	fmt.Fprintf(w.out(), "-d- %s%s\n", strings.Repeat("  ", indent), fmt.Sprintf(format, a...))
}

// D2 shows a value.
func (w *Writer) D2(format string, a ...any) {
	if !w.enabled(Values) {
		return
	}
	fmt.Fprintf(w.out(), "-d2- %s\n", fmt.Sprintf(format, a...))
}

// fieldWidth keeps the = signs in a column. Aligned values are scannable;
// ragged ones have to be read one at a time.
const fieldWidth = 20

// Field prints an aligned name and value at -d- level. Used for the settings
// dump at the start of a run, so a bug report carries what it was actually
// asked to do rather than what someone remembers typing.
func (w *Writer) Field(name string, value any) {
	if !w.enabled(Flow) {
		return
	}
	fmt.Fprintf(w.out(), "-d- %-*s = %v\n", fieldWidth, name, value)
}

// Field2 is Field at -d2- level.
func (w *Writer) Field2(name string, value any) {
	if !w.enabled(Values) {
		return
	}
	fmt.Fprintf(w.out(), "-d2- %-*s = %v\n", fieldWidth, name, value)
}

// Transform shows a value before and after being changed.
//
// Taken straight from the PowerShell's "(pre)" and "(post)" lines, and the most
// useful thing in this package. Every path bug found in this tool - the
// unescaped regex, the doubled leading slash, the quoted asset name - would
// have been visible immediately in a pair of these lines instead of needing a
// mutation test to find.
func (w *Writer) Transform(name, before, after string) {
	if !w.enabled(Values) {
		return
	}
	fmt.Fprintf(w.out(), "-d2- %-*s = %q\n", fieldWidth, name+" (pre)", before)
	fmt.Fprintf(w.out(), "-d2- %-*s = %q\n", fieldWidth, name+" (post)", after)
}

// maxBody caps a logged response. Enough to see an error message or the shape
// of a JSON payload; not so much that a debug log becomes unreadable.
const maxBody = 600

// HTTP logs one exchange. The URL at -d- because knowing which call was made is
// often the whole answer; the status and body at -d2-.
//
// The URL is logged as given. It never contains a credential - authentication
// is a header, which is exactly why it must stay a header.
func (w *Writer) HTTP(method, url string, status int, body string) {
	w.D1(1, "%s %s", method, url)
	if !w.enabled(Values) {
		return
	}
	w.Field2("ReturnDataStatus", status)
	body = strings.TrimSpace(body)
	if body == "" {
		w.Field2("ReturnDataRaw", "(empty)")
		return
	}
	// Collapse to ONE line. A pretty-printed JSON body spreads over many lines
	// and every line after the first loses its -d2- prefix, which makes the log
	// impossible to grep and impossible to tell apart from program output. One
	// line per fact is what makes a debug file usable.
	body = collapse(body)
	if len(body) > maxBody {
		body = body[:maxBody] + fmt.Sprintf(" ...[%d bytes total]", len(body))
	}
	w.Field2("ReturnDataRaw", body)
}

// Decision records a per-file outcome and the reason for it.
//
// The reason matters more than the verdict. "Skipped" is not diagnosable;
// "skipped, local copy has the same checksum" is.
func (w *Writer) Decision(action, name, reason string) {
	if !w.enabled(Flow) {
		return
	}
	if reason == "" {
		w.D1(1, "%-8s %s", action, name)
		return
	}
	w.D1(1, "%-8s %s  (%s)", action, name, reason)
}

// collapse folds any run of whitespace, including newlines, into one space.
func collapse(s string) string {
	return strings.Join(strings.Fields(s), " ")
}

// Redact shortens an identifier so a log shows WHICH one was used without
// reproducing it in full.
//
// Account names are half a credential: knowing a valid username is what makes a
// password attack targeted. But a log that hides the account entirely cannot
// answer "which account did this run use", which is the first question when
// something is refused. Keeping the ends preserves that answer while leaving
// the middle unusable for guessing a family of names.
//
// A password is NEVER passed to this. There is no function here that takes one.
func Redact(s string) string {
	const keep = 6
	if s == "" {
		return "(none)"
	}
	if len(s) <= keep*2 {
		// Too short to redact meaningfully. Showing part of a short name gives
		// away most of it, so show the length instead.
		return fmt.Sprintf("(%d chars, too short to show safely)", len(s))
	}
	return s[:keep] + "..." + s[len(s)-keep:]
}

// Timer measures one operation.
//
// The PowerShell has no timing at all, which is a real gap on large artifacts:
// "it was slow" and "it stalled" look identical afterwards. On a 500MB transfer
// over a VPN the rate is usually the answer.
type Timer struct {
	w     *Writer
	label string
	start time.Time
}

// Start begins timing. Safe on a nil writer and costs nothing when debug is off.
func (w *Writer) Start(label string) *Timer {
	if !w.enabled(Flow) {
		return &Timer{}
	}
	return &Timer{w: w, label: label, start: time.Now()}
}

// Done reports how long it took.
func (t *Timer) Done() {
	if t == nil || t.w == nil {
		return
	}
	t.w.D1(1, "%s took %s", t.label, round(time.Since(t.start)))
}

// DoneBytes reports duration and the rate achieved.
//
// The rate is the number worth having. A slow transfer and a stalled one look
// the same in a duration alone, and on a large file the rate is what tells you
// whether the network or the server is the problem.
func (t *Timer) DoneBytes(n int64) {
	if t == nil || t.w == nil {
		return
	}
	d := time.Since(t.start)
	if n <= 0 {
		t.w.D1(1, "%s took %s", t.label, round(d))
		return
	}
	if d <= 0 {
		// Windows' clock is coarse enough to read a fast transfer as exactly
		// zero. A rate computed from that would be a lie, but the byte count
		// is still true - dropping it turned "clock too coarse to measure"
		// into "nothing was transferred", which is a different claim.
		t.w.D1(1, "%s took %s for %s", t.label, round(d), humanBytes(n))
		return
	}
	rate := float64(n) / d.Seconds()
	t.w.D1(1, "%s took %s for %s (%s/s)", t.label, round(d), humanBytes(n), humanBytes(int64(rate)))
}

// round trims a duration to something readable. Nanoseconds in a log are noise.
func round(d time.Duration) time.Duration {
	switch {
	case d > time.Second:
		return d.Round(10 * time.Millisecond)
	case d > time.Millisecond:
		return d.Round(time.Millisecond)
	default:
		return d.Round(time.Microsecond)
	}
}

func humanBytes(n int64) string {
	const unit = 1024
	if n < unit {
		return fmt.Sprintf("%d B", n)
	}
	div, exp := int64(unit), 0
	for v := n / unit; v >= unit; v /= unit {
		div *= unit
		exp++
	}
	return fmt.Sprintf("%.1f %cB", float64(n)/float64(div), "KMGTPE"[exp])
}

// Environment records what this binary is and where it is running.
//
// The first question on any bug report is "which build, on what". Without it
// every report starts with a round trip asking. It is cheap and it is only
// printed when someone has already decided to debug.
func (w *Writer) Environment(version string) {
	if !w.enabled(Flow) {
		return
	}
	w.Field("nxrm-xfer version", version)
	w.Field("platform", runtime.GOOS+"/"+runtime.GOARCH)
	w.Field("go", runtime.Version())
	if host, err := os.Hostname(); err == nil {
		w.Field("host", host)
	}
}

// WhyNot records a decision that was NOT taken, and what it turned on.
//
// A log full of what happened still leaves "why did it not skip that file"
// unanswered, and that is usually the question. Stating the condition and the
// two values that failed to match answers it without another run.
func (w *Writer) WhyNot(action, reason string, got, want any) {
	if !w.enabled(Flow) {
		return
	}
	w.D1(1, "not %s: %s (have %v, needed %v)", action, reason, got, want)
}

// Fingerprint identifies WHICH secret was used without revealing any of it.
//
// The question this answers is "did the right password get through" - which is
// worth answering, because a wrong or truncated one produces a 401 that looks
// like a permissions problem.
//
// Showing leading characters is the usual way and it is the wrong one. It cuts
// the search space, it confirms a guess, and two different passwords can share
// a prefix - so it does not even answer the question reliably. This project has
// already been bitten: a mask keeping the first three characters was found
// printing four of five test passwords IN FULL, because it only matched when
// the value started with word characters.
//
// A truncated hash has none of those problems. The same secret always produces
// the same short code, so two runs can be compared and a change is obvious,
// and the code cannot be worked backwards. Length is shown alongside because a
// truncated or empty value is a common failure and the length catches it.
func Fingerprint(secret string) string {
	if secret == "" {
		return "(empty!)"
	}
	sum := sha256.Sum256([]byte(secret))
	return fmt.Sprintf("sha256:%s (%d chars)", hex.EncodeToString(sum[:])[:8], len(secret))
}

// Credential logs which secret is in use, at -d- level.
//
// This is the ONLY function in this package that accepts a secret, and it never
// writes it. Keeping it in one place means there is a single line to audit.
// Credential reports which account is in use, and how much of it to show.
//
// showPrefix is OPT-IN and off by default. A fingerprint answers "is this the
// same secret as last time", which is what you want most days. It does not
// answer "is this the secret I think it is", and that is the question when a
// credential has just been changed or a script is pulling from the wrong place.
// A short prefix answers that one, at the cost of putting part of a real
// password in the output.
//
// So it is a deliberate act, and it is guarded: see PrefixSecret.
func (w *Writer) Credential(user, secret string, showPrefix bool) {
	if !w.enabled(Flow) {
		return
	}
	if showPrefix {
		w.Field("UserName", PrefixName(user))
		w.Field("Password", PrefixSecret(secret))
		// The fingerprint stays as well. The prefix says WHICH secret; the
		// fingerprint still says whether it changed between two runs.
		w.Field("Password digest", Fingerprint(secret))
		return
	}
	w.Field("UserName", Redact(user))
	w.Field("Password", Fingerprint(secret))
}

// namePrefix is how much of an account name to show.
const namePrefix = 6

// PrefixName shows the start of an account name.
//
// Account names here are long and structured - upload-team-example-testing
// -repo - so the first six characters do not identify anything on their own,
// but they are enough to tell two accounts apart at a glance.
func PrefixName(s string) string {
	if s == "" {
		return "(none)"
	}
	if len(s) <= namePrefix {
		return fmt.Sprintf("%s (%d chars)", s, len(s))
	}
	return fmt.Sprintf("%s... (%d chars)", s[:namePrefix], len(s))
}

// secretPrefix is how much of a password to show when asked.
const secretPrefix = 3

// minSecretForPrefix is the length below which no prefix is shown at all.
//
// # THIS GUARD IS NOT THEORETICAL
//
// An earlier version of the PowerShell masked with ^(\w{3}).+$ and printed
// several test passwords in full, because the pattern only matched longer ones
// and short passwords fell through untouched. Three characters of a four
// character password is not a hint, it is the password.
//
// Eight is the point where three characters stays a small enough fraction to be
// a hint rather than a give-away.
const minSecretForPrefix = 8

// PrefixSecret shows the first few characters of a password, when it is long
// enough that doing so is a hint rather than a disclosure.
func PrefixSecret(s string) string {
	if s == "" {
		return "(none)"
	}
	if len(s) < minSecretForPrefix {
		return fmt.Sprintf("(%d chars - too short to show a prefix safely)", len(s))
	}
	return fmt.Sprintf("%s... (%d chars)", s[:secretPrefix], len(s))
}

// Size logs a byte count in both forms: readable for scanning, exact for
// comparing against a server response.
func (w *Writer) Size(name string, n int64) {
	if !w.enabled(Values) {
		return
	}
	w.Field2(name, human.SizeExact(n))
}

// RedactURL masks the password inside a URL's userinfo, keeping everything
// that helps diagnose a connection and nothing that lets somebody reuse it.
//
// An authenticated proxy is written socks5h://user:pass@host:1080, and that
// string reaches diagnostic output - including one warning that prints with
// no debug flag at all. Whoever can read a log is often not whoever can read
// the environment.
//
// The mask follows the same rule as every other secret here: nothing by
// default, and the guarded prefix only when -ShowCredentialPrefix asked.
// Scheme, username, host and port survive, so a broken proxy stays
// diagnosable.
func RedactURL(raw string, showPrefix bool) string {
	if raw == "" {
		return "(none)"
	}
	u, err := url.Parse(raw)
	if err != nil || u.User == nil {
		// Unparseable is not safe: a malformed URL can still carry a
		// password. An "@" is the only way userinfo can be present.
		if strings.Contains(raw, "@") {
			return "(URL with credentials, redacted - it did not parse)"
		}
		return raw
	}
	pw, hasPassword := u.User.Password()
	if !hasPassword {
		return raw
	}
	masked := "***"
	if showPrefix {
		masked = PrefixSecret(pw)
	}
	// Rebuilt by hand: u.String() percent-encodes the mask into %2A%2A%2A.
	out := u.Scheme + "://" + u.User.Username() + ":" + masked + "@" + u.Host
	return out + u.Path
}
