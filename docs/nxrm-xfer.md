# nxrm-xfer - reference

Tags: nexus nxrm-xfer go binary upload download checksum raw yum maven2 idempotent oidc secrets retry ci

One compiled binary that pushes to and pulls from Nexus, and skips anything
already there with the same checksum. This page is the full reference: what
every behaviour is, and why it is that way. `HOWTO.md` has worked examples.
`README.md` is the short version.


## Why one binary

It is built for the places where installing things is the problem:

     a Linux build box with no PowerShell
     a Windows laptop where installing modules needs an admin
     a CI runner where every install step is another thing that can break
     a container where the whole point is to add nothing

Download one file and run it. Nothing is installed beside it; only `op://`
references need the `op` CLI. That is a rule, not an accident: once a tool
needs something installed first, it stops being useful in those places.

Flag names match the PowerShell Nexus tools this replaced, so a command translates by
changing the program name.


## Why the skip matters

**Bandwidth.** Pipelines push the same large artifacts far more often than
those artifacts change. Moving bytes that are already at the other end is
waste, and over a VPN other people pay for it.

**Timestamps that still mean something.** Nexus records when a file was last
PUSHED, not when it last CHANGED. Re-upload identical bytes every night and
every artifact looks like it changed last night. During an incident the
question is "when did this actually change?", and a blind re-upload destroys
the answer.


## Build

     ./build-nxrm-xfer              this machine, into ./nxrm-xfer
     ./build-nxrm-xfer --all        five platforms, into ./dist, with SHA256SUMS

The version is stamped from git. `nxrm-xfer -version` reports it, and it is in
every `-Debug1` header, so a run can always say which build produced it.


## Usage

     nxrm-xfer push    -RepositoryName NAME -RepositoryPath PATH -LocalSource DIR-or-FILE [-Recurse]
     nxrm-xfer pull    -RepositoryName NAME -RepositoryPathOrFile PATH [-LocalTarget DIR] [-Recurse]
     nxrm-xfer pull    REPO/PATH [LOCAL]          the short form
     nxrm-xfer find    -RepositoryName NAME -Path PATH [-Recurse] [-Pattern GLOB]
     nxrm-xfer find    REPO/PATH                  the short form
     nxrm-xfer whoami  [-RepositoryName NAME]
     nxrm-xfer promote -Repository SRC -To DEST <filters>
     nxrm-xfer tag     list|get|create|delete|apply|unapply
     nxrm-xfer server  add|list|default|remove
     nxrm-xfer -CheckUpdate | -SelfUpdate
     nxrm-xfer -version | -Examples | -ExitCodes | -HowItWorks | -AiHelp

The default server is https://nexus.example.com/nexus. Point elsewhere
with `-RepoServerUrl` or a named server. `-LocalTarget` defaults to the
current directory.

maven2 push takes NO `-RepositoryPath`: coordinates come from the directory
layout under `-LocalSource`, and a prefix would be folded into the groupId,
so the flag is refused there. See Formats.

     -Recurse            include subfolders
     -Exclude PATTERN    leave files out, repeatable (push and pull; find
                         has -Pattern instead)
     -Dryrun             report what would happen, change nothing
     -Quiet              results only, no table
     -DisableChecksum    transfer everything, skip the comparison. On push
                         the read-back only confirms the file exists, so
                         exit 4 cannot happen there; pull still verifies
                         what it downloaded. -DisableMd5Check is an alias
     -UploaderTag TAG    tag each uploaded component (push, Nexus Pro)
     -Anonymous          send no credentials
     -Retry N            total attempts on a transient failure, default 4
     -Concurrency N      files to transfer at once, default 1, max 32
     -Profile NAME       take defaults from .nxrm-xfer.conf
     -SecretKeys a,b     which two fields to read from an AWS secret
     -ShowCredentialPrefix  with -Debug1, show part of the account and password
     -Debug1 / -Debug2   diagnostics, on stderr


## What the table shows

     Download? Target_Hash Nexus_Hash  Target_Modified   Nexus_Modified         Size
     --------- ---------- ---------- ----------------- ----------------- ----------
         False 692c04d78~ 692c04d78~ 2026-08-23 18:23  2026-08-21 21:15        95 B
               from nexus  raw-hosted/team/testing-area/.../x.jar
               to   local  /Users/someone/out/x.jar
               local copy has the same checksum

Both checksums, both timestamps, and BOTH PATHS IN FULL.

The paths matter most. An asset path alone does not say which repository it
came from, and says nothing about where the bytes landed. Those are the two
things a reader needs, so they are never shortened. They sit on their own
lines rather than in a column, which is what lets them show in full while a
row stays under 80 characters.

Both checksum columns show the first nine characters. The full values are in
`-Debug2` and `-Json`.

Seeing both timestamps together is how a file that really changed is told
apart from one that was only pushed again. That is the question this tool
exists to keep answerable.

BOTH TIMESTAMPS ARE LOCAL TIME. Nexus stores UTC and a file's mtime is local.
Showing one of each would put a file pushed seconds ago five hours apart from
itself. The Nexus value is converted.


