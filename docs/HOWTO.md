# nxrm-xfer — get it, and use it

Move files to and from Nexus. One static binary, nothing to install
alongside it, and it skips anything already at the far end with a matching
checksum.

This page is the practical one: how to get the right binary, and worked
examples. `../README.md` is the five-minute overview and `nxrm-xfer.md` is the
full specification with the reasoning behind every decision.

The binary also briefs you itself, and that text is maintained with the
code rather than in a document that drifts:

```
nxrm-xfer -HowItWorks    the checksum story, for a person
nxrm-xfer -ExitCodes     what every exit code means
nxrm-xfer -AiHelp        the complete briefing, for an agent driving it
nxrm-xfer push -h        every flag for one command
```

---

## 1. Get the binary

### Which one do I need

Run this and it tells you:

```bash
echo "nxrm-xfer-$(uname -s | tr 'A-Z' 'a-z')-$(uname -m | sed 's/x86_64/amd64/;s/aarch64/arm64/')"
```

Or read it off the table:

| Your machine | File |
|---|---|
| Linux, Intel/AMD | `nxrm-xfer-linux-amd64` |
| Linux, ARM (Graviton, Ampere) | `nxrm-xfer-linux-arm64` |
| Mac, Apple Silicon (M1–M4) | `nxrm-xfer-darwin-arm64` |
| Mac, Intel | `nxrm-xfer-darwin-amd64` |
| Windows | `nxrm-xfer-windows-amd64.exe` |

On a Mac, "Apple Silicon" is anything from late 2020 onward. `uname -m`
says `arm64` for those and `x86_64` for Intel.

### Download it

Each release has the five binaries and a `SHA256SUMS` file:

```
https://github.com/mark-hubers/nxrm-xfer/releases/latest
```

### Or install it with Go

```bash
go install github.com/mark-hubers/nxrm-xfer/cmd/nxrm-xfer@latest
```

### Or run the container image

```bash
docker run --rm ghcr.io/mark-hubers/nxrm-xfer:latest -v
```

### Or build it

It needs Go and nothing else:

```bash
git clone https://github.com/mark-hubers/nxrm-xfer
cd nxrm-xfer
./build-nxrm-xfer            # this machine: ./nxrm-xfer
./build-nxrm-xfer --all      # all five, into dist/, with SHA256SUMS
```

### Check a binary somebody handed you

`--all` writes a `SHA256SUMS` file beside the binaries. If you got a binary
from somewhere else, check it against that file before you run it.

```bash
## Linux
sha256sum --ignore-missing -c SHA256SUMS

## macOS - no sha256sum, and shasum needs the file named
shasum -a 256 nxrm-xfer-darwin-arm64
grep darwin-arm64 SHA256SUMS
```

```powershell
## Windows
Get-FileHash .\nxrm-xfer-windows-amd64.exe -Algorithm SHA256
Select-String windows-amd64 .\SHA256SUMS
```

The two lines must match. If they do not, stop - do not "try again", find
out why.

### Prove it runs

```bash
nxrm-xfer -version
nxrm-xfer whoami -UserName arn:aws:secretsmanager:us-east-2:ACCOUNT:secret:team/nexus/serviceid/NAME
```

`whoami` moves nothing and proves the credential. **Run it first whenever
anything auth-shaped fails** - it separates "my password is wrong" from
"the server is not answering", which otherwise look identical.

| Exit | Means |
|---|---|
| 0 | the credential works |
| 3 | the credential was refused |
| 1 | the server could not be reached, or did not answer as a Nexus - check the URL, not the password |

---

## 2. Credentials

**Keep the password off the command line.** A command line is visible in
`ps`, in shell history, and in CI logs.

`-Password` works, and warns on every use. Use one of the forms below with
the password in the environment, or a reference, and the secret never
touches the command line.

`-UserName` (or `NXRM_XFER_USER`) takes three forms. The binary resolves the
AWS form itself; `op://` needs the `op` CLI:

| Form | Password comes from |
|---|---|
| a plain account name | `-Password`, or `NXRM_XFER_PASSWORD` |
| `op://vault/item/field` | 1Password, via the `op` CLI |
| `arn:aws:secretsmanager:…` | AWS Secrets Manager |

