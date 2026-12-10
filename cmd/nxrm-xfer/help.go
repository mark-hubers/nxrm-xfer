package main

// The two long-form help surfaces, beside each other because they answer the
// same question for two different readers.
//
// -HowItWorks is for a person holding only the binary: the checksum story and
// why the tool behaves the way it does, in one screen.
//
// -AiHelp is Mark's idea: a complete briefing an AI agent can read once and
// then drive the tool correctly inside a build - every command, the exit-code
// contract, the credential forms, how to read the output, and how to debug a
// failure. -h stays short for humans; this is deliberately long for machines,
// which do not mind.
//
// Both are TEXT baked into the binary, so they travel with it and cannot drift
// from the version in hand the way an external document can.

import (
	"fmt"
	"os"
	"path/filepath"
	"runtime"
)

// invokedName is what this copy of the binary is actually called - the last
// element of the running executable's path. The downloaded file is named
// nxrm-xfer-<os>-<arch> and people rename it, so any output that says "run
// THIS" must use the name that exists on their machine, not the canonical
// one. Self-update already works this way: it replaces os.Executable()
// whatever the file is called.
func invokedName() string {
	if exe, err := os.Executable(); err == nil {
		if b := filepath.Base(exe); b != "" && b != "." && b != string(os.PathSeparator) {
			return b
		}
	}
	if len(os.Args) > 0 && os.Args[0] != "" {
		return filepath.Base(os.Args[0])
	}
	return "nxrm-xfer"
}

// printHowItWorks explains the checksum idea to someone with only the binary.
func printHowItWorks() {
	fmt.Fprint(os.Stdout, `
   How nxrm-xfer works

   It hashes both ends and moves only what changed.

   Before any transfer, the file's checksum on this machine is compared with
   the one Nexus already holds for the same path - the strongest algorithm
   both sides share: sha256 first, then sha1 (what a maven2 content ETag
   carries), then md5. When they match, nothing moves:
   the row says False and the summary counts the bytes NOT moved, because that
   number is the whole point.

   Two reasons, and the second is the one people miss:

      1. Bandwidth. The link is usually a VPN and the artifacts are large.
      2. Nexus records when a file was last PUSHED, not when it last changed.
         A blind re-push of identical bytes destroys the only record anyone
         has of what actually moved. The skip is what keeps the Nexus
         timestamps meaning something.

   After an upload, the checksum is read BACK from the server and compared -
   Nexus computes it server-side on ingest, so this catches a truncated body
   or a proxy that rewrote the payload. A checksum that comes back
   DIFFERENT is exit 4. When the server cannot confirm yet - no checksum
   offered, not searchable yet, or still showing the previous version - the
   upload counts as done, exit 0, and its reason starts "uploaded, but".
   Downloads land as a .part file, renamed only once the checksum matches.
   With no checksum offered, the reported size is checked instead; with
   neither, the file is kept and reported as unverified.

   -DisableChecksum turns the comparison off (-DisableMd5Check is an alias):
   everything transfers. On push only the asset's EXISTENCE
   is read back. On pull the downloaded file is STILL checked against the
   server's checksum, because that check is about whether the transfer
   worked, not whether it was needed.

   The table shows both checksums, both timestamps in the same timezone, and
   BOTH FULL PATHS - where a file really came from and where it really went -
   with the reason for every decision under each row.

   For the whole story: README.md and docs/nxrm-xfer.md in the source.
`)
}