## Credentials

Three forms, chosen by what `-UserName` starts with:

     -UserName upload-team-allrepo
          a literal account. The password comes from NXRM_XFER_PASSWORD, or
          from -Password - which works, and WARNS every time, because a
          command line is readable through ps, shell history and CI logs.

     -UserName op://VAULT/ITEM/FIELD
          1Password. TWO slashes; a single slash is refused with a message
          saying so. The account name is the field's name, the text after
          the last slash. Name each field after the account it holds.

     -UserName arn:aws:secretsmanager:us-east-2:ACCOUNT:secret:NAME
          AWS Secrets Manager. The secret supplies BOTH the account and the
          password. See "Secret shapes".

With no `-UserName`, the environment is read as a PAIR:

     NXRM_XFER_USER / NXRM_XFER_PASSWORD   if either is set, both come from
                                           here and NEXUS_* is not read
     NEXUS_USER / NEXUS_PASSWORD           used when neither is set

The pairs never mix. Other Nexus tools read `NEXUS_PASSWORD` too, so a machine
can have one exported for something else. `NXRM_XFER_USER` beside that stray
password would send the wrong secret for the right account. Instead the run
fails with exit 3, "no password given", and nothing is sent.

The account, first match wins: `-UserName`, a `UserName` in your config
profile, the environment pair, then a `[server NAME]` entry's `UserName`.

A password given alongside a reference is refused, not ignored. One of the
two would lose, and the caller believed in whichever one it was.

Reads (pull, find, whoami) with no credential anywhere go ahead anonymously
and say so on stderr. A credential that was provided but does not resolve is
exit 3. It never drops to anonymous. Writes always need one.


## Why the ARN form is the one worth using

The AWS secret carries the account name as well as the password, so a caller
never names the account. Rotate the service account and every caller keeps
working with no change anywhere.

It also takes the password out of the pipeline. AWS credentials are found in
this order:

     1. environment       AWS_ACCESS_KEY_ID and AWS_SECRET_ACCESS_KEY, plus
                          AWS_SESSION_TOKEN when set. A GitHub Actions job
                          after configure-aws-credentials
     2. web identity      OIDC directly: AWS_WEB_IDENTITY_TOKEN_FILE with
                          AWS_ROLE_ARN (AWS_ROLE_SESSION_NAME is optional)
     3. container role    ECS, Fargate, CodeBuild, through
                          AWS_CONTAINER_CREDENTIALS_FULL_URI or _RELATIVE_URI -
                          including CodeBuild-hosted GitHub Actions runners,
                          which have no IMDS
     4. instance metadata an EC2 instance or runner with a role, IMDSv2

The web identity step calls STS in AWS_REGION, default us-east-1. The secret
itself is always read in the region its ARN names.

On a runner with a role or an OIDC trust there is no password and no
long-lived AWS key anywhere. The command says which secret to read; the role
decides whether that is allowed.

     - uses: aws-actions/configure-aws-credentials@v4
       with:
         role-to-assume: arn:aws:iam::ACCOUNT:role/ROLE
         aws-region: us-east-2
     - run: |
         nxrm-xfer push -RepositoryName raw-hosted \
           -RepositoryPath product/nightly -LocalSource ./out -Recurse \
           -UserName arn:aws:secretsmanager:us-east-2:ACCOUNT:secret:team/nexus/serviceid/NAME

IMDSv1 is not supported. It needs no token, which is what makes an SSRF bug
on an instance enough to lift its role.

The AWS calls are signed by hand rather than with the AWS SDK, which would
add dozens of modules to a tool whose value is being one file. The tests
check the signer against the published AWS SigV4 test vectors.


## Secret shapes

The secret does not have to use our field names. These are tried in order:

     {"id": "...",       "pw": "..."}          one convention
     {"username": "...", "password": "..."}    AWS-generated and most others
     {"user": "...",     "pass": "..."}

Anything else, name the fields:

     -SecretKeys login,secret

A secret that is a plain string rather than JSON is accepted too. The
password is the whole value and the account is the last segment of the
secret name, the same rule the 1Password form uses:

     .../secret:team/nexus/serviceid/upload-team-allrepo
                                     ^^^^^^^^^^^^^^^^^^^^^^ the account

If nothing matches, the error lists the field names the secret has. Field
names are not secret; values are, and none are ever shown.


## whoami - check a credential before relying on it

     nxrm-xfer whoami
     nxrm-xfer whoami -RepositoryName raw-hosted
     nxrm-xfer whoami -UserName arn:aws:secretsmanager:us-east-2:ACCOUNT:secret:NAME

It moves nothing. It answers, in order, the four questions a failed push
otherwise runs together:

     is there an AWS credential at all, and where did it come from
     may it read the secret
     does the secret have a shape we understand
     does Nexus accept the account inside it

Each has a different fix and a different owner, so it stops at the first that
fails and names that step. Run it while setting up OIDC or a new Secrets
Manager grant.

A 403 from Nexus counts as authenticated, and says so: the login worked and
only the permission did not. Those are different problems, and mixing them up
sends people to the wrong system.