The AWS form finds its own credentials: environment keys → OIDC web
identity → container role (ECS/CodeBuild) → EC2 IMDSv2. On a GitHub
Actions runner with OIDC configured, that means the ARN is the only thing
your workflow needs to say.

The environment is read as a pair, first match wins:

| Set | Account and password come from |
|---|---|
| `NXRM_XFER_USER` or `NXRM_XFER_PASSWORD` | both from `NXRM_XFER_*`. `NEXUS_*` is not read |
| neither | `NEXUS_USER` and `NEXUS_PASSWORD` |

The two pairs never mix. `NXRM_XFER_USER` with only `NEXUS_PASSWORD` set
fails with exit 3, on purpose: a `NEXUS_PASSWORD` exported for some other
tool is never sent.

The account, first match wins: `-UserName`, then a `UserName` in your config
profile, then the environment pair, then a `[server NAME]` entry. The
password for a plain account still comes from the environment pair.

A `.nxrm-xfer.conf` in the **working directory** arrives with a git clone, so
it may not decide where your credential goes. Its `UserName`, `SecretKeys`,
`ShowCredentialPrefix`, `Host = auto`, `WholeRepository` and `AllRepositories`
are ignored. So is anything that chooses what a promote or tag change acts
on: `Repository`, `Group`, `Name`, `Version`, `Tag`, `Format`, `Filter` and
`To`. If it picks the server or the proxy while a credential is set, the
run stops with exit 2 and nothing is sent. Type `-RepoServerUrl` (and `-Proxy`, if it set one), or set `NXRM_XFER_CONF` to
any other config file.

Its `LocalSource` and `LocalTarget` must stay inside the directory. An
absolute path, a `..`, or a symlink that leads out stops the run with exit 2
before anything is read or sent. `LocalSource = dist` is fine. To push or
pull somewhere else, type `-LocalSource` or `-LocalTarget`.

Symlinks inside a folder are checked however the folder was named. A clone
can carry `dist/notes.txt -> ~/.ssh/id_rsa`, so push refuses a folder that
holds a link leading outside it, with exit 2 and nothing uploaded. To send
that file on purpose, push it by name: `-LocalSource path/to/file`. Pull
never writes through a link that leads outside the target, and never through
a `.part` link.

```bash
## a plain account, password from the environment
export NXRM_XFER_USER=upload-team-testing-repo
export NXRM_XFER_PASSWORD='...'
nxrm-xfer whoami

## 1Password. The last part is the FIELD, and it must be named after the
## Nexus account: the field's name is the username, its value the password.
nxrm-xfer whoami -UserName op://vault/item/field

## AWS Secrets Manager - nothing else needed
nxrm-xfer whoami -UserName arn:aws:secretsmanager:us-east-2:ACCOUNT:secret:team/nexus/serviceid/NAME

## no credential at all, for a public repository
nxrm-xfer whoami -Anonymous
```

Reads with NOTHING provided go ahead anonymously and say so on stderr. A
credential that was provided but does not work is exit 3, never a quiet drop
to anonymous, so a broken credential cannot look like a run that worked.
Writes always need one.

---

## 3. Name your servers once

Do this once per machine and every later command gets shorter:

```bash
## probe the address, discover the /nexus context path, save it as the default
nxrm-xfer server add work nexus.example.com -Proxy socks5h://127.0.0.1:9080 -Default

## the public-facing box needs no tunnel
nxrm-xfer server add proxy nexus-proxy.example.com

nxrm-xfer server list
```

From then on `-Server proxy` picks a server by name, and a command with no
server at all uses the Default - config supplies the URL, the context path
and the tunnel proxy. A session's `NXRM_XFER_PROXY` still overrides the
saved proxy, so a tunnel on an unusual port wins without editing anything.

---

## 4. Pulling files

### One file

```bash
nxrm-xfer pull \
   -RepositoryName raw-prod \
   -RepositoryPathOrFile team/build_tools/java_ant/apache-ant-1.10.15-bin.tar.gz \
   -UserName arn:aws:secretsmanager:us-east-2:ACCOUNT:secret:team/nexus/serviceid/NAME
```

Lands in the current directory. `-LocalTarget DIR` puts it elsewhere.

### A whole folder

```bash
nxrm-xfer pull \
   -RepositoryName raw-prod \
   -RepositoryPathOrFile team/build_tools/java_ant \
   -LocalTarget ./tools \
   -Recurse \
   -UserName arn:aws:secretsmanager:...
```