// printAiHelp is the complete briefing for an AI agent driving this tool.
func printAiHelp() {
	fmt.Fprint(os.Stdout, `
   nxrm-xfer - AI/agent briefing

   Read this once and you can drive the tool safely.

   nxrm-xfer moves files to and from a Sonatype Nexus repository. It is
   one binary with nothing to install (op:// references need the op CLI).
   Before any transfer it compares checksums on both ends - sha256, then
   sha1, then md5, the strongest both sides have - and skips files that
   already match. After an upload it reads the server's checksum back. An
   upload the server cannot confirm yet still counts as transferred, exit
   0, and its reason starts "uploaded, but".

   ## Things agents commonly get wrong - read these first

      - Exit 0 can mean EVERY file was skipped because the checksums all
        matched. That is the tool succeeding, not failing.
      - find exit 6 is not an error. It is an authoritative "not found".
      - push and pull -Dryrun still contact Nexus, authenticate, resolve
        the repository and compare checksums. It is a real preflight.
        promote and tag -Dryrun preview what would match.
      - promote and tag filters that match NOTHING exit 0 having done
        nothing. Read the previewed count, never the exit code alone.
      - -Pattern and -Exclude match FILENAMES only, never the directory
        part of a path.
      - pull REPLACES a local file whose checksum differs. That is the
        point, not an accident.
      - Parse -Json or branch on exit codes. The human table's spacing and
        wording are NOT a stable format.
      - For a raw component, promote's -Name is the FULL stored path with
        its leading slash, not the filename. group /ci-promote/123 holds
        name /ci-promote/123/moveme.txt. -Group matches exactly, never as
        a prefix.
      - NEXUS IS CASE-SENSITIVE: repository names, paths and file names
        must match the server's spelling. Hello.txt and hello.txt are two
        files, and a wrong-case repository name reads as "does not exist".
        The tool's OWN names are the opposite: -Server work, -Profile
        testing and config section headers match any case.

   ## Agent-safe operating order

      Reads (no server risk; anonymous works on the default server):
         1. whoami
         2. find REPO/PATH  (or find REPO PATH [-Recurse])
         3. pull REPO/PATH [LOCAL] [-Recurse] -Dryrun
         4. pull without -Dryrun writes, and REPLACES, local files

      Writes (push):
         1. whoami -UserName <account> -RepositoryName R
         2. find REPO/PATH        is it already there?
         3. push ... -Dryrun      read what WOULD move
         4. drop -Dryrun only when a human or the pipeline's policy has
            approved the write

      promote / tag apply / tag unapply / tag delete (SERVER MUTATIONS):
         always -Dryrun first, read the previewed COUNT and the listed
         matches, and go ahead only when the count is exactly what you
         expect. Moving a component back needs rights the promote accounts
         do not hold. There is no undo.

   ## Commands

      push     SERVER WRITE. Upload a file or a tree.
               push LOCAL REPO/PATH       the short way: what to send, then where
               REPO/PATH is one word. Up to the first slash is the
               repository. The rest is the folder inside it.
               A folder sends what is IN it; its own name is not added.
               No PATH (push LOCAL REPO) is the top of the repository.
               LOCAL must exist on this machine and REPO/PATH must
               not. Anything else is exit 2 and nothing is uploaded.
               That stops most swapped words, not all: when both words
               could be local paths, use the flags below.
               push -RepositoryName R [-RepositoryPath P] -LocalSource DIR-or-FILE
                    [-Recurse] [-Exclude PAT]... [-UploaderTag TAG]
               maven2 repositories REFUSE -RepositoryPath: coordinates come
               from the directory layout (com/example/name/version/file.jar).

      pull     Download a file or a tree.
               pull R/P [LOCAL]   or   pull R P [LOCAL]
               R/P is unambiguous: a repository name never contains a slash.
               LOCAL: an existing directory means "into it"; anything else
               is the exact output file name (curl -o). With -Recurse it is
               the target directory and the server layout below P is kept.
               Flag spelling:
               pull -RepositoryName R -RepositoryPathOrFile P
                    [-LocalTarget DIR] [-Recurse] [-Exclude PAT]...
               -LocalTarget defaults to the current directory.

      find     Is it there? Exit 0 = yes, 6 = no, anything else = could not
               tell. Short forms: find R/P  or  find R P. Flag spelling:
               find -RepositoryName R -Path P [-Recurse] [-Pattern G]
               -Pattern matches FILENAMES (foo*, *.rpm) and implies -Recurse.
               -Path is always required.

      whoami   Prove the credential without moving anything. Run it FIRST
               when anything auth-shaped fails. Exit 0 = works, 3 = the
               credential (or anonymous access) was refused, 1 = the server
               could not be reached or did not answer as a Nexus: check the
               URL, not the credential. A 403 on whoami's repository list
               counts as authenticated, exit 0: the login worked and only the
               permission did not. With -RepositoryName it also looks that
               repository up: a 404 there is exit 1, a 401/403 is exit 3.

      promote  SERVER MUTATION, no undo. Move components between
               repositories on the server (Nexus Pro).
               promote -Repository SRC -To DEST plus at least one filter of
               -Group -Name -Version -Tag -Format, or -Filter key=value for
               a format-specific key (-Filter may not set a key that has its
               own flag; exit 2). An empty match is re-asked for up to
               -IndexWait (default 60s, 0 = no wait), since the search index
               can lag a fresh upload.
               A filter that matches zero components moves nothing and
               exits 0. Read the previewed COUNT to know what matched.
               -Verify checks afterwards: every matched component gone from
               SRC and, by coordinates, present in DEST, polled for
               -IndexWait. A component whose coordinates were ALREADY in DEST
               cannot be confirmed, so it fails -Verify. Exit 4 names which
               check failed and how many. Off by default.
               TWO SCOPE GUARDS, both exit 2, each with its own override:
               -Repository ALONE is refused, because it is on every
               promotion and so never narrows one. Say -WholeRepository to
               mean all of that repository.
               NO -Repository AT ALL is refused too, because the query would
               match across EVERY repository. Say -AllRepositories to mean
               exactly that. Neither override authorises the other.
               -Dryrun is not blocked by either guard and LISTS what
               matches, which is how to look before choosing a filter.

      tag      list and get are reads. create, delete, apply and unapply
               are SERVER MUTATIONS.
               tag list | get NAME | create NAME [-Attribute k=v] |
               delete NAME | apply NAME <filters> | unapply NAME <filters>
               The tag name is positional. -Tag in a filter means "select
               things that already carry this tag". apply and unapply use
               promote's filters and the same two scope guards, and always
               wait up to 60s for the search index (there is no -IndexWait
               on tag). get or delete of a tag that does not exist says so
               and exits 0; create of one that exists is exit 1.

      server   Manage named servers in .nxrm-xfer.conf.
               server add NAME URL [-Proxy P] [-UserName REF] [-Default] [-Force]
               server list | server default NAME | server remove NAME
               add PROBES the address and saves the URL that answered,
               context path included, so paste anything. An address that
               does not answer, or answers with a server fault, is refused;
               -Force saves it anyway, with a warning.

      -CheckUpdate  Is a newer release published? Reports, changes nothing.
               "An update exists" and "already current" BOTH exit 0, so a
               pipeline can run it as a courtesy check. A run that could not
               get an answer keeps its normal error code: a broken update
               source must not read as "up to date".

      -SelfUpdate   LOCAL WRITE: replaces this binary. Never automatic: a
               tool that changes version between two runs of one pipeline
               cannot say what produced an artifact.
               `+updateSourceNote()+`
               Name a source with -RepositoryName /
               -RepositoryPath, or NXRM_XFER_UPDATE_REPO /
               NXRM_XFER_UPDATE_PREFIX. -Dryrun checks and reports without
               replacing anything.
               The download is checked against SHA256SUMS in memory, written
               to a temp file and renamed into place, so a failure at any
               step leaves the working binary in place. If even putting it
               back fails, the error says where the old binary is. On Windows the old file
               is left as <name>.old and removed at the next start.
               THE CHECKSUM PROVES DELIVERY, NOT AUTHENTICITY. SHA256SUMS sits
               beside the binary, so anyone who can write one can write the
               other. It catches a truncated or rewritten download, nothing
               more.
               THE LOCAL FILE NAME IS YOURS. Rename nxrm-xfer-<os>-<arch> to
               anything. -SelfUpdate picks the server file by platform and
               replaces the file you ran, keeping your name, and every
               printed example uses that name too.

      promote and the tag mutations are the only commands that REARRANGE
      the server rather than copy bytes. A bad push can be pushed again. A
      bad promote has moved somebody's artifact, and running it again does
      not undo it.

   Each command takes -h for its own flags (server -h covers the server
   verbs). Flags are written -RepositoryName
   here, with the value after a space. Case and dashes do not matter:
   -repositoryname and --repository-name are the same flag.

   ## Exit codes - the contract to branch on

      0  success, INCLUDING "everything was already there" (the skip working)
      1  something unexpected - server fault, network, a bug
      2  bad arguments. Also: a push source that yields ZERO files (empty
         dir, everything excluded, everything refused), a pull whose -Exclude
         removes every file, an unknown
         subcommand, a promote/tag scope guard refusing an unscoped filter,
         and a working-directory config that chose the server while a
         credential is set
      3  credential problem: none found, or the server rejected it (401, 403,
         and Nexus's 400 "Not authorized for requested path"). whoami's own
         check is the one exception: there a 403 means the login worked
      4  bytes moved but failed the check afterwards: checksum different,
         or size wrong when the server offers no checksum
      5  some files transferred, some failed
      6  find only: asked and answered, it is not there

      Branch on 3 -> fix the credential. 1 -> fix the server or the URL.
      Never treat nonzero as one condition. The codes are the answer.

   ## If a command fails - what to do NEXT, not just what it meant

      exit 2   Fix the command line. DO NOT retry as-is: the same argv gives
               the same refusal forever.
      exit 3   Fix the credential. Run whoami to see which layer said no. DO
               NOT retry the transfer blindly.
      exit 4   push/pull: the bytes moved and failed the check - checksum
               different, or size wrong when the server offers no checksum.
               Corruption, truncation, or a proxy rewriting bodies. Do not
               loop retries; find what touched the bytes.
               promote -Verify: a component was still in the source, missing
               from the destination, or already there before the move. Read
               which check failed before doing anything else.
      exit 5   Partial. Read the per-file rows (or -Json files[]) first. Some
               files are DONE, and a blind rerun asks again what was answered.
      exit 6   find answered "not there". Publishing because of a 6 is
               correct. Retrying the find is not. One caveat: a search
               index that has caught up only partly can make a -Recurse find
               miss files (see "How lookups work").
      exit 1   The only code where a retry may help, and the tool already
               retried transient failures before giving you this.

   ## Credentials

      -UserName (or env NXRM_XFER_USER) takes three forms. The binary
      resolves the arn: form itself; op:// needs the op CLI:
         plain account            password from NXRM_XFER_PASSWORD or -Password
         op://vault/item/field    1Password, through the op CLI`+opAccountNote()+`.
                                  NXRM_XFER_OP_ACCOUNT names another account.
                                  The field's name is the account
         arn:aws:secretsmanager:  AWS. Credential chain: env keys -> OIDC
                                  web identity -> container role
                                  (ECS/CodeBuild) -> EC2 IMDSv2
      The AWS secret is JSON holding the account and password - id/pw,
      username/password and user/pass are tried; name others with
      -SecretKeys idfield,pwfield - or a plain string used as the password,
      with the account taken from the last part of the secret name. IAM needs
      secretsmanager:GetSecretValue. In GitHub Actions, run
      aws-actions/configure-aws-credentials first and the ARN form needs
      nothing else.

      THE ENVIRONMENT is read as a PAIR, first match wins:
         NXRM_XFER_USER / NXRM_XFER_PASSWORD   if EITHER is set, both come
                                               from here and NEXUS_* is not
                                               read at all
         NEXUS_USER / NEXUS_PASSWORD           used when neither is set
      The pairs never mix: NXRM_XFER_USER with only NEXUS_PASSWORD set fails
      with exit 3 "no password given", so a NEXUS_PASSWORD exported for some
      other tool is never sent.

      THE ACCOUNT, first match wins: -UserName, a UserName in your config
      profile, the environment pair, then a [server NAME] entry's UserName.
      The password for a plain account comes from the environment pair when
      -Password is not given. A password given alongside a reference is
      refused.

      READS (pull, find, whoami) with NO credential anywhere go ahead
      anonymously, like curl, with a note on stderr (not under -Quiet). A
      credential that was
      PROVIDED but does not resolve fails with exit 3. It never drops to
      anonymous. WRITES always need one. -Anonymous forces anonymous even
      when NXRM_XFER_USER or NEXUS_USER is set.

      -Password works and warns on stderr every time: a command line is
      readable in ps, shell history and CI logs. Prefer NXRM_XFER_PASSWORD
      or a reference, which keep the secret off the command line.

   ## Choosing the server

      First match wins:
         -RepoServerUrl URL         a raw URL
         -Server NAME               a named entry, typed or from a profile
         RepoServerUrl in a profile
         NXRM_XFER_SERVER           a name, or a raw URL
         [servers] Default          the config's choice
         the built-in default       a public build may have none
      Giving BOTH -RepoServerUrl and -Server is refused, exit 2. A trailing
      slash, a URL pasted from the browser or the API docs, and a wrong
      /nexus context path are all corrected at run time. See "The context
      path" below.

   ## The config file: .nxrm-xfer.conf

      Found at NXRM_XFER_CONF, else the current directory, else the home
      directory. Keys are FLAG NAMES without the dash. A [default] section
      applies when no -Profile is given; -Profile NAME picks [NAME]. A flag
      on the command line always wins. A Password key is refused, and so is
      a misspelled key. With no config anywhere, a starter file with every
      setting commented out is written to the home directory on the first
      run - never in CI, never in the working directory, never over an
      existing file.

      A CONFIG IN THE WORKING DIRECTORY arrives with a git clone, so it may
      not decide where a credential goes:
         - Its UserName, SecretKeys, ShowCredentialPrefix, Host=auto,
           WholeRepository and AllRepositories are ignored with a -WARNING-,
           and so are the promote and tag scope keys: Repository, Group,
           Name, Version, Tag, Format, Filter and To.
         - Its LocalSource and LocalTarget must stay inside the directory.
           An absolute path, a .., or a symlink leading out is exit 2 before
           anything is read or sent.
         - If it chose the server or the proxy (RepoServerUrl, Server,
           Proxy, [servers] Default, or a [server NAME] entry) and a
           credential is set, the run is refused with exit 2 before anything
           is sent. Reads with no credential still use its server.
      A typed -RepoServerUrl (and -Proxy, if the file set a proxy), or
      NXRM_XFER_CONF naming any other config file, takes the choice back. Pointing NXRM_XFER_CONF at the
      working-directory file by any spelling does not.

      SYMLINKS IN A FOLDER are checked however the folder was named: push
      refuses a folder holding a link that resolves outside it, exit 2,
      nothing uploaded - push that file by name instead. Pull never writes
      through a link that leads outside the target, and never through a
      .part link.

   ## Proxies

      HTTPS_PROXY / HTTP_PROXY / NO_PROXY are honoured. -Proxy, or
      NXRM_XFER_PROXY, sets a proxy for THIS TOOL ONLY - what a laptop that
      sometimes needs a tunnel wants, since exporting HTTPS_PROXY sends curl,
      git and every package manager down it too.
      Precedence: -Proxy, then NXRM_XFER_PROXY, then the Proxy on the named
      server's config entry, then the standard variables. The environment
      beats the config entry on purpose: a tunnel that just opened on another
      port must win without editing a file. NO_PROXY (or no_proxy) applies
      in every case, by host name, domain suffix and port, but not by CIDR
      range. localhost and loopback addresses are never proxied.
      A SOCKS proxy must be socks5h://, NOT socks5://. The h resolves names
      at the proxy. Without it an internal host name is looked up locally,
      fails, and looks like the server is down. The tool warns on socks5://.
      An unparseable proxy is exit 2, never ignored.

   ## Retries, timeouts and long transfers

      Transient failures (429, 5xx, network) are retried: 4 attempts by
      default, with waits of 5s/15s/30s less jitter, 25-50 seconds in all -
      budget CI timeouts for it. -Retry N sets the attempts; -Retry 1 turns
      retrying off. Retry-After is honoured in both forms RFC 7231 defines,
      seconds and HTTP-date, and is capped. Ctrl-C stops cleanly mid-wait.
      Not retried: other 4xx, local failures, and a host name that does not
      exist, which fails at once.

      A connect gives up after 10 seconds. One that gets NO ANSWER is tried
      at most twice whatever -Retry says, about 25 seconds in all: a network that
      cannot get there does not start working between retries. A refused
      connection keeps the full schedule, because a restarting server
      refuses. A SOCKS tunnel whose far end cannot connect counts as no
      answer. Each retry that never connected prints a -WARN- line naming
      the address - through a proxy, the proxy's - at most one every 10
      seconds, none under -Quiet. The final error says what to check.
      Known limit: a SOCKS proxy that accepts the connection and then stops
      answering can hang until Ctrl-C. An HTTP proxy is cut off after 1m.

      A transfer has NO time limit: a 4 GB artifact over a slow VPN may take
      as long as it takes. What is bounded is SILENCE. If no bytes move for
      -StallTimeout (default 2m) the transfer fails and says how far it got.
      Every -ProgressEvery (default 1m) a line goes to STDERR:

         pulling artifact.bin: 412 MB of 2.10 GB (19%), 14.0 MB/s, 1m0s elapsed

      Plain lines, never a spinner, so CI logs stay readable and a job that
      is killed for no output stays alive. -ProgressEvery 0 turns the line
      off; -StallTimeout 0 waits forever. -Quiet drops the line and KEEPS
      the stall detection.

      -Concurrency N transfers N files at once (default 1, max 32). The
      table keeps the original order. -Debug1 or -Debug2 forces one worker.

   ## Output

      Results go to stdout; errors, progress and notes go to stderr.

      THE TABLE: one row per file that got a verdict; a file that errored is
      named on stderr instead. The Upload?/Download? column is True or
      False (would it move), then both checksums, both timestamps in local
      time, and the size. Under each row: the FULL source and destination
      paths and the reason ("local copy has the same checksum", "would
      upload"). The summary counts moved and NOT-moved bytes. -Dryrun prints
      "Would upload: N (size)" or "Would download: N (size)" and "Nothing was
      changed." -Quiet drops the table and keeps the summary.

      -Json (push, pull, find, whoami) prints ONE JSON document on stdout
      and nothing else there. A failure before the command starts its work
      (bad arguments, no connection) is a plain error on stderr, not a
      document. promote and tag REFUSE -Json with exit 2 rather than print
      nothing.
         push/pull: {schemaVersion, command, repository, path, dryRun,
                     files[], summary}
         find:      {schemaVersion, command, repository, path, found,
                     files[]} on BOTH verdicts; files[].state is "found";
                     the exit code is still 0 found / 6 not
         whoami:    {schemaVersion, command, server, as, authenticated,
                     anonymous, serverFault, detail, ...} once the server
                     has answered. A failure before any answer is a plain
                     error.
      files[].state is exactly one of: transferred, skipped, would-transfer,
      refused, failed, errored - and found, for find.
      schemaVersion (currently 1) bumps ONLY when a stable field changes
      meaning or goes away. A NEW field is not a bump, so ignore fields you
      do not know.
      STABLE: schemaVersion, command, repository, path, found, dryRun,
      files[].state, files[].local, files[].remote, files[].size, summary,
      and whoami's authenticated/anonymous/serverFault.
      INFORMATIONAL, wording may change: reason, error, detail.
      The exit code is the verdict; the document is the detail:
         nxrm-xfer pull R P -Dryrun -Json | jq -r '.files[].state'

      In GitHub Actions the table is added to the job summary and failures
      become ::error:: annotations, automatically.

   ## Debugging, in order

      1. nxrm-xfer whoami                    is the credential the problem?
      2. nxrm-xfer find ... -Path P          does the path exist at all?
      3. re-run with -Debug1                 decisions and WHY, on stderr
      4. re-run with -Debug2                 full URLs and response bodies
      -Debug1 shows where the credential came from and a fingerprint of it,
      never the secret. -ShowCredentialPrefix (with -Debug1) shows the first
      characters, when two credentials must be told apart; it warns every
      time and shows nothing for a password under 8 characters.

   ## How lookups work: search, maven2 and the context path

      AN EMPTY SEARCH ANSWER IS CHECKED. find, the pull listing and the push
      skip-check ask Nexus's search API first. When that finds NOTHING they
      try routes that do not depend on the search index: a content HEAD for
      a single file, the browse pages for a folder, then the plain assets
      API, served from the repository's own records. A search that returns
      SOME of the files is trusted as it stands, so a partly caught-up index
      can still make -Recurse miss files. The fallback can recover an
      answer; it can never make one worse. If it cannot run, -Debug1 says
      why.

      maven2 NEVER USES SEARCH. Its group field is the maven groupId, not
      the path, and files pushed with plain curl carry no coordinates, so
      path lookups through search cannot work. On a repository Nexus reports
      as maven2, one HEAD on the content endpoint answers a single file
      authoritatively, and a listing crawls only the asked-for folder.
      Checksums come from the content ETag (sha1), so skip and verify still
      work. If the format lookup fails for any reason but no connection,
      the search route is used.

      THE CONTEXT PATH. A wrong or missing /nexus in the server URL is
      detected on the first 404 of a READ, corrected for the run, and
      printed with the setting to make it permanent. That includes promote
      and tag: both preview before they change anything, and the preview is
      a read. No warm-up command is needed. With concurrent workers the
      probe happens once and the others wait for its answer.

   ## Matching files

      -Exclude and find -Pattern match FILENAMES only, with Go
      filepath.Match globs (*, ?, [abc]), never the directory part. On
      Windows a backslash is a path separator, not an escape, so escape a
      glob character with a class - [*] rather than \* - and the pattern
      means the same everywhere.
      -DisableChecksum skips the compare and transfers everything. It
      defeats the point of the tool and loses the change-date signal. A pull
      still verifies the downloaded file, so it does NOT help when the server
      reports checksums wrongly: that pull fails with exit 4.
      -DisableMd5Check is an alias.
      Ctrl-C stops at the next safe point and exits 5 if some files already
      moved, 1 otherwise. Downloads land as .part and are renamed only after
      they verify, so no partial file ever has the real name.

   ## What the server sees

      Every request carries a User-Agent naming the tool, its version and
      where the run came from:
         nxrm-xfer/1.2.1 (linux/amd64; origin=build; agent=coral-nightly;
                          repo=JOB; run=4471; id=q8w2zm)
      GitHub Actions and Jenkins are detected; anything else that sets CI
      reports origin=build. Nexus logs it verbatim. Every value is a CLAIM
      the client makes - useful for working out what happened, NOT an audit
      record. id is six random characters per run, to group one run's
      requests in the log.
      NOTHING ABOUT THE MACHINE IS SENT UNLESS ASKED FOR: no host name and no
      login by default. -Agent LABEL adds agent=LABEL. -Host takes off (the
      default), auto (this machine's host name, up to the first dot) or a
      literal label. Both also
      read NXRM_XFER_AGENT / NXRM_XFER_HOST and the config file - except
      Host=auto from a working-directory config, which is ignored with a
      -WARNING-.
      whoami prints the server version from its Server header when the
      server gives one; a reverse proxy that replaces the header is reported
      as "fronted by". -Json carries serverVersion only when it is Nexus's
      own, and serverHeader raw.
      When the server's TLS certificate expires within -CertWarnDays
      (default 10; 0 turns it off; also NXRM_XFER_CERT_WARN_DAYS or
      CertWarnDays in the config) a -WARNING- naming the host and date goes
      to stderr, once per run. TLS uses the system trust store. There is no
      insecure-skip flag.

   ## Safe to run? The matrix

      Safe reads, no risk:      whoami, find, pull -Dryrun, tag list,
                                tag get, server list, -CheckUpdate,
                                -Examples, -ExitCodes, -HowItWorks, -AiHelp
      Local writes only:        pull (writes and REPLACES local files),
                                -SelfUpdate (replaces this binary),
                                server add/default/remove (the config file)
      SERVER WRITES:            push
      SERVER MUTATIONS, no undo: promote, tag create/delete/apply/unapply

      Agent rule: never run a server write or mutation without -Dryrun
      first, and do not drop -Dryrun unless a human or the pipeline's policy
      has ALREADY approved that write. Approval is not implied by the task,
      and asking after the move is too late.

   ## The contract

      This text is the operating contract for automation agents.

      An agent driving this tool SHOULD:
         - use -Dryrun before any write, and -Json for anything it parses
         - branch on the documented exit codes, each one differently
         - run whoami before debugging anything auth-shaped
         - read results from stdout and diagnostics from stderr
         - say which identity a run used (whoami names it; an anonymous
           read says so on stderr)

      An agent SHOULD NOT:
         - retry exit 2 or exit 3 as if they were network weather
         - run promote or a tag mutation without reading a preview count
         - parse the human table as a machine format
         - treat a skipped file as a failure
         - put a secret on the command line unless a human chose that;
           prefer op:// or arn: references, or NXRM_XFER_PASSWORD

   For people: -h, -Examples, -HowItWorks, and README.md, docs/HOWTO.md and
   docs/nxrm-xfer.md in the repository.
`)
}