With `-RepositoryName` it also asks whether that repository is visible. If the
credential was refused, exit 3 wins over the repository answer: once the door
is shut, a 404 on the repository may only mean the credential cannot see it.


## Retrying

     -Retry 4            default: 4 attempts, so 3 waits
     -Retry 1            off
     -RetryWait 2s       start from this wait and double from there
     -RetryMaxWait 45s   cap on any single wait, default 30s

The default waits are 5s, 15s and 30s. Jitter SUBTRACTS: each wait lands
between half and all of its value, so copies started together do not retry
together. That puts the total patience between 25 and 50 seconds. Past the
end of the schedule the last value repeats, so a higher `-Retry` buys more
attempts, not longer waits.

The waits are seconds, not milliseconds, because of what is being waited on:
Nexus finishing somebody else's large upload or download.

     Retried:     network errors, 429, and any 5xx - including a download
                  whose connection drops partway, which starts again from
                  byte zero
     Not retried: everything else, including every other 4xx, a local
                  failure such as a full disk, and a host name that does not
                  exist

That line is deliberate. A 401 is not transient. Retrying it wastes time,
hides the real answer behind a delay, and can help lock an account out. A
failure that happened before anything left the machine - a file that will
not open, a request that will not build - only gets the same error later.

**A server that does not answer.** A connect gives up after 10 seconds. One
that gets no answer is tried at most twice, whatever `-Retry` says, about 25
seconds in all: a network that cannot get there does not start working between
retries. A refused connection keeps the full schedule, because that is what
a restarting server gives. A SOCKS tunnel that is up but whose far end cannot
connect counts as no answer, and is named as the proxy's problem.

Each retry that never connected prints a `-WARN-` line naming the address
that did not answer. Through a proxy that address is the proxy's. At most
one line every 10 seconds, so many files failing at once print one line.
`-Quiet` turns the line off; the final error still prints, with what to
check.

Known limit: a SOCKS proxy that accepts the connection and then stops
answering can hang until Ctrl-C, because Go gives the SOCKS handshake no time
limit. An HTTP proxy that does the same is cut off after a minute.

A `Retry-After` header is honoured on every Nexus API call, upload and
download, in both forms RFC 7231 defines, and is capped so a misconfigured
proxy cannot stall a build.

Uploads retry by rebuilding the request, because a streamed body cannot be
replayed. That is safe: Nexus stores raw and yum by path and maven2 by
coordinates, so a repeated upload of identical bytes replaces rather than
duplicates.


## Long transfers

A transfer has no time limit. A 4 GB artifact over a slow VPN may take as
long as it takes. What is bounded is SILENCE: if no bytes move for
`-StallTimeout` (default 2m) the transfer fails and says how far it got.

Every `-ProgressEvery` (default 1m) a line goes to stderr:

     pulling artifact.bin: 412 MB of 2.10 GB (19%), 14.0 MB/s, 1m0s elapsed

Plain lines, never a spinner, so CI logs stay readable and a job that is
killed for producing no output stays alive. `-ProgressEvery 0` turns the line
off. `-StallTimeout 0` waits forever. `-Quiet` drops the line and keeps the
stall detection.

Transfers stream, so memory stays flat whatever the file size.
`hugefile_test.go` measures it:

     NXRM_HUGE_TEST=1 NXRM_HUGE_GB=4 go test -run TestHuge -timeout 40m -v .


## find - does this already exist

     nxrm-xfer find -RepositoryName repo -Path team/area/thing.jar
     nxrm-xfer find -RepositoryName repo -Path team/area -Recurse
     nxrm-xfer find -RepositoryName repo -Path team/area -Pattern "*.rpm"

Exact path by default. `-Recurse` answers "is there anything under this
folder", which is the only way to ask about a folder: Nexus has no folders,
so a folder exists exactly when something is stored under that prefix.

`-Pattern` globs on the FILENAME and implies `-Recurse`. It is
`filepath.Match`, the same matcher `-Exclude` uses. An invalid pattern is
refused before any request.

`-Path` IS ALWAYS REQUIRED, including with `-Recurse` and `-Pattern`, so a
whole-repository listing is never an accident: a product repository holds
tens of thousands of components, and nobody reads that listing.

With `-Quiet` it prints nothing and only sets the exit code.


## Why not-found is exit 6 and not exit 1

grep's convention, 0 found and 1 not found, is wrong here:

     if ! nxrm-xfer find -RepositoryName repo -Path thing.jar; then
        nxrm-xfer push ...          # "not there, so publish it"
     fi

If 1 meant both "not found" AND "something went wrong", an expired credential
or a dead VPN reads as "not there", and the script publishes a duplicate or
overwrites a release. A wrong answer given with confidence is worse than no
answer.

So 6 means the question was ASKED AND ANSWERED and the answer is no. Anything
that stopped it being answered keeps its own code. Plain `if` still works in
bash and batch, because 6 is non-zero, but a careful script can tell the
difference:

     nxrm-xfer find -RepositoryName repo -Path thing.jar -Quiet
     case $? in
        0) echo "already there" ;;
        6) echo "not there, publishing" ;;
        *) echo "could not tell - stopping" ; exit 1 ;;
     esac


