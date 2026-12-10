package dbg

import (
	"bytes"
	"strings"
	"testing"
	"time"
)

func at(l Level) (*Writer, *bytes.Buffer) {
	b := &bytes.Buffer{}
	return &Writer{Level: l, Out: b}, b
}

func TestOffWritesNothing(t *testing.T) {
	w, b := at(Off)
	w.D1(0, "flow")
	w.D2("value")
	w.Field("Name", "v")
	w.HTTP("GET", "http://x", 200, "body")
	if b.Len() != 0 {
		t.Errorf("debug off still wrote %q - a util must not chatter by default", b.String())
	}
}

func TestFlowDoesNotLeakValues(t *testing.T) {
	// -Debug1 must not pull in -d2- output, or the two levels are one level.
	w, b := at(Flow)
	w.D1(0, "doing a thing")
	w.D2("a raw body nobody asked for")
	out := b.String()
	if !strings.Contains(out, "-d- doing a thing") {
		t.Error("flow output missing at Debug1")
	}
	if strings.Contains(out, "-d2-") {
		t.Errorf("Debug1 emitted -d2- output: %q", out)
	}
}

func TestValuesImpliesFlow(t *testing.T) {
	// Detail without the flow around it is hard to place.
	w, b := at(Values)
	w.D1(0, "flow line")
	w.D2("value line")
	out := b.String()
	if !strings.Contains(out, "-d- flow line") || !strings.Contains(out, "-d2- value line") {
		t.Errorf("Debug2 did not include both levels: %q", out)
	}
}

func TestTransformShowsBothSides(t *testing.T) {
	// The pattern that would have made every path bug in this tool obvious.
	w, b := at(Values)
	w.Transform("AssetPath", `C:\build\out\thing.jar`, "/area/thing.jar")
	out := b.String()
	if !strings.Contains(out, "(pre)") || !strings.Contains(out, "(post)") {
		t.Errorf("transform did not show both sides: %q", out)
	}
	if !strings.Contains(out, `C:\\build\\out\\thing.jar`) {
		t.Errorf("the before value was not quoted, so whitespace and separators are invisible: %q", out)
	}
}

func TestLongBodyIsTruncatedAndSaysSo(t *testing.T) {
	w, b := at(Values)
	w.HTTP("GET", "http://x", 200, strings.Repeat("A", 5000))
	out := b.String()
	if !strings.Contains(out, "bytes total") {
		t.Error("a truncated body did not report its real size, so it reads as the whole response")
	}
	if len(out) > 2000 {
		t.Errorf("a single response produced %d bytes of log", len(out))
	}
}

func TestEmptyBodyIsExplicit(t *testing.T) {
	// A blank line is indistinguishable from "the field was not logged".
	w, b := at(Values)
	w.HTTP("GET", "http://x", 204, "")
	if !strings.Contains(b.String(), "(empty)") {
		t.Errorf("an empty body was not marked as empty: %q", b.String())
	}
}

func TestDecisionCarriesTheReason(t *testing.T) {
	w, b := at(Flow)
	w.Decision("SKIP", "thing.jar", "local copy has the same checksum")
	out := b.String()
	if !strings.Contains(out, "same checksum") {
		t.Error("a decision was logged without its reason - the verdict alone is not diagnosable")
	}
}

// The writer must never be handed a credential. This asserts the API gives no
// reason to: there is no password parameter anywhere in it.
func TestNoCredentialEverReachesTheLog(t *testing.T) {
	const secret = "hunter2-not-a-real-password"
	w, b := at(Values)
	// Everything a caller would legitimately log during an authenticated run.
	w.Field("UserName", "upload-account")
	w.HTTP("POST", "https://host/service/rest/v1/components?repository=r", 204, "")
	w.Decision("UPLOAD", "thing.jar", "checksum differs")
	if strings.Contains(b.String(), secret) {
		t.Fatal("a credential reached the debug log")
	}
	if strings.Contains(b.String(), "Authorization") {
		t.Error("an auth header was logged - it is a header precisely so it stays out of logs")
	}
}

