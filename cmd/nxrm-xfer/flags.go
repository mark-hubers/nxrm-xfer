package main

import (
	"flag"
	"fmt"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/mark-hubers/nxrm-xfer/internal/dbg"
	"github.com/mark-hubers/nxrm-xfer/internal/nexus"
	"github.com/mark-hubers/nxrm-xfer/internal/xfer"
)

// watch turns the flags into the transfer watch settings.
//
// ONE constructor for both push and pull. The last time these two paths each
// built their own copy of a transfer rule they drifted, and a status added to
// one was silently missing from the other for weeks.
//
// Progress goes to STDERR, never stdout: stdout carries the result table that
// scripts parse, and a progress line in the middle of it would break every
// consumer that reads the output rather than the exit code.
//
// -Quiet silences the LINE and keeps the DETECTOR. Silence is a display
// choice; hanging forever is not.
// stdoutQuiet reports whether the human prose on STDOUT is suppressed.
//
// -Json owns stdout, so the header lines and the table go away there - but
// ONLY there. The first version implied -Quiet instead, which also silenced
// the progress reporter and the anonymous-identity note on STDERR: the
// CI-facing mode lost exactly the liveness and audit lines CI needs, while
// -AiHelp promised the opposite. Measured by an outside review driving a
// throttled pull -Json: valid document, EMPTY stderr. stdout purity and
// stderr chatter are different axes; this helper is the stdout one.
func (c *commonFlags) stdoutQuiet() bool { return c.quiet || c.jsonOut }

func (c *commonFlags) watch() xfer.Watch {
	w := xfer.Watch{ProgressEvery: c.progressEvery, StallAfter: c.stallAfter}
	if c.progressEvery == 0 {
		w.ProgressEvery = -1 // 0 from the user means OFF, not "use the default"
	}
	if c.stallAfter == 0 {
		w.StallAfter = -1 // 0 from the user means wait forever
	}
	if !c.quiet {
		w.Report = func(line string) { fmt.Fprintln(os.Stderr, line) }
	}
	return w
}

type commonFlags struct {
	server     string
	serverName string
	// serverProxy is the proxy recorded on the chosen server's config entry.
	// Resolved, never a flag; sits below NXRM_XFER_PROXY in the chain.
	serverProxy string
	// configChoseServer names what a working-directory config chose about
	// where this run connects. credentials() refuses while it is set.
	configChoseServer string
	proxy             string
	repo              string
	// agent and host are what this run says about itself in the server log;
	// host is empty/off, "auto", or a literal label. certWarnDays is how
	// early to warn about the server's TLS certificate, 0 for never.
	agent        string
	host         string
	certWarnDays int
	userName     string
	password     string
	secretKeys   string
	retries      int
	workers      int
	profile      string
	retryWait    time.Duration
	retryMax     time.Duration

	// progressEvery and stallAfter are how a long transfer proves it is alive,
	// and how a dead one is ended. See internal/xfer/watchopts.go.
	progressEvery time.Duration
	stallAfter    time.Duration
	showCred      bool
	anonymous     bool

	// readDefaultsAnonymous is set by the READ commands (pull, find, whoami)
	// before connecting, never by a flag. With it set, "no credential
	// anywhere" proceeds anonymously the way curl does, with a note. It
	// deliberately does NOT soften the other case: a credential that was
	// PROVIDED but does not resolve still fails hard - a broken op:// or a
	// denied ARN must never quietly downgrade a run to anonymous. Writes
	// never set this: anonymous pushing is never what anyone means.
	readDefaultsAnonymous bool
	dryRun                bool
	quiet                 bool
	jsonOut               bool
	noChecksum            bool
	debug1                bool
	debug2                bool
}

// parseCommand turns argv into settled flags: parse, apply the config, refuse
// stray arguments. A stray argument silently ignored is a command that did
// something other than what was typed.
func parseCommand(fs *flag.FlagSet, args []string, c *commonFlags) error {
	if err := fs.Parse(canonicalFlags(fs, args)); err != nil {
		return err
	}
	if err := applyConfig(fs, c); err != nil {
		return err
	}
	return noExtraArgs(fs)
}

