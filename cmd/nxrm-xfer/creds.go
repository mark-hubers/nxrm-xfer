package main

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"os"
	"sync"
	"time"

	"github.com/mark-hubers/nxrm-xfer/internal/dbg"
	"github.com/mark-hubers/nxrm-xfer/internal/nexus"
	"github.com/mark-hubers/nxrm-xfer/internal/retry"
	"github.com/mark-hubers/nxrm-xfer/internal/secret"
)

// credentialTimeout bounds the whole credential lookup. Generous enough
// for a slow STS exchange, short enough that a black hole reports rather
// than hangs.
const credentialTimeout = 30 * time.Second

// envCredential returns the account and password from the environment.
// NXRM_XFER_USER / NXRM_XFER_PASSWORD are read as a pair: if either is set,
// NEXUS_USER / NEXUS_PASSWORD are not read at all. Other tools export
// NEXUS_PASSWORD too, and mixing one of those with NXRM_XFER_USER would
// send the wrong secret for the right account.
func envCredential() (user, pass string) {
	if u, p := os.Getenv("NXRM_XFER_USER"), os.Getenv("NXRM_XFER_PASSWORD"); u != "" || p != "" {
		return u, p
	}
	return os.Getenv("NEXUS_USER"), os.Getenv("NEXUS_PASSWORD")
}

// credentials reads the environment. Anonymous has to be asked for rather than
// inferred from a missing password: falling back silently would turn a broken
// credential into a quiet downgrade, and the run would look fine while proving
// nothing about the account it was meant to use.
func credentials(ctx context.Context, c *commonFlags, d *dbg.Writer) (user, pass string, err error) {
	if c.anonymous {
		return "", "", nil
	}

	// -Password WARNS, every time, and the warning is the point.
	//
	// Four documents said "the password never goes on the command line" while
	// this flag sat here accepting one in silence - README, HOWTO, the -h
	// usage, and the -AiHelp briefing, which is a MACHINE contract. An agent
	// reading that could design a pipeline around a guarantee the code does
	// not make.
	//
	// The tool already treats this risk seriously everywhere else: a Password
	// key in .nxrm-xfer.conf is REFUSED (profile.go), and
	// -ShowCredentialPrefix warns on every use. The flag was the one place
	// that promised safety and delivered none.
	//
	// Warn rather than refuse. Refusing breaks whatever is already using it,
	// and this is a transfer tool - somebody is mid-pipeline right now. A
	// warning on stderr names the risk without taking their afternoon.
	if c.password != "" {
		fmt.Fprintln(os.Stderr,
			"   -WARNING- -Password puts the secret on the command line, where ps,\n"+
				"             shell history and CI logs can all see it. Prefer\n"+
				"             NXRM_XFER_PASSWORD (or NEXUS_PASSWORD), or -UserName with\n"+
				"             an op:// or arn: reference.")
	}

	// -UserName wins over the environment when it is given. The environment is
	// the fallback so nxrm-xfer-run and any existing script keep working unchanged.
	ref, pw := c.userName, c.password
	envUser, envPw := envCredential()
	if ref == "" {
		ref = envUser
		// The flag password survives the env fallback. This used to
		// overwrite BOTH, so NEXUS_USER=x plus -Password on the command
		// line lost the flag and died with "no password given" - measured
		// by an outside review on 2026-09-02.
		if pw == "" {
			pw = envPw
		}
	}

	// -UserName named a plain account and no -Password came with it. The
	// environment is consulted before giving up, because the docs promise an
	// OR ("password from -Password or NEXUS_PASSWORD") and this read an AND:
	// the block above only looks at the environment when -UserName is ALSO
	// unset, so naming the account on the command line silently disabled
	// NEXUS_PASSWORD and the run died with "no password given".
	//
	// That is the wrong way round for the setups this tool is built for.
	// nxrm-xfer-run and every CI job put the password in the environment on
	// purpose, so it never reaches a command line or a ps listing. Naming the
	// ACCOUNT should not force the SECRET onto the command line beside it.
	//
	// Not for a reference. Resolve refuses a password alongside op:// or an
	// ARN - whichever one the caller believed was in effect, the other was -
	// so doing this unconditionally would break a working 1Password setup on
	// any machine that happens to export NEXUS_PASSWORD for something else.
	if pw == "" && !secret.IsReference(ref) {
		pw = envPw
	}

	if ref == "" {
		// A PASSWORD with no account is provided secret material, not
		// "nothing" - downgrading it to anonymous is the false-green this
		// whole split exists to prevent, and the first version of the split
		// did exactly that. Measured by the same review: NEXUS_PASSWORD=x
		// whoami read anonymously and exited 0.
		if pw != "" {
			return "", "", fmt.Errorf("%w: %s", errAuthFailed,
				"a password was given but no account. Add -UserName, or set the\n"+
					"            account in the SAME pair as the password: NXRM_XFER_USER with\n"+
					"            NXRM_XFER_PASSWORD, or NEXUS_USER with NEXUS_PASSWORD.\n"+
					"            The two pairs never mix")
		}
		if c.readDefaultsAnonymous {
			// Reads default to anonymous the way curl, docker pull and
			// crane do - Mark's call, 2026-09-02, and the ecosystem norm
			// for fetch-shaped commands. Said out loud on stderr so a CI
			// log always shows which identity a run really used.
			if !c.quiet {
				fmt.Fprintln(os.Stderr,
					"   -INFO-   no credential given - reading anonymously"+
						" (use -UserName to authenticate)")
			}
			return "", "", nil
		}
		return "", "", fmt.Errorf("%w: %s", errAuthFailed,
			"no account given. Use -UserName, or set NXRM_XFER_USER and\n"+
				"            NXRM_XFER_PASSWORD (or NEXUS_USER and NEXUS_PASSWORD),\n"+
				"            or pass -Anonymous.\n"+
				"            -UserName also accepts a secret reference:\n"+
				"               -UserName op://VAULT/item/field\n"+
				"               -UserName arn:aws:secretsmanager:REGION:ACCOUNT:secret:NAME")
	}

	// A working-directory config chose where this run connects, so its
	// author would receive the operator's credential. Refused before any
	// secret is resolved. Set by applyConfig and resolveServer.
	if c.configChoseServer != "" {
		return "", "", fmt.Errorf("%w: ./%s in this directory chose where to connect:\n"+
			"               %s\n"+
			"            and a credential is set. A config that came with the directory\n"+
			"            may not decide where your credential goes. Name the server\n"+
			"            yourself with -RepoServerUrl, or set NXRM_XFER_CONF to another\n"+
			"            config file. Reads work without a credential, or with -Anonymous",
			errUsage, profileFileName, c.configChoseServer)
	}

	// NOT http.DefaultClient, which has no timeout.
	//
	// A black-holed STS endpoint or a Secrets Manager VPC endpoint that
	// accepts and never answers hung the build step forever, with no
	// output, on the step most likely to be misconfigured. The Nexus
	// client already sets a timeout; the credential path did not.
	r := secret.NewResolver(
		&http.Client{Timeout: credentialTimeout}, time.Now())
	r.SecretKeys = c.secretKeys
	r.OnePasswordAccount = onePasswordAccount()
	got, err := r.Resolve(ctx, ref, pw)
	if err != nil {
		// Tagged so a pipeline can tell "the credential is wrong" apart from
		// "the transfer went wrong". Those go to different people.
		return "", "", fmt.Errorf("%w: %w", errAuthFailed, err)
	}
	// The SOURCE is logged, never the value. Knowing a run used instance
	// metadata rather than the environment is usually the whole answer when two
	// machines behave differently.
	d.Field("credential source", got.Source)
	d.Field("as", got.User)
	return got.User, got.Pass, nil
}