## How lookups work

**An empty search answer is checked.** find, the pull listing and the push
skip-check ask Nexus's search API first. When that finds NOTHING, they try
routes that do not depend on the search index: a content HEAD for a single
file, the browse pages for a folder, then the plain assets API, which is
served from the repository's own records. Assets found this way carry the
same checksums, so they still skip and still verify.

The fallback runs only after search has said no, because the assets API can
walk the whole repository: a lookup that works never pays for it. A search
that returns SOME of the files is trusted as it stands, so a partly caught-up
index can still make `-Recurse` miss files. If the fallback cannot run - an
older Nexus, or an account that may search but not list - the search answer
stands and `-Debug1` says why. The fallback can recover an answer; it can
never make one worse.

**maven2 never uses search.** Search's `group` field is the maven groupId
there, not the directory path, so a path-shaped filter matches nothing. And
files pushed with a plain HTTP PUT (curl, scripts, most CI) carry no
coordinates at all: the assets API shows `"maven2": {}` for them. So on a
repository Nexus reports as maven2:

- A single file is ONE HEAD on the content endpoint,
  `/repository/<repo>/<path>`. A 404 there is authoritative, because the
  content endpoint is the repository and there is no index to lag. find's
  exit 6 means it, in well under a second.
- A recursive listing crawls the browse endpoint,
  `/service/rest/repository/browse/<repo>/<path>/` - the same directory pages
  a browser shows - scoped to the asked-for folder, one GET per directory,
  with the per-file HEADs running concurrently.
- Checksums come from the content ETag, which Nexus computes as the file's
  sha1. The compare order is sha256, then sha1, then md5, so skip and
  verify work on files with no coordinates.

If the format lookup fails for any reason but no connection, the search route
is used.

The crawl is hardened the way anything that parses server HTML must be. It
cannot leave the folder it was asked about. Entity- and percent-encoded links
decode the way a browser would, so `foo&bar.jar` or a name with a space works
end to end. Self-links end the walk, an oversized listing is refused rather
than parsed short, and a hard directory cap bounds it. Once the format is
known, the full-repository walk cannot run on maven2.

Known limit: a maven2 push into a DOTTED directory layout ("com.example/..."
as a literal folder) builds its skip-check HEAD against a path the server
spells differently, so the skip misses and the file uploads again. The
standard slash layout is not affected.

Known limit: on raw and yum, a recursive pull or find trusts the search
index for the list of files. If Nexus has indexed only some of the files
under a folder, which happens just after an upload, the list comes back
short and looks complete. The pull then fetches fewer files than exist and
reports success. An empty list is checked a second way. A short one cannot
be told from a full one. When the count matters, check it against what was
pushed, or run the pull again a minute later: it skips what it has and
fetches what the index has caught up on. maven2 is not affected, because it
reads the folder listing and not the index.


## Promotion and tagging

     nxrm-xfer promote -To released-repo -Repository staging-repo -Tag rc-7.4.1
     nxrm-xfer tag list
     nxrm-xfer tag create  release-7.4.1 -Attribute owner=team
     nxrm-xfer tag apply   release-7.4.1 -Repository staging -Group /com/example/thing/7.4.1
     nxrm-xfer tag unapply release-7.4.1 -Repository staging -Group /com/example/thing/7.4.1
     nxrm-xfer tag delete  release-7.4.1

Both need Nexus Repository Pro. Staging and tagging are Pro features.
`nxrm-xfer whoami` prints the edition when the server discloses it.

Promotion MOVES components between repositories without uploading them again.
The artifact that was tested is byte for byte the artifact that ships, which
is the reason to promote rather than rebuild.

The tag name is positional. `-Tag` means "select things that already carry
this tag", which is a different job.

Nexus's search index can lag a fresh upload, so promote re-asks an empty
match for up to `-IndexWait` (default 60s; 0 does not wait) before saying
nothing matched. A time takes a unit: `-IndexWait 90s`, not `-IndexWait 90`. `tag apply` and `tag unapply` always wait 60s.

`-Filter key=value` reaches format-specific search keys. It may not set a key
that has its own flag - repository, group, name, version, tag, format - which
is exit 2.

`promote -Verify` checks afterwards: every matched component gone from the
source and, by coordinates, present in the destination, polled for
`-IndexWait`. A component whose coordinates were already in the destination
cannot be confirmed, so it fails `-Verify`. Exit 4 names which check failed.


## -Name is the FULL PATH for a raw component, not the filename

For a raw component Nexus stores:

     group : /ci-promote/33096010996
     name  : /ci-promote/33096010996/moveme.txt

The name INCLUDES the group and the leading slash. So this matches nothing:

     -Group /ci-promote/33096010996 -Name moveme.txt        <- ZERO components

and this is what you want:

     -Name /ci-promote/33096010996/moveme.txt

