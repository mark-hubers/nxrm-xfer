package main

// Named servers: the config file knows the Nexus servers, so a person types
// `-Server work` instead of a URL with a context path they have to remember.
//
//	[server work]
//	Url      = https://nexus.example.com/nexus
//	Proxy    = socks5h://127.0.0.1:9080
//	UserName = op://vault/item/account
//
//	[servers]
//	Default = work
//
// The entries live in the SAME .nxrm-xfer.conf as profiles - one file to
// find, one syntax to know. `nxrm-xfer server add` writes them after probing
// the URL live, so the saved Url always carries the right context path.
//
// HOW THE BASE URL IS CHOSEN, first match wins:
//
//	1. -RepoServerUrl on the command line   (a raw URL always works)
//	2. -Server NAME                          (typed, or a profile's Server)
//	3. a profile's RepoServerUrl
//	4. NXRM_XFER_SERVER                      (a name, or a raw URL)
//	5. [servers] Default in the config
//	6. the compiled-in default               (empty in a public build)
//
// A server entry may also carry Proxy and UserName. The Proxy slots BELOW
// NXRM_XFER_PROXY in the proxy chain (see internal/nexus/proxy.go for why).
// The UserName is a reference or account name, used only when no flag,
// profile or environment variable named an account. A Password key is
// refused here exactly as it is in profiles.

import (
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
)

// serverEntry is one [server NAME] section.
type serverEntry struct {
	Name     string
	URL      string
	Proxy    string
	UserName string
}

// serverPrefix is how a server section is spelled: "[server work]".
const serverPrefix = "server "

// loadServers reads every server entry and the default name from the config.
// A missing config file is not an error - there are just no servers.
func loadServers() (servers map[string]serverEntry, defaultName, path string, err error) {
	servers = map[string]serverEntry{}
	path = findProfileFile()
	if path == "" {
		return servers, "", "", nil
	}
	sections, err := parseProfiles(path)
	if err != nil {
		return nil, "", path, err
	}
	for section, values := range sections {
		if !strings.HasPrefix(section, serverPrefix) {
			if section == "servers" {
				// Folded like everything else section-shaped: Default = Work
				// must find [server work].
				defaultName = strings.ToLower(values["default"])
			}
			continue
		}
		name := strings.TrimSpace(strings.TrimPrefix(section, serverPrefix))
		if name == "" {
			return nil, "", path, fmt.Errorf("%s: a [server] section needs a name, like [server work]", path)
		}
		e := serverEntry{Name: name}
		for k, v := range values {
			switch k {
			case "url":
				e.URL = v
			case "proxy":
				e.Proxy = v
			case "username":
				e.UserName = v
			case "password":
				return nil, "", path, fmt.Errorf(
					"%s [server %s] contains a Password.\n"+
						"            Passwords do not belong in a config file. Use UserName with an\n"+
						"            op:// or arn:aws:secretsmanager: reference instead", path, name)
			default:
				return nil, "", path, fmt.Errorf("%s [server %s]: %q is not a server setting (Url, Proxy, UserName)", path, name, k)
			}
		}
		if e.URL == "" {
			return nil, "", path, fmt.Errorf("%s [server %s] has no Url", path, name)
		}
		servers[name] = e
	}
	if defaultName != "" {
		if _, ok := servers[defaultName]; !ok {
			return nil, "", path, fmt.Errorf("%s: Default names server %q, which has no [server %s] section",
				path, defaultName, defaultName)
		}
	}
	return servers, defaultName, path, nil
}

// serverNames lists what exists, sorted, for error messages - a typo becomes
// a one-line fix instead of a hunt.
func serverNames(servers map[string]serverEntry) string {
	if len(servers) == 0 {
		return "(none - add one with: nxrm-xfer server add NAME URL)"
	}
	names := make([]string, 0, len(servers))
	for n := range servers {
		names = append(names, n)
	}
	sort.Strings(names)
	return strings.Join(names, ", ")
}