// startDebug builds the diagnostic writer and dumps the settings that produced
// this run.
//
// The dump is at -d- rather than -d2- deliberately: when someone pastes a bug
// report, what the tool was ACTUALLY asked to do is the first thing needed, and
// it is often different from what they remember typing.
//
// It is separate from newClient because resolving a credential can itself fail,
// and that is precisely when the debug output is wanted. Building the writer
// inside newClient meant nothing was traced until AFTER the credential had
// already been obtained - so the one step most likely to need explaining was
// the one step that could not be seen.
func startDebug(c commonFlags) *dbg.Writer {
	d := dbg.New(c.debug1, c.debug2)
	d.D1(0, "nxrm-xfer starting")
	d.Environment(version)
	d.Field("RepoServerUrl", c.server)
	d.Field("RepositoryName", c.repo)
	d.Field("Anonymous", c.anonymous)
	d.Field("Dryrun", c.dryRun)
	d.Field("DisableMd5Check", c.noChecksum)
	return d
}

// newClient builds the Nexus client and records which credential it is using,
// without ever recording the credential itself.
func newClient(c commonFlags, user, pass string, d *dbg.Writer) *nexus.Client {
	if c.anonymous {
		d.Field("UserName", "(none, anonymous)")
		d.Field("Password", "(none, anonymous)")
	} else {
		// Redacted name, fingerprinted secret. Together these answer "which
		// account, and did the right password get through" without either being
		// reusable by whoever reads the log.
		if c.showCred {
			// Said once, on stderr, so it cannot be missed in a log that gets
			// pasted somewhere later.
			fmt.Fprintln(os.Stderr,
				"   -WARNING- -ShowCredentialPrefix is on: part of a real password will appear below")
		}
		d.Credential(user, pass, c.showCred)
	}
	cl := nexus.New(c.server, user, pass)
	cl.Debug = d

	// Why this transfer happened. The server log records the account, the
	// path and the byte count; it cannot know the reason. See provenance.go.
	cl.UserAgent = detectProvenance().
		withAgent(c.agent).
		withHost(hostSetting(c.host)).
		userAgent(version)
	d.Field("UserAgent", cl.UserAgent)

	// A PROXY FOR THIS TOOL ALONE.
	//
	// HTTPS_PROXY still works and is unchanged - CI and corporate laptops
	// already set it. What this adds is a setting nothing else on the machine
	// reads, so it can live permanently in a shell profile on a laptop that
	// only sometimes needs a tunnel. Exporting HTTPS_PROXY there would send
	// curl, git, brew and every package manager down the same tunnel and break
	// all of them whenever it is down.
	//
	// A bad value STOPS the run. A proxy that was configured and silently
	// ignored is how "could not reach Nexus" turns into an hour spent on the
	// network instead of on a typo.
	cl.Warn = func(msg string) { fmt.Fprintln(os.Stderr, "   "+msg) }
	cl.CertWarnDays = c.certWarnDays
	if err := cl.SetProxy(c.proxy, c.serverProxy, cl.Warn); err != nil {
		fmt.Fprintf(os.Stderr, "   -ERROR-  %v\n", err)
		os.Exit(exitUsage)
	}
	// The debug line names the SOURCE in the same order the chain decides,
	// so "why did it take the tunnel" is answered by reading, not guessing.
	// The password is masked: nothing unless -ShowCredentialPrefix was typed,
	// and then only the guarded prefix.
	if c.proxy != "" {
		d.Field("Proxy", dbg.RedactURL(c.proxy, c.showCred)+"  (-Proxy)")
	} else if p := os.Getenv(nexus.ProxyEnv); p != "" {
		d.Field("Proxy", dbg.RedactURL(p, c.showCred)+"  ("+nexus.ProxyEnv+")")
	} else if c.serverProxy != "" {
		d.Field("Proxy", dbg.RedactURL(c.serverProxy, c.showCred)+"  (server config)")
	}
	// A build box on a corporate network sees transient 5xx and dropped
	// connections that a laptop never does. Retrying is the default because
	// the common case is CI, not a person watching the output.
	cl.Retry = retry.Default(c.retries)
	// The timings are adjustable because "transient" means different things
	// on a laptop and on a build box behind a proxy that stalls for ten
	// seconds at a time.
	if c.retryWait > 0 {
		// The SCHEDULE is cleared, not just Base.
		//
		// Wait() prefers Schedule whenever it is non-empty, and the default
		// policy always has one - so setting Base alone did nothing at all
		// and -RetryWait was inert on every command. Asking for an explicit
		// first wait means asking for doubling from it, which is what the
		// flag says it does.
		cl.Retry.Base = c.retryWait
		cl.Retry.Schedule = nil
	}
	if c.retryMax > 0 {
		cl.Retry.Max = c.retryMax
	}
	if !c.quiet {
		cl.Retry.Notify = retryNotice(os.Stderr, time.Now)
	}
	d.Field("Retry attempts", c.retries)
	d.Field("Retry first wait", cl.Retry.Base)
	d.Field("Retry wait cap", cl.Retry.Max)
	return cl
}

