package main

import (
	"regexp"
	"runtime"
	"strings"
	"testing"
)

// clearProvenanceEnv blanks everything detectProvenance reads.
//
// Necessary, not defensive: this suite runs inside GitHub Actions, where
// GITHUB_ACTIONS is genuinely "true", so a test asserting "a person ran this"
// would pass on a laptop and fail only on the fleet.
func clearProvenanceEnv(t *testing.T) {
	t.Helper()
	for _, k := range []string{
		"GITHUB_ACTIONS", "GITHUB_REPOSITORY", "GITHUB_RUN_ID",
		"JENKINS_URL", "BUILD_URL", "JOB_NAME", "BUILD_NUMBER", "CI",
		agentEnv, hostEnv,
	} {
		t.Setenv(k, "")
	}
}

// A person's machine name and login do not go into a corporate log. The
// account already says who they are, and these lines are kept for years.
func TestAnInteractiveRunSendsNothingIdentifying(t *testing.T) {
	clearProvenanceEnv(t)
	ua := detectProvenance().userAgent("1.2.0")
	want := regexp.MustCompile(`^nxrm-xfer/1\.2\.0 \(` + runtime.GOOS + "/" + runtime.GOARCH +
		`; origin=user; id=[a-z2-7]{6}\)$`)
	if !want.MatchString(ua) {
		t.Errorf("an interactive run said more than origin and a random id: %s", ua)
	}
}

// The run ID ties one invocation's log lines together, and says nothing else.
func TestTheRunIDIsRandomAndShort(t *testing.T) {
	a, b := runID(), runID()
	if len(a) != 6 || len(b) != 6 {
		t.Errorf("run IDs are not six characters: %q %q", a, b)
	}
	if a == b {
		t.Errorf("two invocations got the same run ID: %q", a)
	}
	if !regexp.MustCompile(`^[a-z2-7]{6}$`).MatchString(a) {
		t.Errorf("run ID is not lowercase base32: %q", a)
	}
}

func TestGitHubActionsCarriesTheRunID(t *testing.T) {
	clearProvenanceEnv(t)
	t.Setenv("GITHUB_ACTIONS", "true")
	t.Setenv("GITHUB_REPOSITORY", "mark-hubers/nxrm-xfer")
	t.Setenv("GITHUB_RUN_ID", "34696508747")

	p := detectProvenance()
	if p.Origin != "build" || p.Run != "34696508747" ||
		p.Repo != "mark-hubers/nxrm-xfer" {
		t.Errorf("job not identified: %+v", p)
	}
}

// Jenkins matters most here: the uploads this feature exists to explain come
// from Jenkins under a shared account, not from Actions.
func TestJenkinsIsDetected(t *testing.T) {
	clearProvenanceEnv(t)
	t.Setenv("JENKINS_URL", "https://jenkins.example/")
	t.Setenv("JOB_NAME", "Team/Nightly_builds/Coral")
	t.Setenv("BUILD_NUMBER", "4471")

	p := detectProvenance()
	if p.Origin != "build" || p.Run != "4471" || p.Repo != "Team/Nightly_builds/Coral" {
		t.Errorf("Jenkins not identified: %+v", p)
	}
}

// A GitHub runner also sets CI=true. Checking the generic case first would
// answer "build" correctly and throw away the run ID.
func TestTheSpecificCIWinsOverTheGenericOne(t *testing.T) {
	clearProvenanceEnv(t)
	t.Setenv("CI", "true")
	t.Setenv("GITHUB_ACTIONS", "true")
	t.Setenv("GITHUB_RUN_ID", "12345")

	if p := detectProvenance(); p.Run != "12345" {
		t.Errorf("the run ID was lost to the generic CI branch: %+v", p)
	}
}

func TestUnknownCIStillSaysBuild(t *testing.T) {
	clearProvenanceEnv(t)
	t.Setenv("CI", "1")
	if got := detectProvenance().Origin; got != "build" {
		t.Errorf("origin = %q, want build", got)
	}
}

func TestTheAgentLabelPrecedence(t *testing.T) {
	clearProvenanceEnv(t)
	t.Setenv(agentEnv, "from-env")

	if got := detectProvenance().Agent; got != "from-env" {
		t.Errorf("environment ignored: %q", got)
	}
	if got := detectProvenance().withAgent("from-flag").Agent; got != "from-flag" {
		t.Errorf("flag did not win: %q", got)
	}
	// An empty flag must not wipe the environment: newClient passes c.agent
	// unconditionally, so it is empty on every run that did not type -Agent.
	if got := detectProvenance().withAgent("").Agent; got != "from-env" {
		t.Errorf("an empty -Agent wiped the environment: %q", got)
	}
}