// parseCommandWithPositionals is parseCommand for commands that also take
// positional arguments (pull REPO PATH [LOCAL], find REPO PATH). Go's flag
// package stops at the first non-flag token, so this re-parses after each
// positional: `pull repo path -Debug1` is how people type. More than max
// positionals is exit 2.
func parseCommandWithPositionals(fs *flag.FlagSet, args []string, c *commonFlags,
	max int) ([]string, error) {
	var pos []string
	// A bare -- ends the flags for good. Parsing again after each positional
	// would otherwise read a word after it as a flag.
	rest, after := args, []string(nil)
	if _, end := scanArgs(fs, args); end >= 0 {
		rest, after = args[:end], args[end+1:]
	}
	for {
		if err := fs.Parse(canonicalFlags(fs, rest)); err != nil {
			return nil, err
		}
		rest = fs.Args()
		if len(rest) == 0 {
			break
		}
		pos = append(pos, rest[0])
		rest = rest[1:]
		if len(pos) > max {
			return nil, fmt.Errorf(
				"%w: too many arguments - %q is one more than this command takes",
				errUsage, pos[max])
		}
	}
	pos = append(pos, after...)
	if len(pos) > max {
		return nil, fmt.Errorf(
			"%w: too many arguments - %q is one more than this command takes",
			errUsage, pos[max])
	}
	if err := applyConfig(fs, c); err != nil {
		return nil, err
	}
	return pos, nil
}

// scanArgs reports which of fs's flags were typed, by folded name, and the
// index of the bare -- that ends the flags, or -1. It skips values the same
// way canonicalFlags does, so a value is never taken for a flag or for --.
func scanArgs(fs *flag.FlagSet, args []string) (typed map[string]bool, end int) {
	defined := map[string]*flag.Flag{}
	fs.VisitAll(func(fl *flag.Flag) { defined[foldFlagName(fl.Name)] = fl })
	typed = map[string]bool{}
	for i := 0; i < len(args); i++ {
		arg := args[i]
		if arg == "--" {
			return typed, i
		}
		if len(arg) < 2 || arg[0] != '-' || strings.HasPrefix(arg, "---") {
			continue
		}
		name, _, joined := strings.Cut(arg, "=")
		fl, known := defined[foldFlagName(name)]
		if !known {
			continue
		}
		typed[foldFlagName(name)] = true
		if b, isBool := fl.Value.(interface{ IsBoolFlag() bool }); joined || (isBool && b.IsBoolFlag()) {
			continue
		}
		i++
	}
	return typed, -1
}

// commandUsage makes COMMAND -h lead with how to call the command. The full
// flag list follows it.
func commandUsage(fs *flag.FlagSet, lead string) {
	fs.Usage = func() {
		fmt.Fprintf(fs.Output(), "%s\n\nAll flags:\n", lead)
		fs.PrintDefaults()
	}
}

// foldFlagName is a flag name with its spelling taken out: no leading
// dashes, no dashes between words, one case. -RepositoryName,
// --repository-name and -repositoryname all fold to the same word.
func foldFlagName(name string) string {
	return strings.ToLower(strings.ReplaceAll(strings.TrimLeft(name, "-"), "-", ""))
}

// canonicalFlags rewrites each flag in args to the spelling fs defines, so
// the parser sees -RepositoryName whichever way it was typed. Everything
// else is passed through untouched:
//
//   - a value is never read as a flag. A flag that takes one owns the next
//     word, whatever that word starts with
//   - nothing after a bare -- is rewritten
//   - an unknown flag is left alone, for the parser to refuse by the name
//     that was typed
//   - two flags that fold to the same word are never guessed between
func canonicalFlags(fs *flag.FlagSet, args []string) []string {
	defined := map[string]*flag.Flag{}
	clash := map[string]bool{}
	fs.VisitAll(func(fl *flag.Flag) {
		key := foldFlagName(fl.Name)
		if _, seen := defined[key]; seen {
			clash[key] = true
		}
		defined[key] = fl
	})

	out := make([]string, 0, len(args))
	for i := 0; i < len(args); i++ {
		arg := args[i]
		if arg == "--" {
			return append(out, args[i:]...)
		}
		if len(arg) < 2 || arg[0] != '-' || strings.HasPrefix(arg, "---") {
			out = append(out, arg)
			continue
		}
		name, value, joined := strings.Cut(arg, "=")
		key := foldFlagName(name)
		fl, known := defined[key]
		if !known || clash[key] {
			out = append(out, arg)
			continue
		}
		if joined {
			out = append(out, "-"+fl.Name+"="+value)
			continue
		}
		out = append(out, "-"+fl.Name)
		if b, isBool := fl.Value.(interface{ IsBoolFlag() bool }); isBool && b.IsBoolFlag() {
			continue
		}
		if i+1 < len(args) {
			i++
			out = append(out, args[i])
		}
	}
	return out
}

