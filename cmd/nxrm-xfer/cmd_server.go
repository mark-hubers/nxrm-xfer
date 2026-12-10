package main

// The server subcommand: the config manages itself.
//
//	nxrm-xfer server add work nexus.example.com     probe, correct, save
//	nxrm-xfer server list                               what is configured
//	nxrm-xfer server default work                       pick the default
//	nxrm-xfer server remove work                        take one out
//
// `add` PROBES BEFORE SAVING. The tool already normalises pasted URLs and
// corrects a wrong or missing /nexus context path at runtime; add runs that
// machinery once, on purpose, and saves the URL that actually answered - so
// the context path is discovered here and never guessed again. An address
// that answers as nothing recognisable is refused rather than saved: a
// config entry that lies is worse than no entry (-Force records it anyway,
// for a server that is temporarily down).

import (
	"context"
	"flag"
	"fmt"
	"net/url"
	"os"
	"sort"
	"strings"

	"github.com/mark-hubers/nxrm-xfer/internal/dbg"
	"github.com/mark-hubers/nxrm-xfer/internal/nexus"
	"github.com/mark-hubers/nxrm-xfer/internal/secret"
)

const serverUsage = `   nxrm-xfer server - manage the named Nexus servers in ` + profileFileName + `

      server add NAME URL [-Proxy P] [-UserName REF] [-Default] [-Force]
      server list
      server default NAME
      server remove NAME

   add probes the URL first and saves the address that actually answered,
   context path included - paste anything from your browser and the base is
   worked out. -Proxy and -UserName are remembered on the entry; a session's
   NXRM_XFER_PROXY still overrides the remembered proxy. Passwords are
   refused; UserName takes an op:// or arn:aws:secretsmanager: reference.
`

// runServer dispatches the server verbs.
func runServer(ctx context.Context, args []string) error {
	if len(args) == 0 {
		fmt.Fprint(os.Stderr, serverUsage)
		return fmt.Errorf("%w: server needs a verb: add, list, default, remove", errUsage)
	}
	switch args[0] {
	case "-h", "--help", "help":
		fmt.Print(serverUsage)
		return nil
	case "add":
		return serverAdd(ctx, args[1:])
	case "list":
		return serverList(args[1:])
	case "default":
		return serverDefault(args[1:])
	case "remove":
		return serverRemove(args[1:])
	}
	return fmt.Errorf("%w: unknown server verb %q - want add, list, default or remove", errUsage, args[0])
}

