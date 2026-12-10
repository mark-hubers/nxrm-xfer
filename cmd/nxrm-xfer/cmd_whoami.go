package main

import (
	"context"
	"flag"
	"fmt"
	"strings"

	"github.com/mark-hubers/nxrm-xfer/internal/nexus"
)

// serverVersion is what the server said about itself, read off the Server
// header of a response already made - no extra request, no privilege needed.
//
// A reverse proxy may replace the header with its own, and the public proxy
// does: it answers nginx/1.30.4, which is not a Nexus version and must not
// be printed as one.
func serverVersion(client *nexus.Client) string {
	switch {
	case client.Server == "":
		return "(version not disclosed)"
	case nexusVersion(client.Server) != "":
		return client.Server
	default:
		return "(version not disclosed; fronted by " + client.Server + ")"
	}
}

// nexusVersion returns the Server header when it is Nexus's own, else "".
func nexusVersion(header string) string {
	if strings.HasPrefix(header, "Nexus/") {
		return header
	}
	return ""
}

// describeIdentity says which account is in use, without ever printing the
// secret. Naming the account is what makes a permissions failure diagnosable.
func describeIdentity(c *nexus.Client) string {
	if c.Anonymous() {
		return "(anonymous, no credentials sent)"
	}
	return c.Username
}

// runWhoami resolves the credential and asks Nexus whether it works, moving no
// artifacts.
//
// # WHY THIS EXISTS
//
// Setting up OIDC or a Secrets Manager grant is where people get stuck, and
// until now the only way to find out whether it worked was to run a real push
// and interpret whatever broke. That conflates four separate questions:
//
//	is there an AWS credential at all, and where did it come from
//	may it read the secret
//	does the secret have a shape we understand
//	does Nexus accept the account inside it
//
// Each has a different fix and a different owner. This answers them in order
// and stops at the first one that fails, so the error names the actual step.
func runWhoami(ctx context.Context, args []string) error {
	fs := flag.NewFlagSet("whoami", flag.ExitOnError)
	var c commonFlags
	addCommon(fs, &c)
	if err := parseCommand(fs, args, &c); err != nil {
		return err
	}
	// A read: with nothing provided it checks the anonymous door, which is a
	// legitimate question in its own right - see credentials().
	c.readDefaultsAnonymous = true

	d := startDebug(c)
	if !c.jsonOut {
		fmt.Printf("   server : %s\n", c.server)
	}

	user, pass, err := credentials(ctx, &c, d)
	if err != nil {
		// Reported as-is. The resolver's messages already name the step that
		// failed, and wrapping them here would bury that.
		return err
	}

	// The identity line comes from describeIdentity, the one place that owns
	// that wording - whoami used to hardcode its anonymous half, which would
	// have drifted the first time the wording changed.
	//
	// whoami prints with bare Printf rather than say() DELIBERATELY: its
	// output IS its result, so -Quiet does not apply here. It also does not
	// use connect(), because it reports between connect's steps.
	client := newClient(c, user, pass, d)
	if !c.jsonOut {
		fmt.Printf("   as     : %s\n", describeIdentity(client))
	}
	st, err := client.CheckAuth(ctx)
	if err != nil {
		return fmt.Errorf("could not reach Nexus: %w", err)
	}
	if !c.jsonOut {
		fmt.Printf("   nexus  : %s\n", serverVersion(client))
	}

	// -Json: the verdict as data. The document is built alongside the prose
	// path and emitted at every post-answer return, so the exit-code
	// contract is untouched - the code is still the verdict, the document
	// the detail, same rule as push/pull/find.
	doc := jsonWhoamiResult{
		Command: "whoami", Server: c.server, As: describeIdentity(client),
		ServerVersion: nexusVersion(client.Server), ServerHeader: client.Server,
		Authenticated: st.Authenticated, Anonymous: st.Anonymous,
		ServerFault: st.ServerFault, Detail: st.Detail, StatusCode: st.StatusCode,
	}
	finish := func(verdict error) error {
		if c.jsonOut {
			if err := emitWhoamiJSON(doc); err != nil {
				return err
			}
		}
		return verdict
	}

	// Three answers, not two. "The server did not answer as a Nexus" is not
	// an auth verdict, and reporting it as one sent the reader to the wrong
	// fix: anonymous mode called a dead server a pass, and credentialed mode
	// called a wrong URL a bad password.
	switch {
	case st.ServerFault:
		if !c.jsonOut {
			fmt.Printf("   auth   : -ERROR-  %s\n", st.Detail)
		}
		return finish(fmt.Errorf("%s - check -RepoServerUrl before blaming the credential",
			st.Detail))
	case st.Authenticated:
		if !c.jsonOut {
			fmt.Printf("   auth   : -PASS-   %s\n", st.Detail)
		}
	case st.Anonymous:
		// A definite no from a real Nexus: anonymous access is off. That is an
		// auth answer, and the question this command exists to ask.
		if !c.jsonOut {
			fmt.Printf("   auth   : -ERROR-  %s\n", st.Detail)
		}
	default:
		if !c.jsonOut {
			fmt.Printf("   auth   : -ERROR-  %s (HTTP %d)\n", st.Detail, st.StatusCode)
		}
	}

	// An optional second question, because "my credential works" and "I can
	// write to THAT repository" are different things and people conflate them.
	if c.repo != "" {
		r, err := client.GetRepository(ctx, c.repo)
		if err != nil {
			doc.RepoName, doc.RepoError = c.repo, err.Error()
			if !c.jsonOut {
				fmt.Printf("   repo   : -ERROR-  %s: %v\n", c.repo, err)
			}
			// THE AUTH VERDICT WINS WHEN IT WAS A NO.
			//
			// Measured 2026-08-29: with anonymous refused (401) and the named
			// repository absent (404), whoami printed
			//    auth   : -ERROR-  anonymous access is not allowed here
			//    repo   : -ERROR-  myrepo: repository "myrepo": HTTP 404
			// and exited 1 - "the server did not answer as a Nexus, check the
			// URL". It had just said the credential was refused. Exit 3 is the
			// documented answer for that, and this is the command the docs say
			// to run FIRST when anything auth-shaped fails, so the wrong code
			// sends the reader to the wrong fix. A repo lookup cannot be
			// trusted to diagnose anything once the door has already been shut:
			// a 404 there may only mean the credential cannot see it.
			if !st.Authenticated {
				return finish(errAuthFailed)
			}
			// Auth PASSED, so this is a real second question and its own error
			// is the useful one. Returned as-is, NOT as errAuthFailed:
			// exitCodeFor already sends a 401/403 to exit 3 and everything else
			// to 1 - and "everything else" here is usually a repo-name typo or
			// a server fault, which blaming the credential for sent someone to
			// the wrong fix.
			return finish(err)
		}
		doc.RepoName, doc.RepoFormat, doc.RepoType = r.Name, r.Format, r.Type
		if !c.jsonOut {
			fmt.Printf("   repo   : %s  format=%s type=%s\n", r.Name, r.Format, r.Type)
		}
	}

	if !st.Authenticated {
		// A real Nexus said no - to the credential, or to anonymous access.
		// Exit 3 either way: the fix is on the credential side.
		return finish(errAuthFailed)
	}
	return finish(nil)
}