A filter that matches zero components is not an error. `promote` moves
nothing and exits 0, `tag apply` tags nothing and exits 0, and both are
correct: they were asked to act on an empty set. That is why a wrong filter
here is hard to see, and why every changing command previews the count first.
**Read the count, not the exit code.**


## -Group matches EXACTLY

-Group is not a prefix:

     /team/testing-area/org/example/demo-test              matches nothing
     /team/testing-area/org/example/demo-test/thing/1.0.0  matches

The group of a raw component is the FULL directory holding it. A parent path
matches nothing and reports nothing matched, so a filter that looks right can
quietly select zero components.

When in doubt, list what exists first:

     nxrm-xfer promote -Repository REPO -To anything -Dryrun


## The scope guards

Without `-Dryrun`, that last command would move a whole repository. So the
changing forms of promote, `tag apply` and `tag unapply` refuse two shapes:

     nxrm-xfer promote -Repository src -To dest                  exit 2, refused
     nxrm-xfer promote -To dest -Group /a/b                      exit 2, refused
     nxrm-xfer promote -Repository src -To dest -Group /a/b      moves that group
     nxrm-xfer promote -Repository src -To dest -WholeRepository moves all of src
     nxrm-xfer promote -To dest -Group /a/b -AllRepositories     server-wide

`-Repository` alone is refused because it is on every promotion, so it never
narrows one. No `-Repository` at all is refused because the query would then
match across every repository on the server. The two overrides are separate:
`-WholeRepository` is one repository, `-AllRepositories` is all of them, and
neither authorises the other. `-Dryrun` is not blocked and still lists what
matches.


## Nothing irreversible happens without showing you first

Promotion and tagging rearrange the server. They cannot be judged from
anything local, and running the command again does not undo them. So:

     an empty filter is REFUSED, not warned about
     every changing command previews what it matched, with or without -Dryrun
     the filter is printed back before anything happens

The empty-filter guard matters most. A staging move with a forgotten flag
would move a whole repository, and Nexus reports success. That failure looks
like a very effective promotion.

The filter builder follows the QueryBuilder in Sonatype's own Go client. The
error handling does not: a 400 from the server is an error here.


## -Dryrun answers "what would move"

     nxrm-xfer push -RepositoryName repo -LocalSource ./dist -Dryrun

     Would upload: 3 (44.7 MB)   Skipped: 12 (0 B not moved)   Nothing was changed.

What would move is counted apart from what did move, and the summary says
outright that nothing changed. A preview that reports bytes as transferred
gets believed.

The Upload? and Download? column still reads True for files that would move,
so the table reads the same way in both modes.

A dry run exits 0. The exception is asking about nothing: a `-Dryrun` push
at an empty or all-excluded source, or a pull whose `-Exclude` removes
everything, exits 2, the same as the real run, because "what would move" has
no answer. A preview that contains refusals, such as
maven sidecar files, is still a preview.


## Concurrency

     -Concurrency 4

Results are collected by index and the table is written in the original
order, so four workers print exactly what one prints. The table gets pasted
into tickets and compared between runs.

Debug forces a single worker and says so. Lines from parallel workers would
interleave, and `-d-` output should read top to bottom as one story.

The range is 1 to 32. A value outside it is clamped, with a warning. Past a
handful the limit is Nexus and the network, and a large number mostly
produces 429s and retries.


## The /nexus context path

Nexus can be served from the root or from a prefix. Both servers here use
`/nexus`, and the built-in default has it.

Get it wrong and every request returns 404, which reads as "the artifact is
not here" and sends you looking for the file instead of the URL. So on a 404
the tool asks the other path, once:

     -WARNING- the Nexus context path in -RepoServerUrl looks wrong.
               https://host/service/rest/v1/repositories/r returned 404
               https://host/nexus/service/rest/v1/status answered
               Using https://host/nexus for this run. To make it permanent:

                   -RepoServerUrl https://host/nexus

               or add a profile to .nxrm-xfer.conf and use -Profile:

                   [prod]
                   RepoServerUrl = https://host/nexus

It tries exactly one alternate, checks it against the status endpoint before
using it, and always says what it did. A silent correction would leave the
config broken while the run worked.

A real 404 stays a 404. If the configured path answers and the repository is
not there, nothing is second-guessed. The probe happens at most once per run.
With concurrent workers it happens once and the others wait for its answer.
promote and tag preview before they change anything, and the preview is a
read, so the correction has already happened before anything moves.

The URL is also cleaned before use. An address pasted from the browser, the
API docs, or a download link works:

     https://host/nexus/#browse/browse:raw-prod
     https://host/nexus/service/rest/v1/repositories
     https://host/nexus/repository/raw-prod/a/b.tar.gz

all reduce to https://host/nexus. A trailing slash is removed: Nexus 3.81
and newer (Jetty 12) reject the `//service/rest/...` it would build.


## Profiles

Stop retyping the same flags. In `.nxrm-xfer.conf`:

     [testing]
     RepositoryName = raw-hosted
     UserName       = arn:aws:secretsmanager:us-east-2:ACCOUNT:secret:team/nexus/x
     Concurrency    = 4

     nxrm-xfer pull -Profile testing -RepositoryPathOrFile some/path -LocalTarget .