func serverAdd(ctx context.Context, args []string) error {
	fs := flag.NewFlagSet("server add", flag.ExitOnError)
	proxy := fs.String("Proxy", "", "proxy recorded on this entry, e.g. socks5h://127.0.0.1:9080")
	userName := fs.String("UserName", "", "account or secret reference recorded on this entry")
	makeDefault := fs.Bool("Default", false, "also make this the default server")
	force := fs.Bool("Force", false, "save even when the server cannot be reached right now")
	var pos []string
	rest := args
	for {
		if err := fs.Parse(canonicalFlags(fs, rest)); err != nil {
			return err
		}
		rest = fs.Args()
		if len(rest) == 0 {
			break
		}
		pos = append(pos, rest[0])
		rest = rest[1:]
	}
	if len(pos) != 2 {
		return fmt.Errorf("%w: server add needs exactly NAME and URL, got %d arguments", errUsage, len(pos))
	}
	name, raw := strings.ToLower(pos[0]), pos[1]
	if strings.ContainsAny(name, " \t[]=") || hasControl(name) {
		return fmt.Errorf("%w: %q is not a usable server name - no spaces, control characters, or [ ] =", errUsage, name)
	}
	// The URL is written into the config as a line of text, so a line break
	// inside it IS a config injection: a crafted value smuggles extra keys -
	// a Proxy, say - into the saved entry. Measured by an outside review:
	// -Force saved a URL carrying a newline verbatim. Probed URLs are safe
	// (the probe re-derives the base), so this guards the -Force path and
	// belt-and-braces everything else.
	if hasControl(raw) {
		return fmt.Errorf("%w: the URL contains a control character", errUsage)
	}
	if hasControl(*proxy) || hasControl(*userName) {
		return fmt.Errorf("%w: -Proxy and -UserName cannot contain a control character", errUsage)
	}
	// user:password@ inside the URL would be WRITTEN TO THE CONFIG - a
	// password on disk through the side door, while the front door refuses
	// Password keys outright. Refused before the probe, so the credential is
	// not even sent anywhere. Measured by an outside review: the userinfo
	// survived into the saved Url verbatim.
	if u, err := url.Parse(normaliseGuess(raw)); err == nil && u.User != nil {
		return fmt.Errorf("%w: the URL carries credentials (user@ or user:password@).\n"+
			"            The config never stores a password - use -UserName with an\n"+
			"            op:// or arn:aws:secretsmanager: reference instead", errUsage)
	}
	if strings.HasPrefix(name, "-") {
		// A name like -Default can never be typed back at remove or default
		// without fighting the flag parser.
		return fmt.Errorf("%w: a server name cannot start with %q", errUsage, "-")
	}
	if strings.Contains(*userName, ":") && !secret.IsReference(*userName) {
		// A pasted user:password pair is the classic way a secret lands in a
		// file. Refuse the shape rather than trying to be clever about it.
		return fmt.Errorf("%w: -UserName looks like it may carry a password. Give an account name or an op:// / arn: reference", errUsage)
	}

	saved, detail, err := probeServer(ctx, raw, *proxy)
	if err != nil {
		if !*force {
			return fmt.Errorf("%q did not answer as a Nexus (%v).\n"+
				"            Nothing saved - a config entry that lies is worse than none.\n"+
				"            If the server is just down right now, add -Force", raw, err)
		}
		saved = normaliseGuess(raw)
		fmt.Fprintf(os.Stderr, "   -WARNING- %q was not reachable (%v)\n"+
			"             saved UNVERIFIED as %s because -Force was given\n", raw, err, saved)
	} else {
		fmt.Printf("   probed  : %s\n   answered: %s\n", raw, detail)
	}

	path, err := configFileForWriting()
	if err != nil {
		return err
	}
	entry := &serverEntry{Name: name, URL: saved, Proxy: *proxy, UserName: *userName}
	if err := rewriteServerSection(path, name, entry); err != nil {
		return err
	}
	fmt.Printf("   -PASS-   [server %s] = %s  saved in %s\n", name, saved, path)
	if *makeDefault {
		if err := rewriteDefault(path, name); err != nil {
			return err
		}
		fmt.Printf("   -PASS-   %s is now the default server\n", name)
	}
	return nil
}

// probeServer finds the working base URL for a pasted address. It tries the
// address as given first - a full URL with any context path just works - and
// only then the conventional /nexus context. The client's own context-path
// recovery runs inside each attempt, so the SAVED url is whatever base a real
// request actually succeeded against.
func probeServer(ctx context.Context, raw, proxy string) (base, detail string, err error) {
	candidates := []string{normaliseGuess(raw)}
	if !strings.HasSuffix(strings.TrimRight(candidates[0], "/"), "/nexus") {
		candidates = append(candidates, strings.TrimRight(candidates[0], "/")+"/nexus")
	}
	var lastErr error
	for _, cand := range candidates {
		cl := nexus.New(cand, "", "")
		// The probe identifies itself too: it is the first request a new
		// server ever sees from this tool.
		cl.UserAgent = detectProvenance().userAgent(version)
		if err := cl.SetProxy(proxy, "", func(msg string) { fmt.Fprintln(os.Stderr, "   "+msg) }); err != nil {
			return "", "", err
		}
		st, err := cl.CheckAuth(ctx)
		if err != nil {
			lastErr = err
			continue
		}
		if st.ServerFault {
			// A 5xx answered, but a fault is not proof of a Nexus - saving
			// it records a server nobody verified. Measured by an outside
			// review: HTTP 500 got a -PASS- before this check.
			lastErr = fmt.Errorf("HTTP %d - the server answered with a fault, not as a Nexus", st.StatusCode)
			continue
		}
		// Any real Nexus answer proves the base - 401/403 included: the
		// server is there, it just wants a credential for this endpoint.
		d := fmt.Sprintf("HTTP %d", st.StatusCode)
		if st.Detail != "" {
			d += ", " + st.Detail
		}
		return cl.Base(), d, nil
	}
	return "", "", lastErr
}

