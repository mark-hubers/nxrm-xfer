// Command nxrm-xfer moves files to and from Nexus, and decides when not to move
// them at all.
//
//	nxrm-xfer pull -RepositoryName repo -RepositoryPathOrFile path -LocalTarget dir
//	nxrm-xfer push -RepositoryName repo -RepositoryPath prefix -LocalSource dir
//
// # CREDENTIALS
//
// -UserName takes three forms: a literal account (password from -Password or
// NEXUS_PASSWORD), an op://vault/item/field reference resolved through the op
// CLI, or an AWS Secrets Manager ARN resolved with the built-in AWS client -
// hand-written SigV4, no SDK, so the binary stays a single file with no
// dependencies. NEXUS_USER accepts the same three forms.
//
// What the binary deliberately does NOT do is look up a 1Password item by
// TITLE; that is a this-machine question and the nxrm-xfer-run wrapper answers
// it.
//
// Passwords do not belong on a command line - anything there is readable by
// every user on the machine through ps, which is how a real key leak happened
// here before. -Password exists for the literal form; prefer a reference or
// the environment.
//
// Flag names match the PowerShell tools deliberately, so what you already type
// keeps working.
//
// Written by Mark Hubers.
// See AUTHORS.
package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/signal"
	"strings"
	"syscall"

	"github.com/mark-hubers/nxrm-xfer/internal/retry"
)

// version is stamped at build time with -ldflags. A log that cannot say which
// build produced it starts every bug report with a round trip.
var version = "dev"

// built is the commit date, stamped alongside the version. Taken from git
// rather than the clock so two builds of the same commit are identical.
var built = "unknown"

// printExitCodes lists what the codes mean, so nobody has to open the README to
// script against this.
func printExitCodes() {
	fmt.Print(`
   Exit codes

      0    success, INCLUDING "everything was already there" - a push or
           pull that skipped every file because the checksums all matched
           is the tool working perfectly, not a special case.
           For 'find', the thing exists
      1    something unexpected - server fault, network, a bug
      2    bad arguments. Also: a push or pull source that yields ZERO
           files (empty directory, everything excluded or refused), an
           unknown subcommand, a promote/tag scope guard refusing an
           unscoped filter, and a working-directory config that chose the
           server while a credential is set
      3    no credential, or the server rejected it - including Nexus's
           HTTP 400 "Not authorized for requested path", which is an
           authorization answer wearing a 400
      4    bytes moved but failed the check afterwards: checksum different,
           or size wrong when the server offers no checksum
      5    some files transferred, some failed
      6    'find' only: asked and answered, it is not there

   6 is separate from 1 on purpose. If "not found" and "something broke" shared
   a code, a script would treat a dead VPN as "not published yet" and publish
   again.

      nxrm-xfer find -RepositoryName repo -Path thing.jar -Quiet
      case $? in
         0) echo "already there" ;;
         6) echo "not there, publishing" ;;
         *) echo "could not tell - stopping" ; exit 1 ;;
      esac

`)
}

// defaultServer is the server used when nothing names one - not a const but
// a variable, so a build can change it without a code change:
//
//	go build -ldflags "-X main.defaultServer=" ./cmd/nxrm-xfer
//
// blanks it entirely (a public build should have NO default: somebody at
// another company forgetting the flag must get an error, not a quiet request
// to this URL), and any organisation can point their own builds at their own
// server the same way. An organisation's build sets it.
var defaultServer = ""

// Exit codes, so a pipeline can branch on WHAT failed instead of grepping the
// output for wording that may change.
//
// # NOTHING TRANSFERRED IS STILL SUCCESS
//
// There is deliberately no code for "nothing to do". Skipping everything is the
// tool working exactly as intended, and most CI systems treat any non-zero exit
// as a failed step - so a distinct code there would turn the best possible
// outcome into a red build. A workflow that needs to act on the counts reads
// them from the summary line, or from the step summary under GitHub Actions.
const (
	exitOK      = 0
	exitError   = 1 // something unexpected
	exitUsage   = 2 // bad arguments
	exitAuth    = 3 // no credential, or Nexus rejected it
	exitVerify  = 4 // bytes moved but the checksum did not match afterwards
	exitPartial = 5 // some files transferred, some failed

	// exitNotFound is 'find' only, and is deliberately NOT 1.
	//
	// If "not found" shared a code with "something went wrong", a script
	// would read a dead VPN or an expired credential as "not published
	// yet" and publish again. 6 means the question was asked and
	// answered; anything that stopped it being answered keeps its own
	// code.
	exitNotFound = 6
)