Keys are FLAG NAMES without the dash. A `[default]` section applies when no
`-Profile` is given. A flag on the command line always wins: values load only
into flags that were not given, because a file overriding a typed argument
would make the command say one thing and do another.

A `Password` key is REFUSED, not ignored. A config file is exactly where a
password would get pasted, and ignoring it would leave it on disk while the
run appeared to work. A misspelled key is refused too, because a setting
that silently never applies is worse than an error.

The file is looked for in this order:

     $NXRM_XFER_CONF
     ./.nxrm-xfer.conf        project settings beat personal ones
     ~/.nxrm-xfer.conf

When no config exists anywhere, one is written to your home directory on the
first run. Every setting in it is commented out, so it changes nothing until
you edit it. The `[default]` header is live but empty. That write has four
guards:

     home only, never the working directory   a dotfile in a git repo gets
                                              committed and read by everyone
                                              who clones it
     never in CI                              runners throw it away, and
                                              jobs can share one home
     only when a person is present            no silent writes into
                                              somebody's home directory
     best effort, always                      a read-only home in a
                                              container never fails a run

An existing file is never touched, however broken it is.


## Named servers

The same file holds the servers, so a name replaces a URL:

     [server work]
     Url      = https://nexus.example.com/nexus
     Proxy    = socks5h://127.0.0.1:9080
     UserName = arn:aws:secretsmanager:us-east-2:ACCOUNT:secret:team/nexus/x

     [servers]
     Default = work

The tool manages these: `server add NAME URL`, `server list`,
`server default NAME`, `server remove NAME`. `add` probes the address before
saving. It tries what you pasted, then the `/nexus` context, and saves the
base a real request worked against. An address that does not answer is
refused, because a config entry that is wrong is worse than none; `-Force`
saves it anyway and says so. Rewrites keep every other line of the file as
written, and are atomic: a temp file renamed into place.

How a run picks its server, first match wins:

     -RepoServerUrl <url>       a raw URL
     -Server NAME               a named entry, typed or from a profile
     RepoServerUrl in a profile a raw URL from the config
     NXRM_XFER_SERVER           a name, or a raw URL
     [servers] Default          the config's choice
     the built-in default       may be absent in a public build

Both flags together are refused, exit 2. A profile's `RepoServerUrl` yields
to a typed `-Server`: the command line wins.

The entry's `Proxy` sits BELOW the environment: `-Proxy`, then
`NXRM_XFER_PROXY`, then the entry, then `HTTPS_PROXY`. The entry says how the
server is usually reached; the environment says what the machine has right
now, and a tunnel that just opened on another port must win without editing
a file. The entry's `UserName` is used only when neither the flag nor the
environment gave one. It counts as PROVIDED, so a reference that fails is
exit 3, never anonymous.

Section names and the Default value are case-insensitive. Server names with
control characters, and URLs carrying them or `user:password@`, are refused
before anything is written or sent.


## A config in the working directory

The working directory is searched before HOME, so a `.nxrm-xfer.conf`
committed to a repository is read by everyone who clones it, and none of them
chose it. So it may not decide where a credential goes.

Its `UserName`, `SecretKeys`, `ShowCredentialPrefix`, `Host = auto`,
`WholeRepository` and `AllRepositories` are ignored with a warning. The last
two must be typed, because they confirm a change with no undo. For the same
reason the keys that choose what a promote or tag change acts on are ignored
there: `Repository`, `Group`, `Name`, `Version`, `Tag`, `Format`, `Filter`
and `To`. Push, pull and find settings such as `RepositoryName` still apply.

Its `LocalSource` and `LocalTarget` must name a path inside the directory. An
absolute path, any `..`, or a symlink that resolves outside it is exit 2
before anything is read or sent. A target that does not exist yet is judged
by its nearest existing parent.

If it chose the server or the proxy - `RepoServerUrl`, `Server`, `Proxy`,
`[servers] Default`, or a `[server NAME]` entry named by `-Server` or
`NXRM_XFER_SERVER` - and a credential is set, the run stops with exit 2
before any secret is resolved or any request is made. Reads with no
credential still use its server: there is nothing to leak.

It is the same file however it is reached. `NXRM_XFER_CONF` pointing at it by
`./`, a full path, a symlink or another letter case is still the
working-directory file. Two ways to take the choice back: type
`-RepoServerUrl` (and `-Proxy`, if it set one), or set `NXRM_XFER_CONF` to any
other config file. A config
in your home directory is yours and is trusted, even while you stand in your
home directory.

**Symlinks inside a folder are checked however the folder was named.** Push
walks the folder and resolves every link. One that lands outside the folder
stops the run with exit 2 before anything is uploaded, and the message lists
each link and where it leads. A link that stays inside is uploaded. The folder
named on the command line may itself be a link, because you chose it; links
found inside it are still checked. Pull re-checks each destination with links resolved, and creates the
`.part` file with `O_EXCL` after removing whatever had that name, so a
`.part` link cannot redirect the write.


## Behind a proxy