// applyConfig fills untyped flags from the config profile, settles the
// server, and records whether a working-directory config chose where this
// run connects. The order matters: typed flags are captured before the
// profile writes into fs, because afterwards the two look the same.
func applyConfig(fs *flag.FlagSet, c *commonFlags) error {
	typed := typedFlags(fs)
	if err := applyProfile(fs, c.profile); err != nil {
		return err
	}
	// fs.Visit also reports flags the profile set, so a flag in the second
	// map and not the first came from the profile, even when its value
	// equals the built-in default.
	profileSetURL := typedFlags(fs)["reposerverurl"] && !typed["reposerverurl"]
	profileURL := c.server
	if err := resolveServer(typed, profileSetURL, c); err != nil {
		return err
	}
	// resolveServer records the [server NAME] route itself; this covers a
	// profile's RepoServerUrl and Proxy.
	if c.configChoseServer == "" && isWorkingDirConfig(findProfileFile()) {
		switch {
		case profileSetURL && c.server == profileURL:
			c.configChoseServer = "RepoServerUrl -> " + profileURL
		case !typed["proxy"] && c.proxy != "":
			c.configChoseServer = "Proxy -> " + dbg.RedactURL(c.proxy, false)
		}
	}
	// A build with no compiled-in server, and nothing configured.
	if strings.TrimSpace(c.server) == "" {
		return fmt.Errorf("%w: no Nexus server is set. Use -RepoServerUrl URL, or save one with\n"+
			"            nxrm-xfer server add NAME URL -Default, or set NXRM_XFER_SERVER", errUsage)
	}
	return nil
}

// typedFlags records which flags were actually on the command line.
func typedFlags(fs *flag.FlagSet) map[string]bool {
	typed := map[string]bool{}
	fs.Visit(func(fl *flag.Flag) { typed[strings.ToLower(fl.Name)] = true })
	return typed
}

const (
	certWarnEnv         = "NXRM_XFER_CERT_WARN_DAYS"
	defaultCertWarnDays = 10
)

// envIntOr reads an integer from the environment, or returns the fallback.
// Used as a flag DEFAULT, so the precedence reads: typed flag, then config
// (which sets untyped flags), then environment, then the built-in value.
func envIntOr(key string, fallback int) int {
	if v, err := strconv.Atoi(strings.TrimSpace(os.Getenv(key))); err == nil {
		return v
	}
	return fallback
}

