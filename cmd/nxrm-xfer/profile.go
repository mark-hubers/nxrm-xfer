package main

import (
	"bufio"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

// Config profiles: named sets of defaults, so the same six flags are not typed
// on every invocation.
//
//	[testing]
//	RepositoryName = raw-hosted
//	UserName       = arn:aws:secretsmanager:us-east-2:ACCOUNT:secret:team/nexus/x
//	Concurrency    = 4
//
//	nxrm-xfer pull -Profile testing -RepositoryPathOrFile some/path -LocalTarget .
//
// A FLAG ON THE COMMAND LINE ALWAYS WINS
//
// Values load only into flags the caller did NOT set. A profile that could
// override an explicit argument would be a trap: the command would say one
// thing and do another, and the file causing it might be one directory up and
// not even known about.
//
// NO PASSWORDS, EVER
//
// A Password key is refused rather than ignored. This whole tool exists partly
// to keep credentials out of files, and a config file is exactly where someone
// would paste one. Silently ignoring it would be worse than refusing: the run
// would appear to work while the password sat on disk being useless.

// profileFileName is looked for in the working directory first, then the home
// directory. Project-local settings should beat personal ones.
const profileFileName = ".nxrm-xfer.conf"

// findProfileFile returns the config path, or empty if there is none.
func findProfileFile() string {
	if p := os.Getenv("NXRM_XFER_CONF"); p != "" {
		return p
	}
	if _, err := os.Stat(profileFileName); err == nil {
		return profileFileName
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return ""
	}
	p := filepath.Join(home, profileFileName)
	if _, err := os.Stat(p); err == nil {
		return p
	}
	return ""
}

// isWorkingDirConfig reports whether path is the .nxrm-xfer.conf in the
// current directory, however it is spelled: relative, absolute, through a
// symlink, or in another case on a case-insensitive file system. That file
// can arrive with a git clone, so nobody running the tool chose its
// contents - unless the current directory is HOME, where it is the
// operator's own config.
func isWorkingDirConfig(path string) bool {
	if path == "" {
		return false
	}
	a, err := os.Stat(path)
	if err != nil {
		return false
	}
	cwd, err := os.Stat(profileFileName)
	if err != nil || !os.SameFile(a, cwd) {
		return false
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return true
	}
	own, err := os.Stat(filepath.Join(home, profileFileName))
	return err != nil || !os.SameFile(cwd, own)
}

// mutationScope is every flag that selects what promote or tag acts on, or
// where promote moves it: lower-cased key to flag name.
var mutationScope = map[string]string{
	"repository": "Repository", "group": "Group", "name": "Name", "version": "Version",
	"tag": "Tag", "format": "Format", "filter": "Filter", "to": "To",
}

// workingDirIgnored returns why a working-directory config may not set this
// key to this value, or "" when it may. Each entry would let the file's
// author act as whoever runs the tool.
func workingDirIgnored(flagName, value string) string {
	switch {
	case strings.EqualFold(flagName, "Host") &&
		strings.EqualFold(strings.TrimSpace(value), hostAuto):
		return "it may not turn on hostname reporting. Use -Host auto, " + hostEnv
	case strings.EqualFold(flagName, "UserName"):
		return "it may not choose the account. Use -UserName, NXRM_XFER_USER"
	case strings.EqualFold(flagName, "ShowCredentialPrefix"):
		return "it may not print part of your password. Use -ShowCredentialPrefix"
	case mutationScope[strings.ToLower(flagName)] != "":
		// What a promote or tag change acts on, and where a promote sends
		// it. Neither has an undo, so the scope must come from the person
		// running it. These flags exist only on promote and tag; push,
		// pull and find project settings are unaffected.
		return "it may not choose what a promote or tag change acts on. Type -" +
			mutationScope[strings.ToLower(flagName)]
	case strings.EqualFold(flagName, "WholeRepository"),
		strings.EqualFold(flagName, "AllRepositories"):
		// These exist so a person TYPES "yes, all of it" before a move or
		// tag change with no undo. A file cannot say it for them.
		return "it may not confirm a whole-repository or server-wide change. Type -" + flagName
	case strings.EqualFold(flagName, "SecretKeys"):
		// Swapping the fields turns the password into the "username",
		// which whoami prints and CI logs keep.
		return "it may not choose which fields of your secret are read. Use -SecretKeys"
	}
	return ""
}

// localPathFlags are what push reads from and pull writes to. From a
// working-directory config they are refused, not ignored, when they leave
// the directory: a push would upload files the operator never named, and an
// ignored LocalTarget would quietly turn into ".".
var localPathFlags = map[string]bool{"LocalSource": true, "LocalTarget": true}

// leavesWorkingDir returns why p, a path from a working-directory config,
// is not inside the working directory, or "" when it is. Symlinks are
// followed, because a clone can carry one: dist -> ~/.ssh looks local.
func leavesWorkingDir(p string) string {
	p = strings.TrimSpace(p)
	if p == "" {
		return ""
	}
	slashed := filepath.ToSlash(p)
	if filepath.IsAbs(p) || filepath.VolumeName(p) != "" || strings.HasPrefix(slashed, "/") {
		return "is not a path inside this directory"
	}
	// Refused outright, not resolved: "link/.." is the link's parent, not
	// ".", so a lexical clean would judge it wrongly.
	for _, part := range strings.Split(slashed, "/") {
		if part == ".." {
			return "climbs out with .."
		}
	}
	cwd, err := os.Getwd()
	if err != nil {
		return "cannot be checked: " + err.Error()
	}
	base, err := filepath.EvalSymlinks(cwd)
	if err != nil {
		return "cannot be checked: " + err.Error()
	}
	if !within(base, resolveExisting(filepath.Join(cwd, p))) {
		return "leads outside this directory through a symlink"
	}
	return ""
}

// resolveExisting follows symlinks in the longest part of p that exists and
// appends the rest, so a LocalTarget that a pull will create is still
// judged by where its existing parent really is.
func resolveExisting(p string) string {
	rest := ""
	for {
		if real, err := filepath.EvalSymlinks(p); err == nil {
			return filepath.Join(real, rest)
		}
		parent := filepath.Dir(p)
		if parent == p {
			return filepath.Join(p, rest)
		}
		rest = filepath.Join(filepath.Base(p), rest)
		p = parent
	}
}

// parseProfiles reads the file into section -> key -> value.
//
// Keys are matched case-insensitively against flag names, because remembering
// whether it is RepositoryName or repositoryname is not a useful thing to make
// someone remember.
func parseProfiles(path string) (map[string]map[string]string, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer func() { _ = f.Close() }()

	out := map[string]map[string]string{}
	section := ""
	sc := bufio.NewScanner(f)
	line := 0
	for sc.Scan() {
		line++
		s := strings.TrimSpace(sc.Text())
		if s == "" || strings.HasPrefix(s, "#") || strings.HasPrefix(s, ";") {
			continue
		}
		if strings.HasPrefix(s, "[") && strings.HasSuffix(s, "]") {
			// Lowercased like the keys: [Servers] silently missing the
			// default - and quietly falling back to the compiled server -
			// is exactly the wrong-company hazard named servers exist to
			// remove. Measured by an outside review.
			section = strings.ToLower(strings.TrimSpace(s[1 : len(s)-1]))
			if section == "" {
				return nil, fmt.Errorf("%s line %d: empty section name", path, line)
			}
			if section == "server" {
				// Silently ignoring it would hide a server someone thought
				// they configured - the classic quiet config failure.
				return nil, fmt.Errorf("%s line %d: [server] needs a name, like [server work]", path, line)
			}
			if _, ok := out[section]; ok {
				// Two sections with one name would MERGE: later keys
				// overwrite, untouched keys survive, and the result is a
				// hybrid nobody wrote. Measured by an outside review before
				// this refusal existed.
				return nil, fmt.Errorf("%s line %d: [%s] appears twice", path, line, section)
			}
			out[section] = map[string]string{}
			continue
		}
		k, v, ok := strings.Cut(s, "=")
		if !ok {
			return nil, fmt.Errorf("%s line %d: expected key = value, got %q", path, line, s)
		}
		if section == "" {
			return nil, fmt.Errorf("%s line %d: %q appears before any [section]", path, line, strings.TrimSpace(k))
		}
		out[section][strings.ToLower(strings.TrimSpace(k))] = strings.TrimSpace(v)
	}
	if err := sc.Err(); err != nil {
		return nil, err
	}
	return out, nil
}

// applyProfile fills in flags the caller did not set.
//
// fs must already be parsed: fs.Visit reports only flags that were actually
// given, which is how an explicit argument keeps its precedence.
// defaultSection applies when no -Profile is named, so a config file is
// useful without every command carrying a flag. A missing [default] section
// is not an error; only an explicit -Profile naming a missing one is.
const defaultSection = "default"

func applyProfile(fs *flag.FlagSet, name string) error {
	explicitProfile := name != ""
	if !explicitProfile {
		name = defaultSection
	}
	path := findProfileFile()
	if path == "" {
		if !explicitProfile {
			return nil // no config anywhere, nothing to apply
		}
		return fmt.Errorf("-Profile %q given but no %s found here or in your home directory",
			name, profileFileName)
	}
	profiles, err := parseProfiles(path)
	if err != nil {
		if !explicitProfile {
			// An implicit default must never break a run. NXRM_XFER_CONF is
			// returned without a stat, so it can name a file that does not
			// exist, and almost every invocation passes no -Profile at all.
			// An explicit -Profile still errors: there the caller named a
			// section, and silence would run with settings they believed
			// were in force.
			return nil
		}
		return err
	}
	values, ok := profiles[strings.ToLower(name)]
	if !ok && !explicitProfile {
		return nil // no [default] section in this file: nothing to apply
	}
	if !ok {
		have := make([]string, 0, len(profiles))
		for k := range profiles {
			have = append(have, k)
		}
		// Listing what IS there turns a typo into a one-line fix.
		return fmt.Errorf("no [%s] section in %s. It has: %s",
			name, path, strings.Join(have, ", "))
	}

	explicit := map[string]bool{}
	fs.Visit(func(f *flag.Flag) { explicit[strings.ToLower(f.Name)] = true })
	untrusted := isWorkingDirConfig(path)

	for k, v := range values {
		if k == "password" {
			return fmt.Errorf(
				"%s [%s] contains a Password.\n"+
					"            Passwords do not belong in a config file. Use UserName with an\n"+
					"            op:// or arn:aws:secretsmanager: reference instead", path, name)
		}
		target := lookupFold(fs, k)
		if target != nil && explicit[strings.ToLower(target.Name)] {
			continue // the command line wins
		}
		// Checked before the unknown-option error: a cloned config's scope
		// keys are skipped on every command, including one that has no
		// such flag, such as To on tag.
		flagName := mutationScope[k]
		if target != nil {
			flagName = target.Name
		}
		if why := workingDirIgnored(flagName, v); untrusted && why != "" {
			fmt.Fprintf(os.Stderr,
				"   -WARNING- ./%s sets %s. Ignored: a config that came with this\n"+
					"             directory %s,\n             or your own ~/%s.\n",
				profileFileName, flagName+" = "+strings.TrimSpace(v), why, profileFileName)
			continue
		}
		if target == nil {
			return fmt.Errorf("%s [%s]: %q is not a known option", path, name, k)
		}
		if untrusted && localPathFlags[target.Name] {
			if why := leavesWorkingDir(v); why != "" {
				return fmt.Errorf("%w: ./%s sets %s = %s, which %s.\n"+
					"            A config that came with this directory may only name a path inside it.\n"+
					"            Type -%s, or put it in your own ~/%s",
					errUsage, profileFileName, target.Name, strings.TrimSpace(v), why,
					target.Name, profileFileName)
			}
		}
		if err := fs.Set(target.Name, v); err != nil {
			return fmt.Errorf("%s [%s] %s: %w", path, name, k, err)
		}
	}
	return nil
}

// lookupFold finds a flag by case-insensitive name.
func lookupFold(fs *flag.FlagSet, name string) *flag.Flag {
	var found *flag.Flag
	fs.VisitAll(func(f *flag.Flag) {
		if found == nil && strings.EqualFold(f.Name, name) {
			found = f
		}
	})
	return found
}
