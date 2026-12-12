# nxrm-xfer

[![ci](https://github.com/mark-hubers/nxrm-xfer/actions/workflows/ci.yml/badge.svg)](https://github.com/mark-hubers/nxrm-xfer/actions/workflows/ci.yml)
[![release](https://img.shields.io/github/v/release/mark-hubers/nxrm-xfer)](https://github.com/mark-hubers/nxrm-xfer/releases/latest)
[![Go Reference](https://pkg.go.dev/badge/github.com/mark-hubers/nxrm-xfer.svg)](https://pkg.go.dev/github.com/mark-hubers/nxrm-xfer)
[![license](https://img.shields.io/github/license/mark-hubers/nxrm-xfer)](LICENSE)

Written by Mark Hubers.

Moves files to and from Nexus, and decides when not to move them at all. It
hashes both ends and skips what already matches. That saves the VPN, and it
keeps the Nexus timestamps meaning something: a blind re-push destroys the
only record of what actually changed.

| Read | For |
|---|---|
| this page | the five-minute version |
| `docs/HOWTO.md` | getting it, and worked examples end to end |
| `docs/nxrm-xfer.md` | the full reference, with the reason behind each behaviour |
| `nxrm-xfer -AiHelp` | the operating contract for automation and AI agents |


## Why it was written: the nightly build

A nightly build or a CI job often produces the same binary it produced the
run before. Nothing changed. Most tools, curl included, push it anyway.

Nexus records when a file was last pushed, not when it last changed. So
after every run, every file looks new. The date stops telling you anything.

This tool compares checksums first. A file that is byte for byte the same as
the one in Nexus is not pushed, and its date in Nexus stays where it was.
Only a file that really differs from the last build gets a new date.

Then the date in Nexus answers the question that matters: when did this
file actually change?

One limit. The skip depends on the build giving the same bytes for the same
source. A build that stamps the time or a build number inside the binary
makes a different file every run, and a different file is pushed every run.


## What it does

It moves one file or a whole folder tree, in either direction:

     nxrm-xfer push ./build raw-hosted/team/app/1.4 -Recurse
     nxrm-xfer pull raw-hosted/team/app/1.4 ./deploy -Recurse

The folder layout is kept. Run either command again and only the files that
changed move.

| It does | How |
|---|---|
| Skips what is already there | Compares checksums on both ends before moving anything |
| Checks an upload | Reads the checksum back from Nexus afterwards. A mismatch is exit 4 |
| Protects a download | Writes to a `.part` file and renames it only after the checksum matches |
| Shows before it acts | `-Dryrun` lists what would move and moves nothing |
| Leaves files out | `-Exclude "*.log"` |
| Moves several at once | `-Concurrency 4` |
| Survives a bad link | Retries a dropped connection, and gives up on a transfer that stalls |
| Answers "is it there?" | `find` exits 0 for found and 6 for not there |
| Moves a release forward | `promote` and `tag`, on Nexus Repository Pro |
| Fits a pipeline | `-Json` output, and exit codes a script can test |
| Keeps a password out of scripts | Reads it from the environment, 1Password or AWS Secrets Manager |

### Compared with curl

curl is the usual way to move a file to Nexus, and for one file it is fine.
The rest ends up in a script around it.

| | curl | nxrm-xfer |
|---|---|---|
| A folder tree | A loop you write | `-Recurse` |
| A file that did not change | Uploaded again | Skipped |
| The date on a file in Nexus | New on every run | Changes only when the file does |
| Was the upload intact? | Not checked | Checksum read back from Nexus |
| A download cut off halfway | A short file under the real name | Stays a `.part` file |
| What would this do? | No preview | `-Dryrun` |
| A dropped connection | Retried only if you add `--retry` | Retried by default |


## Get it

Download the binary for your machine, and `SHA256SUMS` to check it against:

     https://github.com/mark-hubers/nxrm-xfer/releases/latest

Or install it with Go:

     go install github.com/mark-hubers/nxrm-xfer/cmd/nxrm-xfer@latest

Or run the container image, built for linux/amd64 and linux/arm64:

     docker run --rm ghcr.io/mark-hubers/nxrm-xfer:latest -v

Or build it from source. It needs Go and nothing else: standard library only,
no modules to fetch.

     git clone https://github.com/mark-hubers/nxrm-xfer
     cd nxrm-xfer
     ./build-nxrm-xfer             this platform, as ./nxrm-xfer here
     ./build-nxrm-xfer --all       all five into dist/, plus dist/SHA256SUMS

The five binaries, and which machine each is for:

     nxrm-xfer-darwin-arm64        Mac on Apple silicon
     nxrm-xfer-darwin-amd64        Mac on Intel
     nxrm-xfer-linux-amd64         build boxes and most containers
     nxrm-xfer-linux-arm64         Graviton, ARM CI runners
     nxrm-xfer-windows-amd64.exe   Windows

On Linux, `uname -m` says `x86_64` for amd64 and `aarch64` for arm64. On
Windows the file can be renamed to `nxrm-xfer.exe`. The name is yours.

It works with Nexus raw, yum and maven2 repositories. Nexus 3.81 and newer
parse URLs strictly (Jetty 12), and the tool cleans the URL to match.

It is not built or tested for docker, npm or the other formats. `promote`
and `tag` need Nexus Repository Pro, because staging and tagging are Pro
features. push, pull and find do not use Pro features, but so far they have
only been tested against Pro.


## Point it at your Nexus

A plain build has no server built in. Name yours one of three ways.

     Tell it once        nxrm-xfer server add work nexus.example.com -Default
     Per run, or in CI   NXRM_XFER_SERVER, or -RepoServerUrl
     Built in            ./build-nxrm-xfer --org org.env

The first suits one person on one machine. The second suits a pipeline. The
third suits a team that hands the tool to many people and wants it to work
with nothing to set up.


## Build your own

`--org` reads a file of KEY=VALUE lines and builds them into the binary:

     cp org.env.example org.env        then edit the values
     ./build-nxrm-xfer --all --org org.env

     SERVER              the Nexus server used when the user names none
     UPDATE_REPO         the repository -SelfUpdate and -CheckUpdate read
     UPDATE_PREFIX       the folder under it, starting with a slash
     EXAMPLE_REPO        the repository the printed examples name
     EXAMPLE_DEV_REPO    the pair the promote example moves between
     EXAMPLE_PROD_REPO
     SOURCE_REPO         where your build's source lives, shown in -h
     OP_ACCOUNT          the 1Password account an op:// reference is read from

Every key is optional. The file is read, never run. A key the script does
not know stops the build, so a typo cannot quietly produce a plain binary.


## Updating it

     nxrm-xfer -CheckUpdate      is there a newer one? changes nothing
     nxrm-xfer -SelfUpdate       download it, verify it, replace this binary

Both read a Nexus repository that holds the releases: one folder per
version, with the binaries and `SHA256SUMS` in it. A plain build has no such
source built in, and says so. Name one for a run:

     NXRM_XFER_UPDATE_REPO=raw-group-prod NXRM_XFER_UPDATE_PREFIX=/tools/nxrm-xfer nxrm-xfer -CheckUpdate

or build it in with `--org`.

**It never updates on its own.** A tool that changes version between two runs
of one pipeline cannot say what produced an artifact. `-CheckUpdate` exits 0
whether or not an update exists, so it is safe as a courtesy check. It keeps
a normal error code when it could not get an answer.

Nothing is truncated. The new binary is checked against `SHA256SUMS` in
memory, written to a temp file beside the old one, and renamed into place. A
failure at any step leaves the working binary where it was. If even putting
it back fails, the error says where the old binary is.

**The checksum proves delivery, not authenticity.** It catches a truncated or
rewritten download. It cannot prove the file is genuine, because
`SHA256SUMS` sits in the same folder: anyone who can write one can write the
other.


## First three commands

In this order. Each one proves the layer the next one depends on.

     nxrm-xfer whoami
        proves the credential, moving nothing. Exit 0 means it works,
        3 means the credential is the problem, 1 means the server is.

     nxrm-xfer find -RepositoryName REPO -Path some/folder -Recurse
        proves the repository and path. Exit 0 found, 6 not there.

     nxrm-xfer push -RepositoryName REPO -RepositoryPath PATH \
         -LocalSource ./dir -Dryrun
        proves the plan. Shows what would move and touches nothing.

Then drop the `-Dryrun`.


## Real, working examples

The read examples name a repository called `raw-hosted`. On a server that
has that repository, with an `examples/` folder in it, they run as typed. A
build made with `--org` prints your own repository names. Each command is one
line, so it pastes into bash, zsh, cmd.exe and PowerShell unchanged. On
Windows, spell the binary `nxrm-xfer.exe`. The binary prints this same set,
matched to your machine: `nxrm-xfer -Examples`.

```
# pull one file - shortest form, repository/path merged, lands here
nxrm-xfer pull raw-hosted/examples/hello.txt

# the same, naming the output file - curl -o style
nxrm-xfer pull raw-hosted/examples/hello.txt my-copy.txt

# repository and path as two words work too
nxrm-xfer pull raw-hosted examples/hello.txt

# a whole folder, layout preserved, into a directory you name
nxrm-xfer pull raw-hosted/examples/tree tree-copy -Recurse

# is one file there? exit 0 = yes, 6 = no, anything else = could not tell
nxrm-xfer find raw-hosted/examples/hello.txt

# list everything under a folder
nxrm-xfer find raw-hosted examples -Recurse

# does the server answer at all
nxrm-xfer whoami

# for CI - the same pull as one JSON document on stdout
nxrm-xfer pull raw-hosted/examples/hello.txt -Json
```

Push needs editing first. Writes need an account, and the target path must
be your own so two people cannot collide.

```
nxrm-xfer push -RepositoryName <repository> -RepositoryPath <folder inside the repository> -LocalSource <local folder or file> -UserName <account>
```

| Flag | What it is |
|---|---|
| `-RepositoryName` | the repository on the server |
| `-RepositoryPath` | the folder inside that repository to put things in. Leave it out and they go at the top of the repository. Do not repeat the repository name in it |
| `-LocalSource` | the folder or file on this machine to send |

A folder sends what is in it. The folder's own name is not added:

```
nxrm-xfer push -RepositoryName raw-hosted -RepositoryPath team/test -LocalSource testdir -Recurse -UserName <account>
```

| On this machine | Lands at |
|---|---|
| `testdir/one.txt` | `raw-hosted/team/test/one.txt` |
| `testdir/sub/two.txt` | `raw-hosted/team/test/sub/two.txt` |

Without `-Recurse` only the files directly in `testdir` go, and `sub/` is
left. A backslash is read as a slash, on any system: `team\test` is
`team/test`.

One file goes into that folder under its own name. `-LocalSource testdir/one.txt`
lands at the same `.../one.txt`. maven2 repositories take no `-RepositoryPath`.
The folder layout on this machine gives the coordinates.

Flag names can be typed in any case, with one dash or two. `-RepositoryName`,
`-repositoryname` and `--repository-name` are the same flag. Repository names
and paths are not flags. Type those exactly.

The short way says the same thing. What to send, then where. The where is one
word: the repository, a slash, then the folder. No folder is the top of the
repository. Pull is the other way round.

The first word must be on this machine and the second must not be, or push
refuses and uploads nothing. That catches most swapped words, not all. When
unsure, use the three flags above.

See it first, then send it. `-Dryrun` moves no files:

```
nxrm-xfer push testdir raw-hosted/team/test -Recurse -Dryrun -UserName <account>
nxrm-xfer push testdir raw-hosted/team/test -Recurse -UserName <account>
```

One file:

```
nxrm-xfer push testdir/one.txt raw-hosted/team/test -UserName <account>
```

Leave some files out:

```
nxrm-xfer push testdir raw-hosted/team/test -Recurse -Exclude "*.log" -UserName <account>
```

Promote moves a component between repositories on the server, and the
promote accounts cannot move it back. Dry-run first, always, and read the
previewed count. `-Name` for a raw component is the full stored path,
leading slash included:

```
nxrm-xfer promote -Repository raw-dev -To raw-prod -Name /promote-test/<stamp>/hello.txt -Dryrun -UserName <stage-account>
```

Drop `-Dryrun` only when the preview shows exactly the count you expect.


## Credentials

`-UserName` (or `NXRM_XFER_USER`) takes three forms:

     a plain account          password from NXRM_XFER_PASSWORD or -Password
     op://vault/item/field    1Password, through the op CLI
     arn:aws:secretsmanager:  AWS, via OIDC / container role / instance role / env keys

The binary resolves the AWS form itself. `op://` needs the `op` CLI, and
reads from the 1Password account `op` is signed in to. With more than one
account, name it: `NXRM_XFER_OP_ACCOUNT=https://example.1password.com`.

The environment is read as a pair. If `NXRM_XFER_USER` or
`NXRM_XFER_PASSWORD` is set, both come from there and `NEXUS_USER` /
`NEXUS_PASSWORD` are not read. With neither set, the `NEXUS_*` pair is used.
The pairs never mix, so a `NEXUS_PASSWORD` exported for another tool is
never sent.

`-Password` works, and warns every time: a command line is visible in `ps`,
shell history and CI logs. Prefer the environment or a reference.

Reads with no credential go ahead anonymously and say so. A credential that
was given but does not work is exit 3, never a quiet drop to anonymous.
Writes always need one.

A `.nxrm-xfer.conf` in the working directory arrives with a git clone, so it
may not decide where your credential goes. The rules are in `docs/HOWTO.md`
section 2.


## Behind a proxy

The standard `HTTPS_PROXY` / `NO_PROXY` variables work. For a machine that
only sometimes needs a tunnel, use the setting nothing else reads:

     export NXRM_XFER_PROXY=socks5h://127.0.0.1:9080

or per run, `-Proxy socks5h://127.0.0.1:9080`. It can live in a shell profile
because only nxrm-xfer reads it. Exporting `HTTPS_PROXY` there instead sends
curl, git and every package manager down the same tunnel.

**Use `socks5h://`, not `socks5://`.** The `h` resolves names at the proxy.
Without it an internal host name is looked up on your machine, fails, and
looks like the server is down. The tool warns if it sees `socks5://`.

Precedence: `-Proxy`, then `NXRM_XFER_PROXY`, then the proxy saved on a named
server, then the standard variables. `NO_PROXY` applies in every case.


## Named servers

Add each server once. After that a name replaces the URL:

     nxrm-xfer server add work nexus.example.com -Proxy socks5h://127.0.0.1:9080 -Default
     nxrm-xfer server add proxy nexus-proxy.example.com
     nxrm-xfer server list

     nxrm-xfer pull -Server proxy some-repo/some/path
     nxrm-xfer pull some-repo/some/path              # the Default carries it

`server add` probes the address first and saves the URL that answered, so
paste a bare host name or anything from your browser. The `/nexus` context
path is found once. An address that does not answer, or answers with a server
fault, is refused. `-Force` saves it anyway, with a warning.

How a run picks its server, first match wins: `-RepoServerUrl`, `-Server
NAME`, a profile's `RepoServerUrl`, `NXRM_XFER_SERVER`, the config's
`Default`, then the built-in default. Both flags at once are refused.


## For CI: -Json

`-Json` (push, pull, find, whoami) prints one JSON document on stdout and
nothing else there. Progress and notes stay on stderr. Each document carries
`schemaVersion` (currently 1), which changes only when a stable field
changes meaning. Per-file `state` is one of `transferred`, `skipped`,
`would-transfer`, `refused`, `failed`, `errored` (find uses `found`).
Branch on the exit code; read the JSON for the detail:

     nxrm-xfer pull r/some/path -Dryrun -Json | jq -r '.files[].state'

`promote` and `tag` refuse `-Json` with exit 2. The full field list is in
`-AiHelp`.


## When something goes wrong

     nxrm-xfer -Examples           real commands, one line each
     nxrm-xfer -ExitCodes          what every exit code means
     nxrm-xfer -HowItWorks         the checksum story
     nxrm-xfer -AiHelp             the full briefing, for an agent or a person

The short version of the exit codes: 0 is success, including "everything was
already there". 3 means look at the credential. 4 means the bytes moved but
failed the check afterwards. 6 is find saying "not there".

A wrong or missing `/nexus` context path in the server URL is corrected on
the first 404 of a read, with a warning saying what to put in your config.

When Nexus does not answer, the tool says so within about 25 seconds and
names the address that did not answer. Section 10 of `docs/HOWTO.md` has the rest.

One known limit to plan for: just after an upload, a recursive pull from a
raw or yum repository can fetch fewer files than exist and still report
success, because Nexus has not finished indexing them. Run it again a minute
later, or check the count. `docs/nxrm-xfer.md` has the details under "How
lookups work".


## Working on it

What CI runs on every push to main and every pull request, so a green local
run is not a surprise later:

     gofmt -l .                    must print nothing. It exits 0 while
                                   listing files, so test for empty output
     no empty GitHub expressions   an empty one fails a workflow at load
                                   time, with no jobs and no log
     no expressions in run-block   the template engine expands them even
     comments                      inside a comment
     bash -n every run block       a run block is not syntax-checked until
                                   the job runs it
     no tracked binaries           checks what a file IS, by mime type
     go vet ./...                  silent
     staticcheck ./...             silent. Installs @latest, so a new check
                                   can turn the repo red with no code change
     golangci-lint                 pinned version; config in .golangci.yml
     govulncheck                   against the Go vulnerability database.
                                   Fix a finding by bumping the toolchain
                                   in go.mod
     go test ./... -race           the whole suite, no network needed
     coverage, gated at 60%        binary-instrumented through GOCOVERDIR,
                                   because most of package main is tested
                                   by running a built binary

To see the real coverage number yourself:

     D=$(mktemp -d); GOCOVERDIR=$D go test ./... -count=1; go tool covdata percent -i=$D


## The workflows

     ci.yml                        push to main and pull requests: the checks
                                   above, then all
                                   five binaries. Linux and Windows jobs
     action-selftest.yml           on a change to action.yml: installs the
                                   action on ubuntu, windows and macos, with
                                   and without the gh CLI
     release.yml                   on a tag vX.Y.Z: tests, builds the five
                                   binaries, attaches them to a GitHub
                                   Release, pushes the container image to
                                   ghcr.io, then installs from the release
                                   on three systems. Started by hand it
                                   tests and builds and publishes nothing

`CHANGELOG.md` says what each version shipped.