// Sentinel errors carrying an exit code. Wrapped rather than compared by string
// so the message can be improved without breaking a pipeline that branches on
// the code.
var (
	errAuthFailed   = errors.New("authentication failed")
	errVerifyFailed = errors.New("verification failed after transfer")
	errPartial      = errors.New("some files did not transfer")
	errNotFound     = errors.New("not found")
	// errUsage is for arguments, so the documented table is true. A code
	// that is documented but not produced is worse than none: a script
	// written against it branches wrongly and nothing says so.
	errUsage = errors.New("bad arguments")
)

func main() {
	// A leftover .old from a Windows self-update, which could not be deleted
	// while that process still held it. Silent and best-effort: an untidy file
	// is not a reason to refuse to run.
	cleanOldBinary()

	// -version before anything else. A tool that cannot report its own build
	// forces a guess, and the guess is usually "the latest one", which is
	// exactly the assumption that wastes an afternoon.
	// The help surfaces answer to EVERY reasonable spelling.
	//
	// Humans and AI agents discover an unknown tool the same way: they run
	// -h or --help first, and learn everything else from what that prints.
	// That chain is only as strong as its first link, and the first link
	// used to accept one spelling per surface, case-sensitively - so
	// `nxrm-xfer --help` fell through to "unknown command" and exited 2,
	// which is where discovery ends for an agent.
	//
	// helpTopic normalises the first argument only, and maps it onto help
	// words alone - none of which is a command, so nothing real can be
	// swallowed.
	if len(os.Args) > 1 {
		switch helpTopic(os.Args[1]) {
		case "help":
			usage()
			os.Exit(exitOK)
		case "howitworks":
			printHowItWorks()
			os.Exit(exitOK)
		case "aihelp":
			printAiHelp()
			os.Exit(exitOK)
		case "examples":
			printExamples()
			os.Exit(exitOK)
		case "exitcodes":
			printExitCodes()
			os.Exit(exitOK)
		case "version":
			fmt.Printf("nxrm-xfer %s (%s)\n", version, built)
			// stderr: a script reading the version gets the one line above.
			fmt.Fprintln(os.Stderr, "   Is a newer one out?  nxrm-xfer -CheckUpdate")
			os.Exit(exitOK)
		}
	}
	if len(os.Args) < 2 {
		usage()
		os.Exit(exitUsage)
	}

	// AFTER the help surfaces, never before. Running `nxrm-xfer -h` to find
	// out what this thing is must not write a file into somebody's home
	// directory as a side effect of asking a question.
	ensureStarterConfig()

	// Ctrl-C cancels the context, which reaches every request and every retry
	// wait. Before this, an interrupt during a 30 second backoff did nothing
	// until the wait ended - and on a push that meant the whole 50 second
	// schedule had to run out first, which reads as a hang.
	//
	// stop() is called on the way out so the signal handler is not left
	// installed, which matters because os.Exit below skips deferred calls.
	ctx, stop := signal.NotifyContext(context.Background(),
		os.Interrupt, syscall.SIGTERM)
	defer stop()

	var err error
	os.Args[1] = canonicalCommand(os.Args[1])
	switch os.Args[1] {
	case "push":
		err = runPush(ctx, os.Args[2:])
	case "find":
		err = runFind(ctx, os.Args[2:])
	case "promote":
		err = runPromote(ctx, os.Args[2:])
	case "tag":
		err = runTag(ctx, os.Args[2:])
	case "whoami":
		err = runWhoami(ctx, os.Args[2:])
	case "server":
		err = runServer(ctx, os.Args[2:])
	case "pull":
		err = runPull(ctx, os.Args[2:])
	case "checkupdate", "-CheckUpdate", "selfupdate", "-SelfUpdate":
		err = runUpdate(ctx, os.Args[1], os.Args[2:])
	case "-h", "--help", "help":
		usage()
		return
	default:
		fmt.Fprintf(os.Stderr, "   -ERROR-  unknown command %q\n\n", os.Args[1])
		usage()
		os.Exit(exitUsage)
	}

	if err != nil {
		// A find that found nothing is an ANSWER, not a failure. Printing
		// -ERROR- for it puts a red herring in a build log that somebody
		// then spends an afternoon on. The exit code carries the result.
		if errors.Is(err, errNotFound) {
			os.Exit(exitNotFound)
		}
		fmt.Fprintf(os.Stderr, "   -ERROR-  %v\n", err)
		if hint := unreachableHint(err); hint != "" {
			fmt.Fprint(os.Stderr, hint)
		}
		ghaError(err)
		os.Exit(exitCodeFor(err))
	}
}