// Every emitted line must carry a prefix. A pretty-printed JSON body used to
// spread over many lines, and every line after the first was unprefixed - so it
// could not be grepped and could not be told apart from program output.
func TestEveryLineIsPrefixed(t *testing.T) {
	w, b := at(Values)
	w.HTTP("GET", "http://x", 200, "{\n  \"items\": [\n    {\"path\": \"/a/b\"}\n  ]\n}")
	for _, line := range strings.Split(strings.TrimRight(b.String(), "\n"), "\n") {
		if !strings.HasPrefix(line, "-d- ") && !strings.HasPrefix(line, "-d2- ") {
			t.Errorf("unprefixed line in the log: %q", line)
		}
	}
}

func TestRedactKeepsTheEndsAndHidesTheMiddle(t *testing.T) {
	got := Redact("upload-team-example-testing-repo")
	if strings.Contains(got, "team-example") {
		t.Errorf("the middle survived redaction: %q", got)
	}
	// The ends must survive, or the log cannot answer "which account was this".
	if !strings.HasPrefix(got, "upload") || !strings.HasSuffix(got, "g-repo") {
		t.Errorf("redaction lost the ends, so the account is unidentifiable: %q", got)
	}
}

func TestRedactRefusesToPartlyShowAShortName(t *testing.T) {
	// Showing part of a short name gives away most of it.
	got := Redact("admin")
	if strings.Contains(got, "adm") {
		t.Errorf("a short name was partly shown: %q", got)
	}
	if !strings.Contains(got, "chars") {
		t.Errorf("a short name should report its length instead: %q", got)
	}
}

func TestRedactHandlesEmpty(t *testing.T) {
	if Redact("") != "(none)" {
		t.Errorf("empty redacted to %q, want (none)", Redact(""))
	}
}

func TestTimerIsSilentWhenDebugIsOff(t *testing.T) {
	// The whole point: a util must cost nothing and say nothing by default.
	w, b := at(Off)
	w.Start("thing").DoneBytes(1024)
	if b.Len() != 0 {
		t.Errorf("timing wrote output with debug off: %q", b.String())
	}
}

func TestTimerReportsARate(t *testing.T) {
	// A duration alone cannot tell a slow transfer from a stalled one.
	//
	// The start is backdated rather than trusted to the clock: on Windows the
	// clock is coarse enough that Start-then-DoneBytes measures exactly zero,
	// and this test is about the message format, not about how fine the
	// platform's timer is.
	w, b := at(Flow)
	tm := w.Start("download")
	tm.start = tm.start.Add(-time.Second)
	tm.DoneBytes(1048576)
	if !strings.Contains(b.String(), "/s") {
		t.Errorf("no transfer rate reported: %q", b.String())
	}
	if !strings.Contains(b.String(), "MB") {
		t.Errorf("byte count not humanised: %q", b.String())
	}
}

func TestTimerZeroDurationStillReportsBytes(t *testing.T) {
	// A zero reading means the clock was too coarse to catch the transfer,
	// not that nothing moved. The rate would be a lie and is dropped; the
	// byte count is true and must survive.
	w, b := at(Flow)
	tm := w.Start("download")
	tm.start = tm.start.Add(time.Hour) // forces a non-positive duration
	tm.DoneBytes(1048576)
	if !strings.Contains(b.String(), "MB") {
		t.Errorf("byte count lost on a zero duration: %q", b.String())
	}
	if strings.Contains(b.String(), "/s") {
		t.Errorf("a rate was invented from a zero duration: %q", b.String())
	}
}

func TestWhyNotNamesBothValues(t *testing.T) {
	// "It did not skip" is not diagnosable. The two values that failed to match
	// are the answer.
	w, b := at(Flow)
	w.WhyNot("skip", "checksums differ", "aaa111", "bbb222")
	out := b.String()
	if !strings.Contains(out, "aaa111") || !strings.Contains(out, "bbb222") {
		t.Errorf("why-not did not name both values: %q", out)
	}
}