`-Recurse` preserves the server-side layout underneath the path.

### Only some of it

```bash
nxrm-xfer pull \
   -RepositoryName yum-prod-hosted \
   -RepositoryPathOrFile releases/8 \
   -Recurse -Exclude '*.src.rpm' -Exclude '*-debuginfo-*' \
   -LocalTarget ./rpms \
   -UserName arn:aws:secretsmanager:...
```

`-Exclude` matches the FILENAME, not the path, and takes multiple flags.

### From the public proxy, no credential

```bash
nxrm-xfer pull -Anonymous \
   -RepoServerUrl https://nexus-proxy.example.com \
   -RepositoryName SOME-PUBLIC-REPO \
   -RepositoryPathOrFile path/to/file
```

`-RepoServerUrl` overrides the default server, which is
`https://nexus.example.com/nexus`.

---

### maven2 repositories - pull works the same, and fast

maven2 pulls address files by PATH exactly like raw - the tool goes to the
content and browse endpoints directly (search cannot see curl-pushed maven2
files at all), so a single file answers in under a second and a folder
listing touches only that folder. Against a maven2 repository of your own:

```bash
nxrm-xfer find maven-releases/com/example/thing/1.4.2/thing-1.4.2.jar
nxrm-xfer pull maven-releases/com/example/thing ./m2 -Recurse
```

Run the pull twice: the second run skips every file - the checksum comes
from the server's content ETag (the file's sha1), so the skip works even
on files that were pushed with plain curl and carry no maven coordinates.

---

## 5. For CI: one JSON document instead of a table

```bash
nxrm-xfer pull maven-releases/com/example/thing ./m2 -Recurse -Json \
   | jq -r '.files[] | "\(.state)  \(.remote)"'
```

Stdout carries exactly one JSON document (`schemaVersion: 1`); progress
stays on stderr. States are a fixed vocabulary - `transferred`, `skipped`,
`would-transfer`, `refused`, `failed`, `errored` - and the exit code is
still the verdict to branch on.

---

## 6. Pushing files

### One file

```bash
nxrm-xfer push \
   -RepositoryName raw-hosted \
   -RepositoryPath ci/myteam/build-482 \
   -LocalSource ./dist/app.tar.gz \
   -UserName arn:aws:secretsmanager:us-east-2:ACCOUNT:secret:team/nexus/serviceid/upload-team-testing-repo
```

### A whole tree

```bash
nxrm-xfer push \
   -RepositoryName raw-hosted \
   -RepositoryPath ci/myteam/build-482 \
   -LocalSource ./dist \
   -Recurse -Exclude '*.tmp' -Exclude '.DS_Store' \
   -UserName arn:aws:secretsmanager:...
```

### maven2 takes NO -RepositoryPath

```bash
## coordinates come from the DIRECTORY LAYOUT under -LocalSource:
##    ./repo/com/example/thing/1.4.2/thing-1.4.2.jar
##      -> groupId com.example, artifactId thing, version 1.4.2
nxrm-xfer push \
   -RepositoryName maven-releases \
   -LocalSource ./repo \
   -Recurse \
   -UserName arn:aws:secretsmanager:...
```

Passing `-RepositoryPath` to a maven2 repository is **refused**, not
ignored. A prefix would be folded into the groupId and you would get
`ci.myteam.com.example` instead of `com.example`.

### See what it would do first

```bash
nxrm-xfer push ... -Dryrun
```

`-Dryrun` is a full preflight - it authenticates, resolves the repository,
and compares checksums. Only the transfer itself is skipped. So a green
dry run means the credential, the repository name and the paths are all
real.

---

## 7. Finding things

```bash
## does this exact file exist?
nxrm-xfer find -RepositoryName raw-prod \
   -Path team/build_tools/java_ant/apache-ant-1.10.15-bin.tar.gz \
   -UserName arn:aws:secretsmanager:...

## anything matching, anywhere below a path
nxrm-xfer find -RepositoryName yum-prod-hosted \
   -Path releases -Pattern '*.rpm' \
   -UserName arn:aws:secretsmanager:...
```