// printExamples shows copy-pasteable commands against raw-hosted,
// the repository that exists specifically so this is safe to run.
//
// -AiHelp is exhaustive and machine-oriented; -HowItWorks explains the
// checksum idea. Neither answers "what do I actually type" - this is Mark's
// ask, distilled: real syntax that is proven to work, not invented shapes
// that merely look plausible.
//
// Every command is deliberately ONE LINE, which makes it shell-neutral: the
// same text pastes into bash, zsh, cmd.exe and PowerShell unchanged, so the
// only per-OS difference left is the binary's own name. runtime.GOOS picks
// that (and the shell label) for the machine the binary is RUNNING ON, not
// the one it was built for.
//
// The read examples carry -Anonymous and point at a PERMANENT fixture
// (examples/ in raw-hosted, pushed 2026-09-02) precisely so
// they run as typed with no editing - Mark copy-pasted the earlier
// placeholder version literally, and "does not work!" was the correct
// verdict on an example that cannot be run as printed. Only push still needs
// substitution, because a write needs a real account and a collision-safe
// path, and it says so in capitals.
func printExamples() {
	// The name in every example is the name THIS COPY was invoked under -
	// people rename the downloaded nxrm-xfer-<os>-<arch> to nxrm-xfer, or to
	// anything they like, and an example that names a file that is not there
	// cannot be pasted. runtime.GOOS still picks the shell label.
	bin := invokedName()
	shell := `bash / zsh - and every command is ONE LINE on purpose, so each
   also pastes cleanly into cmd.exe or PowerShell with the .exe name`
	if runtime.GOOS == "windows" {
		shell = `cmd.exe AND PowerShell - every command is ONE LINE on purpose,
   so each pastes cleanly into either shell unchanged`
	}
	fmt.Fprintf(os.Stdout, `
   nxrm-xfer - real, working examples
   (%s)

   THE READ EXAMPLES NAME %[3]s. Where that repository holds
   examples/hello.txt and examples/tree/, they run as typed.
   A read with no credential proceeds anonymously, the way curl does, and
   says so on stderr - give -UserName to authenticate.

   pull one file - shortest form, repository/path merged, lands here:

      %[2]s pull %[3]s/examples/hello.txt

   the same, naming the output file - curl -o style:

      %[2]s pull %[3]s/examples/hello.txt my-copy.txt

   repository and path as two words work too:

      %[2]s pull %[3]s examples/hello.txt

   a whole folder, layout preserved, into a directory you name:

      %[2]s pull %[3]s/examples/tree tree-copy -Recurse

   is one file there? exit 0 = yes, 6 = no, anything else = could not tell:

      %[2]s find %[3]s/examples/hello.txt

   list everything under a folder:

      %[2]s find %[3]s examples -Recurse

   does the server answer at all:

      %[2]s whoami

   for CI - the same pull as one JSON document on stdout (state names:
   transferred, skipped, would-transfer, refused, failed, errored):

      %[2]s pull %[3]s/examples/hello.txt -Json

   Every short form has a flag spelling too (-RepositoryName,
   -RepositoryPathOrFile, -Path, -LocalTarget) - see -h SYNOPSIS. Flags
   and short forms mix freely; a conflicting duplicate is refused. One
   caveat: a positional VALUE that itself starts with a dash needs a --
   before it, or it is read as a flag.
   Flag names can be typed in any case, with one dash or two:
   -RepositoryName, -repositoryname and --repository-name are the same.
   Repository names and paths are not flags. Type those exactly.
   -Anonymous still exists for one job: forcing anonymous when
   NXRM_XFER_USER or NEXUS_USER is set in your environment.

   PUSH IS THE ONE THAT NEEDS EDITING FIRST. Writes need an account,
   and the target path must be your own so two people cannot collide.

      %[2]s push -RepositoryName <repository> -RepositoryPath <folder inside the repository> -LocalSource <local folder or file> -UserName <account>

         -RepositoryName   the repository on the server
         -RepositoryPath   the folder INSIDE that repository to put things in.
                           Leave it out and they go at the top of the repository.
                           Do not repeat the repository name in it.
         -LocalSource      the folder or file on THIS machine to send

   A folder sends what is IN it. The folder's own name is not added:

      %[2]s push -RepositoryName %[3]s -RepositoryPath team/test -LocalSource testdir -Recurse -UserName <account>

         testdir/one.txt       ->  %[3]s/team/test/one.txt
         testdir/sub/two.txt   ->  %[3]s/team/test/sub/two.txt

   Without -Recurse only the files directly in testdir go, and sub/ is
   left.
   One file goes into that folder under its own name:
   -LocalSource testdir/one.txt lands at the same .../one.txt.
   maven2 repositories take no -RepositoryPath. See -h.
   A backslash is read as a slash, on any system: team\test is
   team/test.

   The short way says the same thing. What to send, then where. The
   where is one word: the repository, a slash, then the folder. No
   folder is the top of the repository. Pull is the other way round.

   The first word must be on this machine and the second must not be,
   or push refuses and uploads nothing. That catches most swapped
   words, not all. When unsure, use the three flags above.

   See it first, then send it. -Dryrun moves no files:

      %[2]s push testdir %[3]s/team/test -Recurse -Dryrun -UserName <account>
      %[2]s push testdir %[3]s/team/test -Recurse -UserName <account>

   One file:

      %[2]s push testdir/one.txt %[3]s/team/test -UserName <account>

   Leave some files out:

      %[2]s push testdir %[3]s/team/test -Recurse -Exclude "*.log" -UserName <account>

   PROMOTE - the other one that needs editing, and the one to respect:
   it MOVES a component between repositories server-side, and moving it
   back needs rights the promote accounts do not hold. Dry-run FIRST,
   always, and read the previewed COUNT - a filter matching nothing
   moves nothing and exits 0. -Name for a raw component is the FULL
   stored path, leading slash included:

      %[2]s promote -Repository %[4]s -To %[5]s -Name /promote-test/<stamp>/hello.txt -Dryrun -UserName <stage-account>

   Only when the preview says exactly the count you expect, drop -Dryrun.

   The account's password comes from NXRM_XFER_PASSWORD (or
   NEXUS_PASSWORD). Or make -UserName an op://vault/item/field or
   arn:aws:secretsmanager: reference and skip the password: the binary
   resolves arn: itself, and op:// through the op CLI. There is no default
   account. A command that needs a credential and has none is refused
   with exit 3.

   Point -RepositoryName somewhere real once you trust the shape.
   Full machine contract: -AiHelp.   The checksum story: -HowItWorks.
`, shell, bin, exampleRepo, exampleDevRepo, exampleProdRepo)
}