// resolveServer settles which server this run talks to. typed is the set of
// flags actually on the command line, captured BEFORE the profile filled
// anything in - a profile-fed RepoServerUrl must yield to a typed -Server
// (the command line wins), while two TYPED spellings are refused.
func resolveServer(typed map[string]bool, profileSetURL bool, c *commonFlags) error {
	// A raw URL on the command line wins outright, and combining it with a
	// typed named server is refused rather than one silently outvoting the
	// other - the same rule LOCAL vs -LocalTarget follows.
	if typed["reposerverurl"] {
		if typed["server"] {
			return fmt.Errorf("%w: -RepoServerUrl and -Server both name a server. Use one", errUsage)
		}
		return nil
	}
	if c.serverName == "" && profileSetURL {
		// A profile filled RepoServerUrl in and nothing names a server:
		// the profile's value stands.
		return nil
	}

	name := c.serverName
	fromEnv := false
	if name == "" {
		if v := os.Getenv("NXRM_XFER_SERVER"); v != "" {
			if strings.Contains(v, "://") {
				c.server = v // a raw URL in the environment: use it as-is
				return nil
			}
			name, fromEnv = v, true
		}
	}

	servers, defaultName, path, err := loadServers()
	if err != nil {
		return err
	}
	if name == "" {
		name = defaultName
	}
	if name == "" {
		return nil // no name anywhere: the compiled-in default stands
	}

	e, ok := servers[strings.ToLower(name)]
	if !ok {
		where := "-Server"
		if fromEnv {
			where = "NXRM_XFER_SERVER"
		}
		return fmt.Errorf("%w: %s names %q, but %s has no such server. It has: %s",
			errUsage, where, name, orNoConfig(path), serverNames(servers))
	}
	// A working-directory config arrives with a git clone. It may pick the
	// server for an anonymous read, said on stderr so -Quiet and -Json still
	// show it, but credentials() refuses to send a credential there and its
	// UserName is never used.
	fromWorkingDir := isWorkingDirConfig(path)
	c.server = e.URL
	c.serverProxy = e.Proxy
	if fromWorkingDir {
		c.configChoseServer = "server " + name + " -> " + e.URL
		fmt.Fprintf(os.Stderr,
			"   -WARNING- the server was chosen by ./%s in this directory:\n"+
				"                %s -> %s\n"+
				"             If you did not write that file, stop and read it.\n",
			profileFileName, name, e.URL)
		return nil
	}
	// The entry's UserName fills in only when nothing else named an account.
	// It counts as PROVIDED: a reference that fails is exit 3, never a silent
	// anonymous downgrade.
	if envUser, _ := envCredential(); e.UserName != "" && c.userName == "" &&
		envUser == "" && !c.anonymous {
		c.userName = e.UserName
	}
	return nil
}

// orNoConfig names the config file in errors, or says there is none.
func orNoConfig(path string) string {
	if path == "" {
		return "no " + profileFileName + " exists yet"
	}
	return path
}

// configFileForWriting returns where server changes should be written: the
// config that was found, or a fresh one in the home directory.
func configFileForWriting() (string, error) {
	if p := findProfileFile(); p != "" {
		return p, nil
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return "", fmt.Errorf("no config found and no home directory to create one in: %w", err)
	}
	return filepath.Join(home, profileFileName), nil
}

// rewriteServerSection replaces or appends one [server NAME] block, leaving
// every other line of the file byte-for-byte alone - comments included. A
// config file people edit by hand must never be reformatted by a tool.
func rewriteServerSection(path, name string, entry *serverEntry) error {
	lines := readConfigLines(path)
	lines = removeSection(lines, serverPrefix+name)
	if entry != nil {
		block := []string{"", "[server " + name + "]", "Url = " + entry.URL}
		if entry.Proxy != "" {
			block = append(block, "Proxy = "+entry.Proxy)
		}
		if entry.UserName != "" {
			block = append(block, "UserName = "+entry.UserName)
		}
		lines = append(lines, block...)
	}
	return writeConfigLines(path, lines)
}

// rewriteDefault sets or clears the [servers] Default key the same way.
func rewriteDefault(path, name string) error {
	lines := readConfigLines(path)
	lines = removeSection(lines, "servers")
	if name != "" {
		lines = append(lines, "", "[servers]", "Default = "+name)
	}
	return writeConfigLines(path, lines)
}

func readConfigLines(path string) []string {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil
	}
	return strings.Split(strings.TrimRight(string(data), "\n"), "\n")
}

// removeSection drops a [section] header and its lines, up to the next
// section or the end. Case-insensitive on the section name, like the parser.
func removeSection(lines []string, section string) []string {
	out := make([]string, 0, len(lines))
	skipping := false
	for _, l := range lines {
		t := strings.TrimSpace(l)
		if strings.HasPrefix(t, "[") && strings.HasSuffix(t, "]") {
			skipping = strings.EqualFold(strings.TrimSpace(t[1:len(t)-1]), section)
		}
		if !skipping {
			out = append(out, l)
		}
	}
	// Trim trailing blank lines so repeated rewrites do not grow the file.
	for len(out) > 0 && strings.TrimSpace(out[len(out)-1]) == "" {
		out = out[:len(out)-1]
	}
	return out
}

func writeConfigLines(path string, lines []string) error {
	content := strings.Join(lines, "\n")
	if content != "" {
		content += "\n"
	}
	// A temp file beside the target, renamed into place - the same shape
	// -SelfUpdate uses on the binary itself. A crash or a racing second
	// `server add` can lose ONE of two writes, but can never leave a
	// half-written config. 0600: the file holds no secrets by rule, but it
	// does name servers, accounts and secret references.
	tmp, err := os.CreateTemp(filepath.Dir(path), ".nxrm-conf-*")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	defer func() { _ = os.Remove(tmpName) }() // a no-op once the rename has moved it
	if _, err := tmp.Write([]byte(content)); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := os.Chmod(tmpName, 0o600); err != nil {
		return err
	}
	return os.Rename(tmpName, path)
}
