// Package secret turns a user reference into a real username and password.
//
// # THE IDEA COMES FROM THE POWERSHELL TOOLS, AND IT IS A GOOD ONE
//
// One parameter carries both WHO you are and WHERE the credential lives. The
// prefix decides:
//
//	op://vault/item/field                1Password
//	arn:aws:secretsmanager:region:...    AWS Secrets Manager
//	anything else                        a literal username
//
// The payoff is what a script looks like afterwards. There is no password to
// pass, no password to store in CI, and nothing to redact from a log - the
// command line says which secret to read and nothing else. On a runner with an
// instance role or an OIDC trust, there is no long-lived AWS key either.
//
// The AWS secret supplies BOTH fields, so the reference does not even have to
// name the account - it is whatever the secret says it is. That matters when a
// service account is rotated: the secret changes, every caller keeps working.
package secret

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os/exec"
	"sort"
	"strings"
	"time"

	"github.com/mark-hubers/nxrm-xfer/internal/awsauth"
)

// Prefixes recognised. Exported so help text and tests use the same strings the
// dispatch does, rather than a second copy that can drift.
const (
	OnePasswordPrefix = "op:/"
	SecretsARNPrefix  = "arn:aws:secretsmanager:"
)

// Resolved is the answer.
type Resolved struct {
	User   string
	Pass   string
	Source string // for debug output; never contains the password
}

// Resolver holds what the lookups need. Fields are exported so a test can point
// them somewhere harmless.
type Resolver struct {
	HTTP *http.Client
	Now  time.Time

	// OnePasswordAccount is the 1Password account URL passed to op as
	// --account. Empty means name none, and op uses the account it is signed
	// in to. An organisation's build sets it, so the same op: reference
	// works for everyone there without a flag.
	OnePasswordAccount string

	// SecretKeys names the two JSON fields to read, as "idkey,pwkey". Empty
	// means auto-detect. It exists because a secret created by another team is
	// not going to use our field names, and being unable to read it would be a
	// silly reason not to use the tool.
	SecretKeys string

	// endpointOverride points Secrets Manager at a test server. Unexported: it
	// is a testing seam, not a supported way to talk to another endpoint.
	endpointOverride string

	// runOP is the 1Password lookup, replaceable in tests. Shelling out to op
	// is not a compromise: 1Password has no credential a tool could hold, the
	// desktop app IS the authentication, and reimplementing that is neither
	// possible nor desirable.
	runOP func(ctx context.Context, account, ref string) (string, error)
}

// NewResolver builds a resolver with the real lookups wired in.
func NewResolver(hc *http.Client, now time.Time) *Resolver {
	return &Resolver{
		HTTP:  hc,
		Now:   now,
		runOP: runOPCommand,
	}
}

// opArgs is the op command line for one lookup. --account is only named when
// there is one to name: an empty --account makes op fail, and naming one
// organisation's account here sent everybody else's references to it.
func opArgs(account, ref string) []string {
	if account == "" {
		return []string{"read", ref}
	}
	return []string{"read", "--account", account, ref}
}

// IsReference reports whether userRef is a secret to be looked up rather than
// a plain account name.
//
// It exists so the command layer can decide whether a password from the
// ENVIRONMENT applies, without keeping its own copy of the prefix list. The
// copy is the danger: Resolve below refuses a password handed in alongside a
// reference, so a caller working from a stale list would inject NEXUS_PASSWORD
// into an op:// setup and turn a working credential into a hard error. A third
// reference shape added to the switch is then also added here, once.
func IsReference(userRef string) bool {
	return strings.HasPrefix(userRef, OnePasswordPrefix) ||
		strings.HasPrefix(userRef, SecretsARNPrefix)
}

// Resolve returns the username and password for a reference.
//
// pass is used only for the literal case. Passing a password alongside an op:
// or arn: reference is a mistake worth naming rather than quietly ignoring:
// whichever one the caller believed was in effect, the other was.
func (r *Resolver) Resolve(ctx context.Context, userRef, pass string) (Resolved, error) {
	switch {
	case strings.HasPrefix(userRef, OnePasswordPrefix):
		if pass != "" {
			return Resolved{}, fmt.Errorf(
				"a password was given alongside a 1Password reference - drop one of them")
		}
		return r.fromOnePassword(ctx, userRef)

	case strings.HasPrefix(userRef, SecretsARNPrefix):
		if pass != "" {
			return Resolved{}, fmt.Errorf(
				"a password was given alongside a Secrets Manager ARN - drop one of them")
		}
		return r.fromSecretsManager(ctx, userRef)

	case userRef == "":
		return Resolved{}, fmt.Errorf("no username given")

	case pass == "":
		return Resolved{}, fmt.Errorf("no password given for %q", userRef)

	default:
		return Resolved{User: userRef, Pass: pass, Source: "given directly"}, nil
	}
}