`find` answers with its exit code: **0 is yes, 6 is a definite no**, and
anything else means it could not tell. That distinction matters in a
script - `6` is an answer, `1` is a failure to get one.

```bash
if nxrm-xfer find -RepositoryName R -Path P -UserName ...; then
   echo "already published, nothing to do"
elif [ $? -eq 6 ]; then
   echo "not there - publishing"
else
   echo "could not tell - NOT publishing" >&2; exit 1
fi
```

`-Pattern` matches filenames and implies `-Recurse`. Note it walks the
repository listing, so on a large repository a recursive find is not fast.

---

## 8. Why it skips things, and why that matters

Before moving anything, it compares checksums at both ends - the strongest
algorithm both sides share: sha256, then sha1 (what a maven2 content ETag
carries), then md5. Matching means the file is already
there and it is skipped. **Exit 0 including "everything was already
there"** is the normal, successful outcome of a re-run.

This is not just a speed optimisation. Nexus records when a file was last
**pushed**, not when it last **changed**. Re-uploading identical bytes
every night makes every artifact look like it changed last night, and
destroys your ability to answer "when did this actually change?" during an
incident.

After an upload it reads the server's checksum back. If the bytes did not
survive, you get exit 4 rather than a false success.

Downloads write to a `.part` file and rename only after verification, so a
partial file never lands under the real name. With no checksum offered the
reported size is checked; with neither, the file is kept and reported as
unverified.

---

## 9. Running it in CI

```yaml
jobs:
   publish:
      runs-on: ubuntu-latest
      permissions:
         id-token: write        ## for the AWS OIDC role
         contents: read
      steps:
         - uses: actions/checkout@v4
         - uses: aws-actions/configure-aws-credentials@v4
           with:
              role-to-assume: arn:aws:iam::ACCOUNT:role/YOUR-OIDC-ROLE
              aws-region: us-east-2

         ## The install action needs a published release, and there is none
         ## yet. Until then, build it in the job instead: see "Build it".
         - uses: mark-hubers/nxrm-xfer@v1

         ## prove the credential BEFORE doing work - it fails in one second
         ## instead of halfway through an upload
         - run: nxrm-xfer whoami -UserName "$NEXUS_ACCOUNT"
           env:
              NEXUS_ACCOUNT: arn:aws:secretsmanager:us-east-2:ACCOUNT:secret:team/nexus/serviceid/NAME

         - run: |
              nxrm-xfer push \
                 -RepositoryName raw-hosted \
                 -RepositoryPath ci/${{ github.repository }}/${{ github.run_id }} \
                 -LocalSource ./dist -Recurse \
                 -UserName "$NEXUS_ACCOUNT"
           env:
              NEXUS_ACCOUNT: arn:aws:secretsmanager:us-east-2:ACCOUNT:secret:team/nexus/serviceid/NAME
```

In GitHub Actions the result table is appended to the job summary and
failures become `::error::` annotations automatically. Retries add roughly
25–50 seconds at the default settings - budget CI timeouts accordingly, or
set `-Retry 1` to disable retrying. A connect gives up after 10 seconds. One
that gets no answer is tried twice, about 25 seconds in all, because a
network that cannot get there does not start working between retries. A
refused connection, which is what a restarting server gives, keeps the full
schedule. A host name that does not exist fails at once. A retry that never
connected prints a `-WARN-` line naming the address, at most one every 10
seconds, and none under `-Quiet`.

Known limit: a SOCKS proxy that accepts the connection and then stops
answering can hang until Ctrl-C. An HTTP proxy that does the same is cut off
after a minute.

---

## 10. When something goes wrong

**Run `whoami` first.** Always. It takes a second when Nexus answers, and it
splits the problem in half. When Nexus does not answer, it says so within
about 25 seconds and names the address that did not answer. Through a SOCKS
tunnel, "the proxy at ... could not reach ..." means the tunnel is up and its
far end cannot get there.

| Symptom | Look at |
|---|---|
| exit 3 | the credential. `whoami` says the same thing faster |
| exit 1 on every command | the URL. Is the `/nexus` context path right? |
| exit 2 with nothing transferred | push: an empty source, or everything excluded. pull: everything excluded |
| exit 1 from `pull` | also a path with nothing there. Check the path, or add `-Recurse` for a folder |
| exit 4 | bytes moved, then failed the check: checksum different, or size wrong when there is no checksum. Do not retry blindly |
| exit 6 from `find` | not found by search, the content endpoint or the assets API. A partly caught-up index can still mislead - see below |
| a 404 on `promote` or `tag` | should not happen for the context path: both preview before mutating, a preview is a read, and the correction fires on reads - no warm-up needed. A real 404 here means the thing genuinely is not where the filter points |