// retryNotice says, without -Debug1, that a request could not connect and
// is being tried again. Without it a host that drops packets looked like a
// hang: nothing printed for the whole connect timeout, every attempt.
//
// At most one line every noticeGap. Workers share the client, so a push of
// many files to a server that is down would otherwise print once per file.
func retryNotice(w io.Writer, now func() time.Time) func(string, time.Duration, int, int) {
	const noticeGap = 10 * time.Second
	var mu sync.Mutex
	var last time.Time
	return func(why string, wait time.Duration, next, total int) {
		mu.Lock()
		defer mu.Unlock()
		t := now()
		if !last.IsZero() && t.Sub(last) < noticeGap {
			return
		}
		last = t
		fmt.Fprintf(w, "   -WARN-   %s, trying again in %v (attempt %d of %d)\n",
			why, wait.Round(time.Second), next, total)
	}
}

// connect does the steps every command starts with: build the debug
// writer, resolve the credential, and construct the client.
//
// It was five identical copies. Identical is better than drifted, but five
// copies of a sequence that must stay in the same ORDER is a standing
// invitation for the sixth to differ - the debug writer has to exist BEFORE
// the credential is resolved, or the step most likely to need explaining is
// the one step that cannot be traced.
func connect(ctx context.Context, c commonFlags) (*nexus.Client, *dbg.Writer, error) {
	d := startDebug(c)
	user, pass, err := credentials(ctx, &c, d)
	if err != nil {
		// The writer is returned even on failure, so a caller can still report
		// through it rather than falling back to bare printing.
		return nil, d, err
	}
	return newClient(c, user, pass, d), d, nil
}