func addCommon(fs *flag.FlagSet, c *commonFlags) {
	fs.StringVar(&c.server, "RepoServerUrl", defaultServer, "Nexus base URL")
	fs.StringVar(&c.serverName, "Server", "",
		"named server from the config - see 'nxrm-xfer server list'")
	fs.StringVar(&c.proxy, "Proxy", "",
		"proxy for THIS TOOL ONLY, e.g. socks5h://127.0.0.1:9080. "+
			"Also read from "+nexus.ProxyEnv+". Overrides HTTPS_PROXY")
	fs.StringVar(&c.repo, "RepositoryName", "", "repository name")
	fs.StringVar(&c.agent, "Agent", "",
		"free label for this machine or job, recorded in the server log. "+
			"Also read from "+agentEnv+", or an Agent key in .nxrm-xfer.conf")
	fs.StringVar(&c.host, "Host", "",
		"what to say about this machine in the server log: off (the default, "+
			"nothing is sent), auto (this machine's hostname), or any literal "+
			"label such as uip-win-build-01. Also "+hostEnv)
	fs.IntVar(&c.certWarnDays, "CertWarnDays", envIntOr(certWarnEnv, defaultCertWarnDays),
		"warn when the server's TLS certificate expires within this many days. "+
			"0 turns it off. Also "+certWarnEnv)
	fs.StringVar(&c.userName, "UserName", "",
		"account, or a secret reference: op://... or arn:aws:secretsmanager:...")
	fs.StringVar(&c.password, "Password", "",
		"password. Prefer -UserName with a secret reference, or NXRM_XFER_PASSWORD")
	fs.StringVar(&c.secretKeys, "SecretKeys", "",
		"which two fields to read from an AWS secret, as idfield,pwfield")
	// FOUR, not three. The schedule is 5s, 15s, 30s - three waits - and
	// three attempts would only ever use the first two of them, giving up
	// after 20 seconds. Four attempts spends the whole 50 seconds, which
	// is the patience the schedule was chosen for.
	fs.IntVar(&c.retries, "Retry", 4,
		"total attempts on a transient failure. 1 disables retrying")
	durationVar(fs, &c.retryWait, "RetryWait", 0,
		"first wait before retrying, doubling each attempt")
	durationVar(fs, &c.retryMax, "RetryMaxWait", 30*time.Second,
		"cap on any single wait, including a server Retry-After")
	fs.IntVar(&c.workers, "Concurrency", 1,
		"how many files to transfer at once")
	durationVar(fs, &c.progressEvery, "ProgressEvery", time.Minute,
		"how often a long transfer prints a progress line. 0 turns it off")
	durationVar(fs, &c.stallAfter, "StallTimeout", 2*time.Minute,
		"give up when a transfer moves no bytes for this long. 0 waits forever")
	fs.StringVar(&c.profile, "Profile", "",
		"named section in .nxrm-xfer.conf to take defaults from")
	fs.BoolVar(&c.showCred, "ShowCredentialPrefix", false,
		"with -Debug1, show the first few characters of the account and password")
	fs.BoolVar(&c.anonymous, "Anonymous", false, "send no credentials")
	fs.BoolVar(&c.dryRun, "Dryrun", false, "report what would happen, change nothing")
	fs.BoolVar(&c.jsonOut, "Json", false,
		"machine-readable: one JSON document on stdout, nothing else there")
	fs.BoolVar(&c.quiet, "Quiet", false, "results only")
	// -DisableChecksum is the honest name: since the sha256 work (v1.2.0's
	// lineage) this turns off ALL checksum comparison and verification, not
	// just MD5. -DisableMd5Check stays as an alias - it matched the old
	// PowerShell tools and scripts already use it - both bind the same
	// variable, so either spelling (or both) behaves identically. A cold
	// external review flagged the old name as misleading, and it was.
	fs.BoolVar(&c.noChecksum, "DisableChecksum", false,
		"transfer everything without comparing first. A pull still checks the downloaded file against the server's checksum")
	fs.BoolVar(&c.noChecksum, "DisableMd5Check", false,
		"alias for -DisableChecksum, kept for existing scripts")
	fs.BoolVar(&c.debug1, "Debug1", false, "progress detail")
	fs.BoolVar(&c.debug2, "Debug2", false, "full values, including untruncated checksums")
}

// excludeList collects repeated -Exclude flags. The PowerShell takes an array;
// repeating the flag is the Go equivalent and needs no quoting rules.
type excludeList []string

func (e *excludeList) String() string { return strings.Join(*e, ",") }

func (e *excludeList) Set(v string) error {
	*e = append(*e, v)
	return nil
}

// noExtraArgs refuses leftover positional arguments.
//
// # WHY THIS MATTERS MORE THAN IT LOOKS
//
// Go's flag package STOPS at the first non-flag argument and leaves the rest in
// fs.Args(). Every command here discarded that remainder, so one stray word
// silently dropped every flag after it:
//
//	find -RepositoryName repo -Path team/area typo -Recurse
//
// -Recurse was dropped, an exact lookup ran against a folder path, and the tool
// returned exit 6 - "asked and answered, it is not there" - for a folder that
// IS there. The calling script then publishes. That is exactly the confident
// wrong answer the exit-6 split exists to prevent.
//
// On a mutating command it is worse: a dropped -Group leaves a filter one flag
// wider than the one typed, and that still passes the empty-filter guard.
func noExtraArgs(fs *flag.FlagSet) error {
	if fs.NArg() == 0 {
		return nil
	}
	return fmt.Errorf(
		"%w: unexpected argument %q.\n"+
			"            Everything after it was IGNORED, including any flags.\n"+
			"            Flags must come before positional arguments",
		errUsage, fs.Arg(0))
}

// canonicalCommand gives the two update flags the spellings every other flag
// takes. They are chosen before any flag set exists, so canonicalFlags never
// sees them. Command words are left alone.
func canonicalCommand(arg string) string {
	switch foldFlagName(arg) {
	case "checkupdate":
		return "-CheckUpdate"
	case "selfupdate":
		return "-SelfUpdate"
	}
	return arg
}