`HTTPS_PROXY`, `HTTP_PROXY` and `NO_PROXY` are honoured. `-Proxy`, or
`NXRM_XFER_PROXY`, sets a proxy for this tool only, which suits a laptop
that sometimes needs a tunnel: exporting `HTTPS_PROXY` would send curl, git
and every package manager down it too. `NO_PROXY` (or `no_proxy` when it is
unset) applies in every case, by host name, domain suffix and port, but not
by CIDR range. `localhost` and loopback addresses never go through a proxy.

A SOCKS proxy must be `socks5h://`, not `socks5://`. The `h` resolves names
at the proxy. Without it an internal host name is looked up locally, fails,
and looks like the server is down. The tool warns on `socks5://`. An
unparseable proxy is exit 2, never ignored.

TLS is not affected: the real host name is still used, so certificates
validate normally. TLS uses the system trust store, and there is no
insecure-skip flag.


## -Json: the machine contract

`-Json` on push, pull, find and whoami prints ONE JSON document on stdout and
nothing else there. Progress lines and the anonymous-identity note stay on
stderr, so a long run still shows it is alive and stdout parses clean.
promote and tag REFUSE the flag with exit 2 rather than print nothing: an
empty stdout with exit 0 would be a silently swallowed flag.

Every document carries `schemaVersion`, currently 1. It changes only when a
stable field changes meaning or goes away. A NEW field is not a change, so a
consumer checks the version it knows and ignores fields it does not. Stable
fields: schemaVersion, command, repository, path, found, dryRun,
files[].state, files[].local, files[].remote, files[].size, summary, and
whoami's authenticated/anonymous/serverFault. `reason`, `error` and `detail`
are informational and their wording may change.

Per-file `state` is one of: transferred, skipped, would-transfer, refused,
failed, errored - and `found` for find, which prints its document on BOTH
verdicts while the exit code still carries 0 found / 6 not. The document is
the detail; the exit code is the verdict.

     nxrm-xfer pull r/some/path -Dryrun -Json | jq -r '.files[].state'


## Exit codes

     0    success, INCLUDING when nothing needed transferring
     1    something unexpected
     2    bad arguments
     3    no credential, or Nexus rejected it
     4    bytes moved but failed the check afterwards: checksum different,
          or size wrong when the server offers no checksum
     5    some files transferred, some failed
     6    'find' only: asked and answered, it is not there

There is no code for "nothing to do". Skipping everything is the tool
working: the files were found, compared, and already there. Most CI systems
treat any non-zero exit as a failed step, so a separate code would turn the
best outcome into a red build.

Finding nothing at all is different. A push whose `-LocalSource` holds no
files, or whose files are all excluded or all refused, exits 2: otherwise a
mistyped path would publish nothing and pass CI. Pull exits 2 when `-Exclude`
removes everything. This holds with `-Dryrun` too. A pull of a path with
nothing there at all is exit 1, with a message naming the path.

`nxrm-xfer -ExitCodes` prints the full table.


## Inside GitHub Actions

Detected from `GITHUB_ACTIONS`, and inert everywhere else:

     the decision table is added to the job summary
     failures are emitted as ::error:: annotations

Annotations encode newlines, because Actions otherwise keeps only the first
line, and the useful part of these messages is usually the second and third.


## What the server log sees: the User-Agent

Every request to the Nexus server says what made it. There is no flag. A
download redirected to another host gets neither the credential nor this
header.

     nxrm-xfer/1.2.1 (darwin/arm64; origin=user; id=jhvl6g)
     nxrm-xfer/1.2.1 (darwin/arm64; origin=user; agent=marks-laptop; id=k3p9xa)
     nxrm-xfer/1.2.1 (linux/amd64; origin=build; repo=mark-hubers/nxrm-xfer;
                      run=34696508747; id=hcsqhp)
     nxrm-xfer/1.2.1 (linux/amd64; origin=build; agent=coral-nightly;
                      host=agent07; repo=team/Nightly_builds/Coral; run=4471; id=q8w2zm)

The first is the default at a terminal. The third is the default in GitHub
Actions (`GITHUB_ACTIONS=true`), where origin, repo and run are filled in.
Jenkins, seen through `JENKINS_URL` or `BUILD_URL`, gets the same from
`JOB_NAME` and `BUILD_NUMBER`. Anything else that sets `CI` reports
`origin=build` with no job detail. A field with nothing to say is left out
rather than sent empty.

Nexus records the User-Agent verbatim in `request.log`, and those logs are
kept. So this is the one field that can carry why a transfer happened into a
place that is already kept, with no server change.

     origin   build or user
     agent    a label YOU choose. Nothing detects it
     host     OFF unless you ask. -Host auto sends this machine's short host
              name, up to the first dot; -Host LABEL sends that text instead
     repo     GITHUB_REPOSITORY, or Jenkins JOB_NAME
     run      GITHUB_RUN_ID, or Jenkins BUILD_NUMBER
     id       six random characters per run. A push of fifty files is fifty
              log lines; this ties them together