// fromOnePassword reads a field and derives the username from the reference.
//
// The username is the text after the last slash, which is how the PowerShell
// does it and therefore how every existing reference is written.
func (r *Resolver) fromOnePassword(ctx context.Context, ref string) (Resolved, error) {
	// A real reference is op://VAULT/ITEM/FIELD - two slashes.
	//
	// The prefix test above deliberately accepts one, because that is what the
	// PowerShell tools have always matched on, so an op:// reference passes it.
	// But a reference with only ONE slash is a typo, and handing it to op
	// produces a message about reference syntax that does not say which of the
	// two forms was meant. Naming it here is the shorter road.
	if !strings.HasPrefix(ref, "op://") {
		return Resolved{}, fmt.Errorf(
			"1Password reference %q has a single slash.\n"+
				"            It should be op://VAULT/ITEM/FIELD", ref)
	}

	user := ref
	if i := strings.LastIndex(ref, "/"); i >= 0 {
		user = ref[i+1:]
	}
	if user == "" {
		return Resolved{}, fmt.Errorf("1Password reference ends in a slash, so it names no field: %q", ref)
	}

	val, err := r.runOP(ctx, r.OnePasswordAccount, ref)
	if err != nil {
		// The hint is chosen from what actually went wrong.
		//
		// It used to append "is the desktop app unlocked?" to every failure,
		// including the case where the CLI was not installed at all. Advice
		// that does not match the cause is worse than no advice: it sends
		// someone to check a thing that was never the problem.
		return Resolved{}, fmt.Errorf("1Password lookup failed for %q: %w%s",
			ref, err, onePasswordHint(err))
	}
	val = strings.TrimSpace(val)
	if val == "" {
		return Resolved{}, fmt.Errorf("1Password returned nothing for %q", ref)
	}
	return Resolved{User: user, Pass: val, Source: "1Password " + ref}, nil
}

func runOPCommand(ctx context.Context, account, ref string) (string, error) {
	if _, err := exec.LookPath("op"); err != nil {
		return "", errOPNotInstalled
	}
	// The reference is an argument, not the secret. The VALUE comes back on
	// stdout and never appears on a command line.
	cmd := exec.CommandContext(ctx, "op", opArgs(account, ref)...)

	// op explains itself on STDERR, and that explanation was being thrown away.
	// "exit status 1" collapsed three completely different problems - the item
	// does not exist, the vault is not shared with you, the app is locked -
	// into one message that names none of them.
	var stderr strings.Builder
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		if msg := strings.TrimSpace(stderr.String()); msg != "" {
			return "", fmt.Errorf("%s", firstLine(msg))
		}
		return "", err
	}
	return string(out), nil
}

// errOPNotInstalled is a sentinel so the hint can tell this apart from a
// lookup that ran and failed.
var errOPNotInstalled = errors.New("1Password CLI (op) is not installed")

// firstLine keeps op's message to one line. Its errors often carry several
// lines of usage text underneath, which buries the sentence that matters.
func firstLine(s string) string {
	if i := strings.IndexByte(s, '\n'); i >= 0 {
		return strings.TrimSpace(s[:i])
	}
	return s
}

// onePasswordHint suggests a fix, but only one that fits the failure.
func onePasswordHint(err error) string {
	switch {
	case errors.Is(err, errOPNotInstalled):
		return "\n            Install it, or use an AWS secret ARN instead, which needs nothing installed"

	case mentionsAny(err, "not signed in", "session expired", "authorization", "unlock", "locked"):
		return "\n            Unlock the 1Password desktop app. Over ssh it cannot show its prompt," +
			"\n            so it has to be unlocked on the machine itself"

	case mentionsAny(err, "isn't an item", "not found", "no item", "doesn't exist"):
		return "\n            Check the reference. It is op://VAULT/ITEM/FIELD, and the vault must" +
			"\n            be shared with the account you are signed in as"

	default:
		// No guess. A wrong hint costs more than a missing one.
		return ""
	}
}

func mentionsAny(err error, subs ...string) bool {
	msg := strings.ToLower(err.Error())
	for _, s := range subs {
		if strings.Contains(msg, strings.ToLower(s)) {
			return true
		}
	}
	return false
}