### The one case where "not there" can be wrong

On raw and yum, `find`, the `pull` listing and the `push` skip-check ask
Nexus's asset **search** index first. (maven2 never uses search; see
section 4.) When that finds NOTHING they try the routes that do
not depend on the index - the content endpoint for a single file, the browse
tree for a folder, then the plain assets API, which is served from the
repository's own records. A search that returns SOME of the files is trusted
as it stands, so a partly caught-up index can still make `-Recurse` miss
files.

An empty index is the case this covers. It matters most on **proxy**
repositories, whose index can lag behind what they serve. There, treat a
surprising exit 6 as a question rather than as proof of absence:

```bash
nxrm-xfer find -RepositoryName REPO -Path PATH -Debug2 -UserName ...
```

`-Debug2` prints the search request and what came back. An empty result for
a file the repository serves is the index, not the repository.

If the browser shows the file and `find` does not, the index returned
SOMETHING for the prefix, just not everything. The fallback only runs on a
fully empty answer, because that is the only state it can detect. `-Debug1`
prints which stage answered.

More detail:

```bash
nxrm-xfer <command> -Debug1     ## what it is doing
nxrm-xfer <command> -Debug2     ## plus HTTP detail
```

The debug output never contains the password. It shows a hash prefix and a
length, which answers "is this the same secret as last time" without ever
answering "what is it".

---

## 11. Big files, and how you know it is still working

There is **no time limit on a transfer.** A 4 GB artifact over a slow VPN may
take as long as it takes. What is bounded is *silence*: if no bytes move for
`-StallTimeout` (default 2 minutes) the transfer fails and says so.

Every `-ProgressEvery` (default 1 minute) a line goes to **stderr**:

```
   pulling artifact.bin: 412 MB of 2.10 GB (19%), 14.0 MB/s, 1m0s elapsed
```

Plain lines, never a spinner, so Jenkins and Actions logs stay readable - and
the line keeps alive a CI job that is killed for producing no output.
`stdout` carries only the result table, so parsing it stays safe.

`-Quiet` silences the line and **keeps** the stall detection: silence is a
display choice, hanging forever is not.

### Memory

Transfers stream, so a build agent with far less free memory than the
artifact is fine, and `-Concurrency` multiplies streams rather than held
bytes. `hugefile_test.go` checks it: peak memory must stay under a tenth of
the file size. Run it yourself:

```bash
NXRM_HUGE_TEST=1 NXRM_HUGE_GB=4 go test -run TestHuge -timeout 40m -v .
```

## 12. Through a proxy

Standard environment variables, honoured with no flag and no configuration:

```bash
export HTTPS_PROXY=http://proxy.example:3128
export NO_PROXY=localhost,127.0.0.1        ## hosts to reach directly
nxrm-xfer pull ...
```

A `socks5h://` URL works too, which is how you reach an internal Nexus from
a machine outside the network - an SSH SOCKS tunnel (`ssh -D`) is one way.
Use `socks5h`, not `socks5`: the `h` resolves the hostname at the proxy, and
an internal hostname will not resolve on the outside machine.

TLS is unaffected - the real hostname is still used, so certificates
validate normally. There is no insecure-skip flag.

---

## 13. Defaults worth knowing

| Flag | Default |
|---|---|
| `-RepoServerUrl` | `https://nexus.example.com/nexus` |
| `-LocalTarget` | the current directory |
| `-Concurrency` | 1 (maximum 32) |
| `-Retry` | 4 attempts; `1` disables retrying |
| `-ProgressEvery` | 1m; `0` turns the progress line off |
| `-StallTimeout` | 2m of no bytes; `0` waits forever |

A `.nxrm-xfer.conf` file can hold defaults so they stay off the command
line. It is looked for at `NXRM_XFER_CONF`, then the current directory,
then your home directory. A `Password` key in it is **refused**, not
ignored.

Ctrl-C stops cleanly, including in the middle of a retry wait.