func TestFingerprintRevealsNothing(t *testing.T) {
	const secret = "P@ssw0rd-verySecret!"
	got := Fingerprint(secret)
	// No part of the secret, in any run of characters.
	for i := 0; i+3 <= len(secret); i++ {
		if frag := secret[i : i+3]; strings.Contains(got, frag) {
			t.Errorf("fingerprint contains %q from the secret: %q", frag, got)
		}
	}
	if !strings.Contains(got, "20 chars") {
		t.Errorf("length not reported, so a truncated secret is invisible: %q", got)
	}
}

func TestFingerprintIsStableAndDistinguishing(t *testing.T) {
	// Stable: the same secret twice must look the same, or two runs cannot be
	// compared. Distinguishing: a different secret must look different, or it
	// answers nothing.
	first, second := Fingerprint("abc123456789"), Fingerprint("abc123456789")
	if first != second {
		t.Errorf("the same secret produced different fingerprints: %q then %q",
			first, second)
	}
	// These share a prefix - the exact case where showing leading characters
	// fails to tell them apart.
	if Fingerprint("abc123456789") == Fingerprint("abc987654321") {
		t.Error("two secrets sharing a prefix produced the same fingerprint")
	}
}

func TestFingerprintFlagsAnEmptySecret(t *testing.T) {
	// An empty password is a common failure and must be loud, not blank.
	if !strings.Contains(Fingerprint(""), "empty") {
		t.Errorf("an empty secret was not flagged: %q", Fingerprint(""))
	}
}

func TestCredentialNeverWritesTheSecret(t *testing.T) {
	const secret = "hunter2-actual-secret-value"
	w, b := at(Values)
	w.Credential("upload-team-example-testing-repo", secret, false)
	if strings.Contains(b.String(), secret) {
		t.Fatal("the secret was written to the log")
	}
	if strings.Contains(b.String(), "hunter") {
		t.Fatal("part of the secret was written to the log")
	}
}

// The opt-in prefix, and the guard on it.
func TestCredentialPrefixIsOptIn(t *testing.T) {
	var b strings.Builder
	w := &Writer{Level: Flow, Out: &b}
	w.Credential("upload-team-example-testing-repo", "correcthorse", false)

	out := b.String()
	// Default must not leak any part of the secret.
	if strings.Contains(out, "cor") {
		t.Errorf("a password prefix appeared without being asked for:\n%s", out)
	}
	if !strings.Contains(out, "sha256:") {
		t.Errorf("no fingerprint by default:\n%s", out)
	}
}

func TestCredentialPrefixWhenAskedFor(t *testing.T) {
	var b strings.Builder
	w := &Writer{Level: Flow, Out: &b}
	w.Credential("upload-team-example-testing-repo", "correcthorse", true)

	out := b.String()
	if !strings.Contains(out, "upload...") {
		t.Errorf("account prefix missing:\n%s", out)
	}
	if !strings.Contains(out, "cor... (12 chars)") {
		t.Errorf("password prefix missing or wrong shape:\n%s", out)
	}
	// The fingerprint stays too: the prefix says WHICH secret, the digest says
	// whether it changed since last run.
	if !strings.Contains(out, "sha256:") {
		t.Errorf("fingerprint dropped when the prefix was shown:\n%s", out)
	}
	// Never the whole thing.
	if strings.Contains(out, "correcthorse") {
		t.Errorf("the full password appeared:\n%s", out)
	}
}

// A short password gets NO prefix.
//
// This is not theoretical. An earlier PowerShell mask used ^(\w{3}).+$ and
// printed several test passwords in full, because short ones fell through the
// pattern untouched. Three characters of a four character password is not a
// hint, it is the password.
func TestShortSecretGetsNoPrefix(t *testing.T) {
	for _, secret := range []string{"a", "abc", "abcd", "abcdefg"} {
		got := PrefixSecret(secret)
		if strings.HasPrefix(got, secret[:1]) {
			t.Errorf("PrefixSecret(%q) = %q, which starts with the secret", secret, got)
		}
		if !strings.Contains(got, "too short") {
			t.Errorf("PrefixSecret(%q) = %q, does not say why it was withheld", secret, got)
		}
	}
	// Eight is the boundary, and it should show.
	if got := PrefixSecret("abcdefgh"); !strings.Contains(got, "abc...") {
		t.Errorf("PrefixSecret at the boundary = %q", got)
	}
}