// hasControl reports whether s carries any control character - the things
// that turn one config line into two.
func hasControl(s string) bool {
	for _, r := range s {
		if r < 0x20 || r == 0x7f {
			return true
		}
	}
	return false
}

// normaliseGuess turns whatever was pasted into a probe-able URL: scheme
// added when missing, trailing slash trimmed, and the client's own base
// normalisation applied.
func normaliseGuess(raw string) string {
	if !strings.Contains(raw, "://") {
		raw = "https://" + raw
	}
	return nexus.NormaliseBaseURL(strings.TrimRight(raw, "/"))
}

func serverList(args []string) error {
	if len(args) != 0 {
		return fmt.Errorf("%w: server list takes no arguments", errUsage)
	}
	servers, defaultName, path, err := loadServers()
	if err != nil {
		return err
	}
	if len(servers) == 0 {
		fmt.Printf("   no servers configured in %s\n   add one: nxrm-xfer server add NAME URL\n", orNoConfig(path))
		return nil
	}
	names := make([]string, 0, len(servers))
	for n := range servers {
		names = append(names, n)
	}
	sort.Strings(names)
	fmt.Printf("   servers in %s:\n\n", path)
	for _, n := range names {
		e := servers[n]
		mark := "  "
		if n == defaultName {
			mark = "* "
		}
		fmt.Printf("   %s%-12s %s\n", mark, n, e.URL)
		if e.Proxy != "" {
			fmt.Printf("     %-12s proxy: %s\n", "", dbg.RedactURL(e.Proxy, false))
		}
		if e.UserName != "" {
			fmt.Printf("     %-12s user : %s\n", "", e.UserName)
		}
	}
	if defaultName != "" {
		fmt.Printf("\n   * = default. Pick another with: nxrm-xfer server default NAME\n")
	} else {
		fmt.Printf("\n   no default set. Pick one with: nxrm-xfer server default NAME\n")
	}
	return nil
}

func serverDefault(args []string) error {
	if len(args) != 1 {
		return fmt.Errorf("%w: server default needs exactly one NAME", errUsage)
	}
	// Stored names are always lowercase, so fold the typed one the same way
	// -Server and the config parser already do.
	name := strings.ToLower(args[0])
	servers, _, _, err := loadServers()
	if err != nil {
		return err
	}
	if _, ok := servers[name]; !ok {
		return fmt.Errorf("%w: no server named %q. There is: %s", errUsage, args[0], serverNames(servers))
	}
	path, err := configFileForWriting()
	if err != nil {
		return err
	}
	if err := rewriteDefault(path, name); err != nil {
		return err
	}
	fmt.Printf("   -PASS-   %s is now the default server\n", name)
	return nil
}

func serverRemove(args []string) error {
	if len(args) != 1 {
		return fmt.Errorf("%w: server remove needs exactly one NAME", errUsage)
	}
	// Same fold as serverDefault: stored names are always lowercase.
	name := strings.ToLower(args[0])
	servers, defaultName, path, err := loadServers()
	if err != nil {
		return err
	}
	if _, ok := servers[name]; !ok {
		return fmt.Errorf("%w: no server named %q. There is: %s", errUsage, args[0], serverNames(servers))
	}
	if err := rewriteServerSection(path, name, nil); err != nil {
		return err
	}
	fmt.Printf("   -PASS-   removed [server %s] from %s\n", name, path)
	if defaultName == name {
		if err := rewriteDefault(path, ""); err != nil {
			return err
		}
		fmt.Printf("   -WARNING- it was the default server. No default is set now\n")
	}
	return nil
}