// fromSecretsManager reads a secret whose JSON carries both fields.
//
// The shape is the one the PowerShell expects and the one existing
// secrets already use:
//
//	{"id": "upload-team-...", "pw": "..."}
func (r *Resolver) fromSecretsManager(ctx context.Context, arn string) (Resolved, error) {
	region, err := awsauth.RegionFromARN(arn)
	if err != nil {
		return Resolved{}, err
	}
	creds, err := awsauth.FindCredentials(ctx, r.HTTP)
	if err != nil {
		return Resolved{}, err
	}
	sv, err := awsauth.GetSecret(ctx, r.HTTP, creds, region, arn, r.endpointOverride, r.Now)
	if err != nil {
		return Resolved{}, err
	}

	user, pass, shape, err := readSecretShape(sv.Name, sv.String, r.SecretKeys)
	if err != nil {
		return Resolved{}, err
	}
	return Resolved{
		User:   user,
		Pass:   pass,
		Source: fmt.Sprintf("AWS Secrets Manager (%s) via %s", shape, creds.Source),
	}, nil
}

// knownShapes are the field-name pairs tried in order when nothing is
// specified. "id"/"pw" is the first convention this tool met and comes first; the other two
// are what AWS-generated secrets and most other teams use.
var knownShapes = [][2]string{
	{"id", "pw"},
	{"username", "password"},
	{"user", "pass"},
}

// readSecretShape pulls a username and password out of a secret.
//
// # WHY THIS IS NOT JUST json.Unmarshal INTO ONE STRUCT
//
// It used to be, and it only accepted {"id","pw"}. Any secret created by
// another team, or generated by AWS, parses cleanly into that struct and
// yields two empty strings - so the failure arrived much later as a 401 from
// Nexus, pointing at the wrong system entirely.
//
// Trying several shapes and NAMING the one that matched turns that into an
// answer at the point of failure.
func readSecretShape(name, body, override string) (user, pass, shape string, err error) {
	body = strings.TrimSpace(body)

	var fields map[string]any
	if e := json.Unmarshal([]byte(body), &fields); e != nil {
		// Not JSON. Treat the whole value as the password and take the account
		// name from the last segment of the secret name - the same rule the
		// 1Password path uses, and the shape existing secret ARNs
		// already have:
		//    .../secret:team/nexus/serviceid/upload-team-allrepo
		if body == "" {
			return "", "", "", fmt.Errorf("secret %q is empty", name)
		}
		u := name
		if i := strings.LastIndex(u, "/"); i >= 0 {
			u = u[i+1:]
		}
		if u == "" || u == name {
			return "", "", "", fmt.Errorf(
				"secret %q is a plain string and its name has no /account suffix,\n"+
					"            so there is no username to use. Store it as JSON instead:\n"+
					"               {\"id\": \"ACCOUNT\", \"pw\": \"...\"}", name)
		}
		return u, body, "plain string, account from the secret name", nil
	}

	str := func(k string) string {
		if v, ok := fields[k]; ok {
			if s, ok := v.(string); ok {
				return s
			}
		}
		return ""
	}

	if override != "" {
		parts := strings.Split(override, ",")
		if len(parts) != 2 || strings.TrimSpace(parts[0]) == "" || strings.TrimSpace(parts[1]) == "" {
			return "", "", "", fmt.Errorf(
				"-SecretKeys must be two field names separated by a comma, for example: id,pw")
		}
		uk, pk := strings.TrimSpace(parts[0]), strings.TrimSpace(parts[1])
		u, p := str(uk), str(pk)
		if u == "" || p == "" {
			return "", "", "", fmt.Errorf(
				"secret %q has no %q and %q fields. It has: %s",
				name, uk, pk, strings.Join(fieldNames(fields), ", "))
		}
		return u, p, fmt.Sprintf("%s/%s, as given", uk, pk), nil
	}

	for _, s := range knownShapes {
		if u, p := str(s[0]), str(s[1]); u != "" && p != "" {
			return u, p, s[0] + "/" + s[1], nil
		}
	}

	// Listing what the secret DOES contain is the whole value of this message.
	// Field names are not secret; the values are, and none are shown.
	return "", "", "", fmt.Errorf(
		"secret %q has none of the expected id/pw, username/password or user/pass pairs.\n"+
			"            Its fields are: %s\n"+
			"            Name them with -SecretKeys idfield,pwfield",
		name, strings.Join(fieldNames(fields), ", "))
}

// fieldNames lists the keys, sorted so the message is stable between runs.
func fieldNames(m map[string]any) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	if len(out) == 0 {
		return []string{"(none)"}
	}
	return out
}