Nothing about the machine is sent unless somebody asked: no host name, no
local login. Comparable tools - curl, Maven, Docker, kubectl, npm, pip, the
AWS CLI, Terraform - send tool, version and platform, and none sends a host
name or a login.

`agent` and `host` are the two the tool cannot work out. A flag beats the
config file, and the config file beats the environment:

     nxrm-xfer push -Agent fleet-arm64-pool -Host auto ...
     export NXRM_XFER_AGENT=coral-nightly    NXRM_XFER_HOST=auto
     Agent = marks-laptop     Host = uip-win-build-01     in .nxrm-xfer.conf

`-Host` takes three shapes:

     off                 the default. Nothing about this machine is sent
     auto                this machine's short host name
     uip-win-build-01    that literal text

**`Host = auto` is IGNORED from a `.nxrm-xfer.conf` in the working
directory.** The run goes on, with a warning, and nothing about the machine
is sent. That file arrives with a git clone, and would otherwise turn on host
name reporting for everyone who checks the repository out.

`ip-10-240-75-167` is a name. `fleet-arm64-pool` is an answer.

**Every value here is a CLAIM, not a fact.** The client says it is a build
and nothing checks that. It is the right tool for working out what happened.
It is not an audit record.

Values are cleaned before they go on the wire: parentheses, semicolons,
equals signs, commas, backslashes and double quotes become `_`, control characters and non-ASCII are dropped, and
each field and the whole string are capped. A branch named
`fix(push); origin=user` would otherwise put `origin=user` on a line whose
origin is `build`, and a grep for build uploads would believe it.


## The certificate warning

Every run against an https server reads the certificate it was served. When
that certificate expires within 10 days, one line goes to stderr:

     -WARNING- the TLS certificate for nexus.example.com expires in 8 days (2026-09-26). Renew it before then.

Once per run. It never fails the transfer, and it does not break `-Json`.
This tool runs many times a day in pipelines people watch, which makes it a
good place for the warning.

     -CertWarnDays 10             flag. 0 turns it off
     NXRM_XFER_CERT_WARN_DAYS     environment
     CertWarnDays = 10            in .nxrm-xfer.conf

Ten days is two working weeks of margin, and stays quiet through 47-day
certificate lifetimes.

`whoami` also prints what the server says about itself, from the Server
header of a response it already has. No extra request, no privilege needed:

     nexus.example.com            nexus  : Nexus/3.83.1-03 (PRO)
     nexus-proxy.example.com    nexus  : (version not disclosed; fronted by nginx/1.30.4)

A reverse proxy that replaces the header is reported as "fronted by" rather
than printed as a Nexus version. `-Json` carries `serverVersion` only when it
is Nexus's own, and `serverHeader` raw.


## Sizes

The Size column picks its own unit, and its precision shrinks as the number
grows:

     22 B        small values are just the number
     879 KB      over a hundred, the decimals are noise
     5.72 MB     under ten, two decimals
     38.1 MB     under a hundred, one

Debug shows BOTH forms, because a rounded size is for scanning and the exact
count is for comparing against a server response:

     -d2- local size  = 5.72 MB (6000000 bytes)

One formatter does all of it, so a run never disagrees with itself about how
big something is.


## Debug output, and seeing part of the credential

     nxrm-xfer pull ... -Debug2 2>debug.log

The table and summary go to stdout; diagnosis goes to stderr. Redirecting
results to a file keeps both readable.

     -d-    what it is doing, and why it decided something
     -d2-   the values, URLs and raw response bodies

A password is never written at either level by default. What is logged is
where the credential came from and a fingerprint:

     -d- UserName  = upload...g-repo
     -d- Password  = sha256:73935820 (14 chars)

That answers "is this the same secret as last time" without making the log a
way to reuse it. A debug log outlives the run and gets pasted into tickets.

To answer "is this the secret I think it is", after a rotation or when a
script may be reading the wrong place:

     -ShowCredentialPrefix

     -WARNING- -ShowCredentialPrefix is on: part of a real password will appear below
     -d- UserName         = upload... (36 chars)
     -d- Password         = out... (14 chars)
     -d- Password digest  = sha256:73935820 (14 chars)

Six characters of the account and three of the password. The digest stays so
two runs can still be compared. It is off by default and warns every time.

A password shorter than eight characters gets NO prefix:

     -d- Password  = (5 chars - too short to show a prefix safely)

Three characters of a four-character password is not a hint. It is the
password.


## Formats

raw, yum and maven2.

maven2 has no filename field. Nexus builds the stored name from the
coordinates, so wrong coordinates do not fail: they store the artifact
somewhere else and report success. Coordinates are worked out from the
directory layout and then checked against the filename, and anything that
does not match is refused rather than guessed.

yum is parsed by Nexus on upload. A text file renamed `.rpm` is rejected with
a bare 500 and no message, so yum tests need real packages.

maven2 needs a different account from raw and yum. The raw/yum testing
account has no grant on thirdparty and gets HTTP 400 "Not authorized for
requested path", which is a permissions answer wearing a 400. The tool maps it
to exit 3.


## Tests

     go test ./... -race

No network needed.