// unreachableHint turns "dial tcp 216.6.210.39:443: i/o timeout" into what
// to check, when the error means no connection was ever made. It names the
// address that did not answer rather than guessing a cause: through a proxy
// that address is the proxy, and the fix is the tunnel, not the network.
func unreachableHint(err error) string {
	why, ok := retry.NoConnection(err)
	if !ok {
		return ""
	}
	switch {
	case retry.HostNotFound(err):
		return "            " + why + ".\n" +
			"            Check that name, or that the VPN is up if the name\n" +
			"            only resolves on the work network.\n"
	case retry.ThroughProxy(err):
		return "            " + why + ".\n" +
			"            The proxy is up. Check that the machine at its far end\n" +
			"            can reach the server.\n"
	}
	return "            " + why + ".\n" +
		"            Off the work network? Set a proxy with -Proxy, NXRM_XFER_PROXY,\n" +
		"            or Proxy in your config. If one is set, check that it is running.\n"
}

// helpTopic maps one argument onto a help surface, forgiving the spelling:
// case, leading dashes, and internal dashes all normalise away, so -AiHelp,
// --ai-help and aihelp are the same word. Returns "" for anything that is not
// a help word.
func helpTopic(arg string) string {
	s := strings.ToLower(strings.TrimLeft(arg, "-"))
	s = strings.ReplaceAll(s, "-", "")
	switch s {
	case "h", "help":
		return "help"
	case "howitworks":
		return "howitworks"
	case "aihelp":
		return "aihelp"
	case "examples":
		return "examples"
	case "exitcodes":
		return "exitcodes"
	case "version", "v":
		return "version"
	}
	return ""
}

// defaultNote names the compiled-in default server in help, or nothing when
// the build has none - a public build must not advertise a URL it will not
// use.
func defaultNote() string {
	if defaultServer == "" {
		return ""
	}
	return ": " + defaultServer
}

// updateSourceNote is the sentence in -h that says where the update flags
// look. Same rule as defaultNote: a build with no source must not name one.
func updateSourceNote() string {
	if defaultUpdateRepo == "" {
		return "This build has no built-in update source."
	}
	return "Both update flags read " + defaultUpdateRepo + defaultUpdatePrefix + "."
}