func TestPrefixNameHandlesShortNames(t *testing.T) {
	if got := PrefixName(""); got != "(none)" {
		t.Errorf("PrefixName(empty) = %q", got)
	}
	// A name shorter than the prefix must not be sliced out of range.
	if got := PrefixName("ab"); !strings.Contains(got, "ab") {
		t.Errorf("PrefixName(short) = %q", got)
	}
}

func TestDebugSizeShowsBothForms(t *testing.T) {
	var b strings.Builder
	w := &Writer{Level: Values, Out: &b}
	w.Size("payload", 40000000)
	out := b.String()
	// Readable for scanning, exact for comparing against a server response.
	for _, want := range []string{"38.1 MB", "40000000 bytes"} {
		if !strings.Contains(out, want) {
			t.Errorf("missing %q in %q", want, out)
		}
	}
}

// A PROXY PASSWORD MUST NOT REACH A LOG. Whoever can read a log is often not
// whoever can read the environment, and that gap is the whole finding.
func TestRedactURLHidesTheProxyPassword(t *testing.T) {
	const sentinel = "AUDIT_PROXY_SENTINEL"
	for _, raw := range []string{
		"socks5h://svc-tunnel:" + sentinel + "@proxy.internal:1080",
		"http://svc-tunnel:" + sentinel + "@proxy.example.com:3128",
		"https://u:" + sentinel + "@host/path",
	} {
		got := RedactURL(raw, false)
		if strings.Contains(got, sentinel) {
			t.Errorf("the password survived redaction: %s", got)
		}
		// Everything that helps diagnose a broken proxy must SURVIVE.
		for _, want := range []string{"svc-tunnel", "proxy", "://"} {
			if strings.Contains(raw, want) && !strings.Contains(got, want) {
				t.Errorf("redaction removed %q, which is not a secret: %s", want, got)
			}
		}
	}
}

// A URL with no password is not rewritten - a redaction that mangles ordinary
// values teaches people to distrust the output.
func TestRedactURLLeavesACleanURLAlone(t *testing.T) {
	for _, raw := range []string{
		"socks5h://127.0.0.1:9080",
		"http://proxy.example.com:3128",
		"",
	} {
		want := raw
		if raw == "" {
			want = "(none)"
		}
		if got := RedactURL(raw, false); got != want {
			t.Errorf("RedactURL(%q) = %q, want %q", raw, got, want)
		}
	}
}

// UNPARSEABLE IS NOT SAFE. Returning the raw string because the parser gave
// up is how a leak survives a rewrite.
func TestRedactURLRefusesToPrintAnUnparseableURLWithCredentials(t *testing.T) {
	const sentinel = "AUDIT_PROXY_SENTINEL"
	raw := "socks5h://user:" + sentinel + "@[not a host"
	got := RedactURL(raw, false)
	if strings.Contains(got, sentinel) {
		t.Errorf("an unparseable URL leaked its password: %s", got)
	}
}

// With -ShowCredentialPrefix the SAME rule applies as every other secret
// here: the guarded 3-character prefix, never the whole thing. A short
// password still shows nothing, because three characters of a four
// character password is not a hint.
func TestRedactURLHonoursTheCredentialPrefixRules(t *testing.T) {
	long := RedactURL("socks5h://u:SuperSecretTunnel@h:1080", true)
	if !strings.Contains(long, "Sup") {
		t.Errorf("the prefix was not shown when asked: %s", long)
	}
	if strings.Contains(long, "SuperSecretTunnel") {
		t.Errorf("the whole password was shown: %s", long)
	}
	short := RedactURL("socks5h://u:abc@h:1080", true)
	if strings.Contains(short, "abc") {
		t.Errorf("a short password was shown in full: %s", short)
	}
}