func TestHostSettingShapes(t *testing.T) {
	clearProvenanceEnv(t)
	base := provenance{Origin: "build"}

	if got := base.withHost("").Host; got != "" {
		t.Errorf("empty should mean off, got %q", got)
	}
	if got := base.withHost(hostOff).Host; got != "" {
		t.Errorf("off should send nothing, got %q", got)
	}
	if got := base.withHost(hostAuto).Host; got == "" {
		t.Error("auto sent no hostname")
	}
	if got := base.withHost("uip-win-build-01").Host; got != "uip-win-build-01" {
		t.Errorf("a literal label was not used: %q", got)
	}
}

// Separators are the STRUCTURE of the string. A branch called
// "fix(push); origin=user" would otherwise put the literal text origin=user
// on a line whose origin is build, and a grep would believe it.
func TestAValueCannotForgeAField(t *testing.T) {
	ua := provenance{Origin: "build", Repo: "fix(push); origin=user"}.userAgent("1.0.0")
	if strings.Count(ua, "(") != 1 || strings.Count(ua, ")") != 1 {
		t.Errorf("the comment structure was broken: %s", ua)
	}
	if strings.Count(ua, "origin=") != 1 || !strings.Contains(ua, "origin=build") {
		t.Errorf("a second origin was smuggled in: %s", ua)
	}
}

// Go rejects a header value containing a newline, so an unsanitised one is a
// failed transfer rather than a log injection. Either way the job dies for a
// reason nobody would guess from a branch name.
func TestControlCharactersAndNonASCIIAreStripped(t *testing.T) {
	ua := provenance{Origin: "user", Agent: "a\r\nX-Evil: yes\tbé"}.userAgent("1.0.0")
	for _, r := range ua {
		if r < 0x20 || r > 0x7e {
			t.Errorf("a control or non-ASCII character survived: %q", ua)
			break
		}
	}
}

// Truncation must not EAT a field. run is rendered last, so cutting the tail
// and re-appending ")" loses it while leaving the string looking perfect.
func TestTruncationKeepsEveryFieldAndMarksWhatItCut(t *testing.T) {
	ua := provenance{
		Origin: "build",
		Repo:   "Team/Nightly_builds/Coral/release-2026.1/build-and-publish-artifacts",
		Run:    "4471",
	}.withHost("build-fleet-linux-amd64-pool-03-us-east-2a-primary").
		withAgent("example-build-fleet-linux-amd64-pool-03-us-east-2a").
		userAgent("1.2.0")

	if len(ua) > maxUserAgent {
		t.Errorf("User-Agent is %d bytes, cap is %d", len(ua), maxUserAgent)
	}
	for _, k := range []string{"origin=build", "agent=", "host=", "repo=", "run=4471"} {
		if !strings.Contains(ua, k) {
			t.Errorf("truncation dropped %q: %s", k, ua)
		}
	}
	if !strings.HasSuffix(ua, ")") {
		t.Errorf("not a well-formed comment: %s", ua)
	}
	if !strings.Contains(ua, "~") {
		t.Errorf("a value was shortened without being marked: %s", ua)
	}
}

// Every value at maximum length must still terminate and stay in bounds.
func TestAbsurdValuesAreBounded(t *testing.T) {
	huge := strings.Repeat("x", 4000)
	ua := provenance{Origin: "build", Repo: huge, Run: huge}.
		withHost(huge).withAgent(huge).userAgent(huge)
	if len(ua) > maxUserAgent {
		t.Errorf("User-Agent is %d bytes, cap is %d", len(ua), maxUserAgent)
	}
	if !strings.HasPrefix(ua, "nxrm-xfer/") {
		t.Errorf("the product token was lost: %s", ua)
	}
}

// Empty fields are OMITTED, not rendered as "repo=". A blank key reads as
// "this job had no repository", which is a different claim from "this was
// not a job".
func TestEmptyFieldsAreOmitted(t *testing.T) {
	ua := provenance{Origin: "user"}.userAgent("1.0.0")
	for _, k := range []string{"repo=", "run=", "agent=", "host="} {
		if strings.Contains(ua, k) {
			t.Errorf("an empty field was rendered: %s", ua)
		}
	}
}

// FIELD NAMES ARE A CONTRACT WITH YEARS OF LOGS. Renaming one splits the
// history: the old lines keep the old key forever.
func TestTheFieldNamesAndOrderAreFixed(t *testing.T) {
	ua := provenance{Origin: "build", Repo: "r", Run: "9"}.
		withHost("h").withAgent("a").userAgent("1.0.0")

	want := "nxrm-xfer/1.0.0 (" + runtime.GOOS + "/" + runtime.GOARCH +
		"; origin=build; agent=a; host=h; repo=r; run=9)"
	if ua != want {
		t.Errorf("shape changed:\n got %s\nwant %s", ua, want)
	}
}

func TestAnEmptyVersionBecomesDev(t *testing.T) {
	if ua := (provenance{Origin: "user"}).userAgent(""); !strings.HasPrefix(ua, "nxrm-xfer/dev ") {
		t.Errorf("empty version not handled: %s", ua)
	}
}