func usage() {
	fmt.Fprint(os.Stderr, `
NAME
   nxrm-xfer - move files to and from Nexus, skipping what has not changed

SYNOPSIS
   nxrm-xfer pull    <repo>/<path> | <repo> <path>  [<local file or dir>] [-Recurse]
   nxrm-xfer pull    -RepositoryName <repo> -RepositoryPathOrFile <path> [-LocalTarget <dir>] [-Recurse]
   nxrm-xfer push    <local> <repo>/<folder in repo> [-Recurse]
   nxrm-xfer push    -RepositoryName <repo> [-RepositoryPath <folder in repo>] -LocalSource <dir|file> [-Recurse]
                     (maven2 refuses -RepositoryPath: the folder layout is the coordinates)
   nxrm-xfer find    <repo>/<path> | <repo> <path>  [-Recurse] [-Pattern <glob>]
   nxrm-xfer find    -RepositoryName <repo> -Path <path> [-Recurse] [-Pattern <glob>]
   nxrm-xfer whoami  [-RepositoryName <repo>]
   nxrm-xfer promote -Repository <src> -To <dest> <filter>...
   nxrm-xfer tag     list|get|create|delete|apply|unapply ...
   nxrm-xfer server  add|list|default|remove ...
   nxrm-xfer -v | --version                  which version this is
   nxrm-xfer -CheckUpdate | -SelfUpdate      is a newer release out / install it
   nxrm-xfer -Examples | -ExitCodes | -HowItWorks | -AiHelp

DESCRIPTION
   One binary, nothing to install (op:// references need the op CLI).
   It hashes both ends before moving anything, and a file whose checksum
   already matches at the far end is not touched. On push that pays off
   twice: no upload for bytes that already match (the local file is still
   read, to hash it), and Nexus's "last modified" on that file keeps
   MEANING something - a blind re-push of identical bytes makes
   every file look like it changed today, destroying the only record of
   when it actually last did. Pull is the same win in reverse: a big tree
   where only a few files changed downloads just those few, not
   everything.

   find answers "is it on the server": exit 0 found, 6 not found, so a
   script can branch on it. whoami proves the credential while moving
   nothing - run it first when anything auth-shaped fails. -CheckUpdate
   says whether a newer release is published (never changes anything);
   -SelfUpdate downloads it, verifies it, and replaces this binary.

   promote MOVES components between repositories, and tag create, delete,
   apply and unapply change the server. Running them again does not undo
   them. Use -Dryrun first and read the matched count: a filter that
   matches nothing exits 0.

EXAMPLES
   This one works as typed, on any OS - a real file kept on the server
   for exactly this. A read with no credential proceeds anonymously,
   like curl, and says so on stderr:

      nxrm-xfer pull `+exampleRepo+`/examples/hello.txt

   Every command, with real working examples - one line each, so they
   paste into any shell:   nxrm-xfer -Examples

OPTIONS (push, pull, find, whoami, promote and tag; each lists its own with -h)
   -RepoServerUrl <url>   the server, as a raw URL
   -Server <name>         the server, by the name saved in .nxrm-xfer.conf
                          ('nxrm-xfer server add' sets these up). With
                          neither flag: a profile's RepoServerUrl, then
                          NXRM_XFER_SERVER, then the config Default, then
                          the built-in default`+defaultNote()+`
   -Proxy <url>           a proxy for this tool only (or NXRM_XFER_PROXY).
                          For SOCKS use socks5h://
   -Anonymous             send no credentials at all (reads usually work;
                          writes never do)
   -Dryrun                report what would happen, touch nothing
   -Json                  one JSON document on stdout, for CI (push, pull,
                          find, whoami; promote and tag refuse it, exit 2)
   -Quiet                 results only
   -Debug1 / -Debug2      decisions and why / full URLs and bodies

CREDENTIALS
   -UserName (or NXRM_XFER_USER) takes a literal account, an
   op://vault/item/field 1Password reference (resolved through the op
   CLI, which must be installed and signed in), or an AWS Secrets
   Manager ARN (arn:aws:secretsmanager:...) - the ARN form is resolved
   by the binary itself. The password for a literal account comes from
   NXRM_XFER_PASSWORD, or -Password, which works but warns: a command line
   is visible to ps, shell history and CI logs.
   NXRM_XFER_USER and NXRM_XFER_PASSWORD are read as a pair. If either is
   set, NEXUS_USER / NEXUS_PASSWORD are ignored, so a NEXUS_PASSWORD
   exported for another tool is never sent. With neither set, NEXUS_USER
   and NEXUS_PASSWORD are used. A UserName in your config profile names
   the account ahead of both pairs.
   A ./.nxrm-xfer.conf in the working directory arrives with a git clone,
   so it may not choose the account, and if it chose the server or proxy
   while a credential is set the run stops with exit 2. Type
   -RepoServerUrl (and -Proxy, if it set one), or set NXRM_XFER_CONF to any
   other config file. Its LocalSource and LocalTarget must stay inside the
   directory, or the run stops with exit 2.
   In automation the ARN form resolves through the job's own AWS role, with
   no secret stored in CI.

EXIT STATUS
   0 is success, INCLUDING "everything was already there". 3 means the
   credential, 6 is find saying "not there" with authority. The full
   contract:   nxrm-xfer -ExitCodes

SEE ALSO
   nxrm-xfer -Examples      real working examples, matched to this OS
   nxrm-xfer -HowItWorks    the checksum story, in full
   nxrm-xfer -AiHelp        complete briefing for an AI agent
   Repository: `+sourceRepo+`

`)
}
