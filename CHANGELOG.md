# Changelog

All notable changes to nxrm-xfer. The format follows Keep a Changelog;
versions are semver. Entries are distilled from each release's annotated
tag message plus the commit history behind it - a few carry detail the tag
did not spell out, and the code is the arbiter there. For what a release
SAID about itself, the tag message is the record: read it with
`git tag -l --format='%(contents)' vX.Y.Z`.

The Unreleased section is what has landed on `main` since the last tag.

## [Unreleased]

## [1.3.2] - 2026-12-12

### Changed
- A time typed with no unit, such as `-IndexWait 5`, is refused with the
  reason: it needs a unit, `5s` or `5m`. It said only "parse error". The
  help for each time flag names the unit.
- The README opens with why the tool was written: a nightly build that
  changed nothing should not give every file in Nexus a new date. It names
  the limit: a build that stamps the time inside the binary makes a
  different file every run.
- The README then says what the tool does: folder trees in both
  directions, what is checked, and how that compares with curl.
- The README says what the tool is not for, and that `promote` and `tag`
  need Nexus Repository Pro.
- The README and the reference describe a known limit: just after an
  upload, a recursive pull from raw or yum can fetch fewer files than exist
  and report success.

## [1.3.1] - 2026-12-10

### Added
- A container image for linux/amd64 and linux/arm64, pushed to
  `ghcr.io/mark-hubers/nxrm-xfer` on each release.

### Fixed
- A build made with `go install` reported its version as `dev (unknown)`.
  It now reports the module version, such as `v1.3.1 (go install)`.
- The container image reported its build date as `unknown`.

## [1.3.0] - 2026-12-10

The first release published from this repository, and the first tag in it.
Earlier versions are listed below for the record and have no tag here.

### Added
- Release binaries. A tag builds the five binaries and `SHA256SUMS` and
  attaches them to a GitHub Release.
- **A short way to push: `push LOCAL REPO/PATH`.** What to send, then where,
  like `pull REPO/PATH LOCAL` the other way round. `push LOCAL REPO` puts
  the files at the top of the repository. The first word must be on this
  machine and the second must not be, or it is refused with exit 2 and
  nothing is uploaded. The three flags still work and mean the same.
- **Flag names take any case, with one dash or two.** `-RepositoryName`,
  `-repositoryname` and `--repository-name` are the same flag. Existing
  scripts are unchanged. Repository names and paths are still exact.
- `push -h`, `pull -h` and `find -h` start with how to call the command.
- `-v` and `--version` are listed in the help, and point at `-CheckUpdate`.
- More push examples in `-Examples` and the README: a dry run next to the
  real push, one file, and `-Exclude`.

### Changed
- The source is laid out the usual Go way: the command in `cmd/nxrm-xfer`,
  the documents in `docs/`. Build with `./build-nxrm-xfer`, or
  `go install github.com/mark-hubers/nxrm-xfer/cmd/nxrm-xfer@latest`.
- The push help says what `-RepositoryPath` is: the folder inside the
  repository. A folder sends what is in it and its own name is not added.
- Nothing after a bare `--` is read as a flag. Before, a word after it
  could still switch a flag such as `-Dryrun` off.

### Fixed
- **maven2 pulls downloaded every file every time.** Nexus 3.97.2 sends the
  MD5 of the bytes as the content ETag. Only a SHA1 ETag was read, so there
  was no checksum to compare. Both are read now, and an unchanged file is
  skipped again.
- A request retried after a dropped connection lost its `Accept` header.
- A SOCKS proxy with no warning callback set could panic.
- A repository name with a character that needs escaping broke the maven2
  content and browse addresses.
- An IP address in `NO_PROXY` was matched as a host name suffix.
- A refused tag or staging call now reports the server's own reason, the
  way every other request does.
- An upload the server answered with 204 before the whole file was sent was
  counted as sent. It now fails and says so.
- `server add` refuses a proxy or user name with a control character in it.
- `server list` no longer prints a password that is part of a proxy address.
- An AWS region is checked before it is put in a host name.
- The container credential address must start with a slash, so it cannot
  point at another host.

### Security
- Built with Go 1.27.5. Go 1.27.2 has two known vulnerabilities the tool's
  code can reach, GO-2026-6859 in net/http and GO-2026-6809 in crypto/x509.
- The Dockerfile builds with Go 1.27.5 too. It named `golang:1.25`, and
  that image does not follow the toolchain line in `go.mod`.

## [1.2.3] - 2026-12-09

Released as 1.3.0. See that section.

## [1.2.2] - 2026-10-17

### Fixed
- **A server that never answers looked like a hang.** The connection had no
  time limit, so each attempt waited out the system's own, 75 seconds on
  macOS, and nothing printed until the end. On a Mac with no route to Nexus,
  `-SelfUpdate` sat silent for over six minutes. A connect now gives up
  after 10 seconds, and one that gets no answer is tried twice instead of
  four times. A refused connection, which is what a restarting server
  gives, keeps the full schedule. A `-WARN-` line names the address that
  did not answer, at most one every 10 seconds and none under `-Quiet`,
  and the final error says what to check. Measured on that Mac: `whoami`
  fails in 24 seconds and `-CheckUpdate` in 23.
- **A SOCKS tunnel whose far end cannot connect was an unknown error.** An
  `ssh -D` tunnel closes without a reply, and that printed as a bare `EOF`
  after the whole retry schedule, run twice when finding files. It is now
  named as the proxy's problem and tried twice.
- A host name that does not exist fails at once instead of running the
  whole retry schedule.
- Finding or listing files no longer spends a second full retry budget
  when the server cannot be reached at all. `-SelfUpdate` did, which
  doubled its wait.
- **A refused credential on a maven2 repository exited 1, not 3.** The
  direct content and browse lookups skipped the rule every other request
  follows, so a wrong password read as "something unexpected".
- maven2 file dates in the table are shown in local time, like every other
  format. The content endpoint dates a file the HTTP way, and that string
  was printed cut short. `-Json` now gives the same date format whichever
  route found the file.

### Changed
- The docs and the built-in help describe the tool as it is now, without
  its history. `-AiHelp` is reorganised into labelled sections, `-h` warns
  that promote and tag change the server, and wording that promised more
  than the code does was corrected against the code.

## [1.2.1] - 2026-10-15

### Fixed
- **`-SelfUpdate` and `-CheckUpdate` could not see a promoted release.**
  They read `raw-dev`, and a promote moves the release out of
  dev. On 1.2.0, `-CheckUpdate` reported v1.1.1 as newest. They now read the
  prod group, `raw-group-prod`. From 1.2.0 or older, update once with
  `NXRM_XFER_UPDATE_REPO=raw-group-prod nxrm-xfer -SelfUpdate`.
- **A working-directory config could confirm a whole-repository promote or
  tag change.** `WholeRepository = true` in a cloned `.nxrm-xfer.conf` let
  `promote -Repository src -To dest`, with no other filter, move every
  component. Those confirmations exist to be typed. They are now ignored
  from a working-directory config, with a warning.
- **A working-directory config could choose what a promote or tag change
  acts on.** `Repository`, `Version` and `To` in a cloned `.nxrm-xfer.conf`
  filled in a `promote` the operator typed with no scope, and it moved. The
  scope keys (`Repository`, `Group`, `Name`, `Version`, `Tag`, `Format`,
  `Filter`, `To`) are now ignored there, with a warning. Push, pull and find
  settings such as `RepositoryName` still apply.
- **A working-directory config could choose what a push uploads or where a
  pull writes.** `LocalSource = ~/.ssh` in a cloned `.nxrm-xfer.conf` made a
  plain `push` upload it, with exit 0. `LocalSource` and `LocalTarget` from
  that file must now stay inside the directory. An absolute path, a `..`, or
  a symlink that leads out is refused with exit 2 before anything is read
  or sent.
- **A symlink in a pushed folder uploaded what it pointed at.** A clone with
  `dist/notes.txt -> ~/.ssh/id_rsa` sent the key on `push -LocalSource dist`,
  typed or from a config, with exit 0. Push now refuses a folder that holds
  a link leading outside it, with exit 2 and nothing uploaded. Links that
  stay inside still work.
- **A `.part` symlink redirected a pull's write.** With
  `thing.jar.part -> ~/.zshrc` in the target, the download overwrote
  `~/.zshrc`. The `.part` file is now created only after removing that name,
  with `O_EXCL`, so it is never written through a link.
- **`-Filter` could silently replace a typed selector.** `-Repository src
  -Filter repository=other` searched `other`, on promote and tag, and a
  `Filter` line in a config file could do the same. A `-Filter` for a key
  that has its own flag is now refused with exit 2, before anything is sent.
- The documented server order was wrong. A profile's `RepoServerUrl`, or its
  `Server`, comes before `NXRM_XFER_SERVER`. The docs and `-AiHelp` now say so.
  A profile `RepoServerUrl` that named the built-in server lost to
  `NXRM_XFER_SERVER`. It no longer does.
- A working-directory config with a scope key the command lacks, such as
  `To` on `tag`, stopped the run with "not a known option". It is now ignored
  with the same warning as the other scope keys.
- A working-directory config could turn on `ShowCredentialPrefix` and print
  part of the operator's password, or set `SecretKeys` to swap the secret's
  fields so the password became the printed username. Both are now ignored
  there, with a warning.
- Self-update downloads are retried like every other request.
- A build with no compiled-in server and nothing configured now exits 2 with
  what to set, instead of a URL error.
- `promote-release.yml` signs in with the account that can move out of dev,
  runs the promote with `-Verify`, and fails the run when the credential is
  missing instead of finishing green having promoted nothing.
- Docs: the GitHub Action is marked not usable from other repositories yet,
  and why. Download links point at the prod group. The CI status of promote
  and tag is current. The HOWTO install checks `SHA256SUMS`, and its
  1Password example names the field that holds the account.
- Built with Go 1.27.2. Go 1.25.13, which built 1.2.0, has 9 known
  vulnerabilities in crypto/tls, net/http and net/textproto that this tool
  reaches, and the 1.25 line gets no more fixes.

## [1.2.0] - 2026-10-02

### Added
- Every request now carries a real User-Agent naming the tool, its
  version, and where the transfer came from:
  `nxrm-xfer/1.1.1 (linux/amd64; origin=build; agent=coral-nightly;
  repo=team/Nightly_builds/Coral; run=4471)`.
  Until now every request this tool made was logged by Nexus as
  `Go-http-client/2.0`, indistinguishable from any other Go program on
  the network.

  The User-Agent was chosen over a custom header for one reason: Nexus
  already logs it verbatim in `request.log`, and those logs already
  rotate into S3. It is provenance that is readable today, with no
  server change, no new log file and no new service. GitHub Actions and
  Jenkins are detected specifically; anything else setting CI reports
  `origin=build` without job detail. Values are sanitised so a branch
  name cannot forge a field - measured: `fix(push); origin=user` as a
  job name would otherwise put the literal text `origin=user` on a line
  whose origin is `build`.

  Applied at the Transport, not at the six places that build requests,
  so a seventh cannot be added without it.

- `-Agent LABEL`, a free label naming the machine or job, carried in the
  User-Agent as `agent=`. It is the one field the tool cannot work out
  for itself: a hostname says `ip-10-240-75-167`, an agent label says
  `fleet-arm64-pool`. Settable three ways - the flag, `NXRM_XFER_AGENT`,
  or an `Agent` key in `.nxrm-xfer.conf` - with the flag winning.
- A starter `.nxrm-xfer.conf` is written to the home directory the first
  time the tool runs with no config anywhere. Every SETTING in it is
  commented out, so it changes nothing until one is edited. Four guards: home only (never
  the working directory, where a dotfile would land in a git repo and get
  committed), never in CI, only with a person present, and best-effort so
  a read-only home cannot fail a transfer. An existing file is never
  touched, and `O_EXCL` means two concurrent runs cannot race.

- `-Host off|auto|LABEL` decides what is said about this machine, and the
  default is **off everywhere, including CI**. `auto` sends the real
  hostname; a literal sends that text, for a box you want named your way.
  Also `NXRM_XFER_HOST`, or a `Host` key in `.nxrm-xfer.conf` - except
  `Host = auto`, which is IGNORED with a warning from a config in the
  working directory (the run goes on), because that file arrives with a git
  clone and would turn on hostname reporting for everyone who checks the
  repository out.

- **A TLS certificate warning on every run.** When the served certificate
  expires within `-CertWarnDays` (default 10; 0 disables; also
  `NXRM_XFER_CERT_WARN_DAYS` or a `CertWarnDays` config key), one line
  naming the host and the date goes to stderr, once per run, never
  failing the transfer. A renewed certificate once sat undeployed for
  sixteen days while the scheduled check that would have caught it had no
  audience; this tool has one.
- `whoami` prints the server version from its `Server` header, read off
  a response already made: no extra request, no privilege. A reverse
  proxy that replaces the header is reported as "fronted by" rather than
  printed as a Nexus version - the public proxy answers `nginx/1.30.4`.
  `-Json` carries `serverVersion` only when it is Nexus's own, and
  `serverHeader` raw. Measured: the internal server is
  `Nexus/3.83.1-03 (PRO)`.
- The User-Agent carries `id=`, six random characters per invocation, so
  one run's requests can be grouped in the server log.
- `NXRM_XFER_USER` and `NXRM_XFER_PASSWORD`, named after the tool like
  every other variable it reads. They are read as a pair, ahead of
  `NEXUS_USER` / `NEXUS_PASSWORD`: if either is set, both come from there
  and `NEXUS_*` is not read. With neither set, `NEXUS_*` works as before.
  The pairs never mix. Other Nexus tools read `NEXUS_PASSWORD` too, so
  `NXRM_XFER_USER` beside a stray one fails with exit 3 instead of sending
  the wrong secret. Flags still beat both, and a `[server NAME]` entry's
  `UserName` now steps aside for either env account name.

### Changed
- **The local OS login is no longer sent.** Its justification was that six
  build agents share one upload account - but the local user is `jenkins`
  on all six, so it could not tell them apart. Where it DID discriminate
  was a person's laptop, where it is their name and the Nexus account has
  already said who they are. Checked against curl, Maven, Docker, kubectl,
  npm, pip, the AWS CLI and Terraform: every one sends tool, version and
  platform, and none sends a hostname or a login.
- **A `[default]` section in `.nxrm-xfer.conf` now applies with no
  `-Profile`.** It never did: `applyProfile` returned immediately when no
  profile was named, so the section was inert - including in the file this
  tool writes into your home directory - while `-h`, `-AiHelp` and two
  documents all said an `Agent` key there would work.

### Fixed
- The promote and tag preview printed a raw component's folder twice:
  `/a/v1.2.0//a/v1.2.0/README.md`. A raw name is already the full path,
  so the group is no longer put in front of it.
- `-AiHelp` said promote and tag had never gone green in CI. The live
  test now runs tag create, apply, a promote with `-Verify`, and delete
  against the internal Nexus, and passes.
- **A `.nxrm-xfer.conf` in the working directory could send your
  credential to a server it chose.** That file arrives with a git clone.
  Through `[servers] Default` (already in 1.1.1), a `[default]` or
  `-Profile` RepoServerUrl or Server, or a `-Server` / `NXRM_XFER_SERVER`
  naming one of its entries, the operator's `NEXUS_USER` and
  `NEXUS_PASSWORD` went to that server. Now its `UserName` is ignored with
  a warning, and if it chose the server or proxy while a credential is set
  the run stops with exit 2 before anything is sent. It is the same file
  however `NXRM_XFER_CONF` spells it: `./`, a full path, a symlink or
  another letter case. Standing in your home directory, your own config is
  still yours. Type `-RepoServerUrl`, or point `NXRM_XFER_CONF` at any other
  config file, to take the choice back. Reads with no
  credential still use its server.
- **`promote -Verify` passed a move that lost components.** One component
  arriving counted as the whole move. It now requires every match gone from
  the source and each one, by coordinates, present in the destination. The
  destination is read before the move: a component whose coordinates were
  already there cannot be confirmed, and fails `-Verify` rather than passing
  on the earlier copy. The failure says which check failed and how many.
- **A download whose connection dropped partway was not retried.** Only the
  request was retried, never the body. It now starts again from byte zero.
  Request failures and cuts share one budget: `-Retry N` is at most N
  requests. A stall or a local write failure is not retried.
- `pull -Recurse` refused an asset path that climbs out of `-LocalTarget`
  but accepted one that names it, such as `area/.`, and wrote the asset as
  the target itself. Refused now.
- Help text that promised more than the code does: `-DisableChecksum` does
  not skip the post-download check; exit 4 means a checksum came back
  different, not "could not confirm"; the assets-API fallback runs only when
  search finds nothing; `-ExitCodes` now lists every exit 2 case.
- The "password but no account" error named the variable already set when
  `NXRM_XFER_PASSWORD` met `NEXUS_USER`. It now says the account must be in
  the same pair as the password.
- **`-SelfUpdate -Dryrun` replaced the running binary.** `dryRun` appeared
  nowhere in `selfupdate.go`, so the documented "change nothing" /
  "touch nothing" flag was accepted and ignored on the one command that
  overwrites an executable. Measured against a mock server: the binary on
  disk was replaced and the command exited 0. A dry run is now the
  read-only check, and says so.
- **A `.nxrm-xfer.conf` in the working directory could redirect the server
  AND supply the credential.** Measured with a live listener, which
  received a usable Basic credential from a `whoami` run with no `-Server`
  and no `-RepoServerUrl`. The credential is now never taken from such a
  file, and the redirection is announced on stderr - which survives
  `-Quiet` and `-Json`, unlike the existing "server :" line.
- **A redirect to a different authority carried the credential and the
  provenance.** Go decides whether to keep `Authorization` across a
  redirect by comparing HOSTNAMES ONLY, while this repository's `SameHost`
  counts the port - deliberately, and says why. The two disagreed and the
  redirect path was where it showed: measured with two listeners, the
  second received a live credential and the full build/job/run/agent
  string. The Transport is now authority-aware.
- **Truncation silently dropped the last field of the User-Agent.** `run`
  is rendered last, the old code cut the string at the cap and re-appended
  `)`, so `run=4471` vanished from a realistic Jenkins shape while the
  result stayed syntactically perfect. It now shortens the LONGEST value
  and marks what it cut with `~`. The per-field 64-character clip is
  marked the same way; it was silent too.
- **A proxy password reached ordinary diagnostic output.** An
  authenticated proxy is written `socks5h://user:pass@host:1080`, and this
  tool printed it whole in two places: the `-Debug1` settings dump, and -
  with NO debug flag at all - the "socks5 resolves DNS locally" warning.
  A malformed proxy URL leaked through the error message too. Measured
  with a sentinel password in `NXRM_XFER_PROXY`, found in the stderr of an
  ordinary `whoami -Anonymous` run. Whoever can read a log is often not
  whoever can read the environment.
  The password now follows the same rule as every other secret here:
  masked by default, and only the guarded 3-character prefix when
  `-ShowCredentialPrefix` is typed. Scheme, username, host and port all
  survive, so a broken proxy stays diagnosable.
- `SetProxy` now reaches the real Transport THROUGH the new User-Agent
  wrapper. It configures the proxy by type-asserting to
  `*http.Transport` and silently does nothing when that fails, which is
  correct for a caller's own Transport and catastrophic for ours:
  without the unwrap, `NXRM_XFER_PROXY` would be accepted, reported as
  configured, and ignored. Pinned by a test proven red against a bare
  assertion.

## [1.1.1] - 2026-09-03

The maven2 release. The full-repository walk Mark caught live is not
just fixed but structurally impossible, and the fix runs as a timed
tripwire on Linux AND Windows fleet machines in every live-test
dispatch. A pre-release review of the whole candidate (build-and-run,
file:line cites demanded) returned one finding; it is fixed below.

### Fixed
- `server default NAME` and `server remove NAME` now fold case like
  every other server-name path. Found by the pre-release review running
  the binary: `server default WORK` exited 2 while `-Server WORK`,
  `NXRM_XFER_SERVER` and a hand-edited `[Server Work]` header all
  matched - a bug and a false `-AiHelp` claim at once. Pinned by a
  lifecycle subtest that types both names in capitals, proven red
  against the old code.
- maven2 repositories no longer trigger a full-repository walk - the bad
  stall Mark caught live on a maven2 repo. Root cause, measured: on
  maven2, search `group` is the maven groupId (not the path), so the
  narrowed query matched nothing and fell back to paging EVERY asset;
  worse, curl-pushed files carry no coordinates at all ("maven2": {}),
  making them invisible to every search spelling. find and pull now go
  DIRECT on maven2: one HEAD answers a single file authoritatively
  (0.4s where it stalled for minutes), and listings crawl the
  path-scoped browse endpoint (2.3s for a folder that used to walk the
  world). Checksums come from the content ETag - the sha1 - so the skip
  works on these files for the first time: measured, a 10 MB re-pull
  moved 0 bytes. sha1 joins the compare order between sha256 and md5.
  The full-repo walk can NEVER run on maven2, pinned by a fake that
  counts search hits and demands zero.
- The main help now mentions -CheckUpdate and -SelfUpdate - the update
  commands were absent from usage entirely.
- The browse crawl and the content HEAD back EVERY format now, not just
  maven2: when the search index answers empty, they get their chance
  before any full-repository walk - so the yum empty-index case (94
  served files, invisible to search) recovers scoped to the asked-for
  path instead of by paging the world. Mark's "works both ways" call.
- The crawl's per-file HEADs run concurrently (bounded at eight).
  Measured on the real nightly tree - 391 directories, 1,666 files,
  through a tunnel: 7m26s serial became 54.6s.
- Three href-decoding findings from an outside review of the crawl, all
  verified by its probes, all fixed and pinned: HTML entities are
  unescaped (a file named foo&bar.jar was silently dropped),
  percent-encoded hrefs decode properly (a %2F directory link broke the
  descent; %20 leaked into local filenames), and outgoing content/browse
  URLs percent-escape their segments - so a file with a SPACE in its
  name works end to end.
- Four hostile-page findings from an outside review of the crawl, all
  verified by its own probes, all fixed and pinned: an absolute
  same-repo link cannot pull the crawl outside its root; a "./"
  self-link terminates instead of running to the crawl cap; a listing
  over 8 MiB refuses loudly instead of parsing truncated; and a failed
  repository-format lookup is said out loud, survivable because the
  browse rescue now covers it.

### Added
- Two live anti-walk legs in nexus-live-test: maven2-direct-linux and
  maven2-direct-windows run against the real maven2 fixture with
  time ceilings (a single find over 120s or a folder pull over 180s
  FAILS the leg) and assert -Debug1 shows the browse-endpoint crawl and
  never the full repository walk. Measured on the fleet: single find
  0.2s on Windows. The Windows leg runs a binary cross-compiled on the
  linux leg and handed over as an artifact, because actions/setup-go
  cannot run on the fleet Windows image.

## [1.1.0] - 2026-09-03

The tool is whole: every command proven live against the real server,
every capability it set out to have, and a full release-readiness review
answered with zero open findings. First minor bump on Mark's word.

### Added
- Named servers. `nxrm-xfer server add NAME URL` probes the address live
  and saves the URL that actually answered - context path discovered,
  never guessed - then `-Server NAME` (or the config's Default, or
  `NXRM_XFER_SERVER`) uses it. Entries may carry a Proxy and a UserName
  reference; a Password key is refused, as everywhere. The proxy chain
  gains one slot: `-Proxy`, then `NXRM_XFER_PROXY`, then the server
  entry's proxy, then the standard variables - the environment beats the
  config on purpose. `server list / default / remove` manage the file
  without reformatting a byte of it.
- The named-servers config survived two adversarial reviews (both executing rather than reading): seven verified findings,
  all fixed and pinned - config injection via -Force refused, a
  profile-fed URL yields to a typed -Server, bare and duplicate sections
  fail loudly, an HTTP 500 is not saved as a verified server, a
  user:password@ URL is refused before the probe, section names are
  case-insensitive, and config writes are atomic.
- -AiHelp now says out loud that NEXUS is case-sensitive - repository
  names, paths and file names must match the server's spelling exactly -
  while the tool's own -Server and -Profile names deliberately are not.
- The compiled-in default server is now an ldflags variable: an
  organisation can point its builds at its own Nexus, and a public build
  can have no default at all.
- Every `-Json` document carries `schemaVersion` (currently 1). It bumps
  only when a stable field changes meaning or goes away; new optional
  fields are not a bump.
- `-AiHelp` grew a safe/unsafe command matrix, an explicit
  human-approval-before-mutation rule, a stable-vs-informational field
  list for `-Json`, the intended jq parse path, and a `-DisableChecksum`
  mention. The promote/tag proof text now speaks per verb throughout,
  removing an internal contradiction. All from a fresh outside review
  that rated the contract 9.3/10 and tested v1.0.8 live.

### Changed
- Every command is now proven live - the last caveat is closed. `tag
  apply` and `unapply` ran against the real internal Nexus on 2026-09-03
  and were verified by reading the components API (the repository's own
  records): the tag named on the component after apply, gone after
  unapply. The earlier HTTP 403s were a role carrying `nx-tags-delete`
  but neither `nx-tags-associate` nor `nx-tags-disassociate` - Nexus
  keeps those as three separate privileges. `-AiHelp` updated to match.

### Fixed
- A push under `-DisableChecksum` to a server that accepts the upload
  without reading the body reported success in total silence - zero
  bytes stored, nothing said. The existence read-back now runs even with
  checksums disabled (existence needs no checksums), so an unconfirmable
  push says so out loud. Found by the release-readiness review, which
  built exactly that server.
- A `NO_PROXY` entry written as an IPv6 literal (`[::1]`, `[::1]:443`,
  `::1`) was silently dropped - split at the first colon, it could never
  match, and the request was proxied anyway. Same review, measured
  against the standard library side by side.
- `-CheckUpdate`'s documented exit contract was wrong in `-AiHelp` and
  the README: "always exit 0" is true of the ANSWER (update or not),
  never of a failure to get one - the tool's own test asserts a broken
  update source errors. The docs now say what the code always did.
- The README no longer claims tag apply/unapply are refused 403 (proven
  live 2026-09-03), and its download examples name v1.0.8 - the older
  releases were purged this morning and the previous example 404'd.
- A renamed copy of the binary speaks its own name: `-Examples` and the
  `-CheckUpdate` hint print the file's actual name instead of the
  canonical one, so their commands paste and run whatever the download
  was renamed to. Self-update was always rename-safe (assets picked by
  platform, the running file replaced in place); now the output side is
  too, and `-AiHelp` says so.
- `AssetPathFor` refuses a `..` segment typed into the repository path
  (a server URL carrying `/../` is never what anyone meant) and refuses
  `.`, `..` or a bare root as the file name - so no `..` can reach the
  server path from ANY source. Probed by a second outside review;
  neither shape was reachable from a real directory walk.
- `-CheckUpdate` and `-SelfUpdate` get the same anonymous-read default as
  pull, find and whoami. v1.0.7 and v1.0.8 exit 3 without a credential -
  found live during the published-to-published proof, and exactly wrong
  for the credential-less cron the commands exist for (`-Anonymous` works
  as the workaround on those versions).

## [1.0.8] - 2026-09-02

### Security
- Release binaries are built on Go 1.25.13 - measured with `go version` on
  the released binary, not assumed from the directive. The `toolchain`
  line in go.mod is what CI and the release build obey; locally it is a
  FLOOR, so a newer installed Go still builds dev binaries.
  CI's new govulncheck gate failed its very first run: 18 reachable
  standard-library vulnerabilities in the 1.25.5 toolchain every earlier
  release was built with (net/url query parsing, crypto/tls under every
  HTTP call), fixed across 1.25.6-1.25.13. The gate now holds every
  future release to a clean scan.

### Added
- `-AiHelp` operating contract for AI agents: agent-safe operating order, a
  MUST / SHOULD NOT contract, "if a command fails, do this next" decision
  guidance, and the mistakes agents commonly make. WRITE / SERVER MUTATION
  markers on every command that changes the server.
- A real promote example in `-Examples` and the README, from the live
  dev-to-prod raw promotion.
- Fuzz tests for `NormaliseAssetPath` and `AssetPathFor`, with the seeds
  pinned so they run as ordinary tests on every push.
- `Example` functions (testable godoc) for path normalisation, asset path
  mapping, and size formatting.
- `.golangci.yml`: the standard linter set plus misspell, every errcheck
  exclusion carrying its documented reason. CI runs golangci-lint pinned
  to v2.13.2, and govulncheck.
- `AUTHORS` file and author attribution in the package documentation.

### Fixed
- On unix a file literally named `sub\evil.txt` was accepted and then
  silently renamed by the server-side backslash conversion into a nested
  path `sub/evil.txt`, which a pull could never bring back as the file it
  was. push now refuses a backslash in any walk-derived name - this tool
  does not rename things without saying so. Found by an outside review's
  probe against the fuzz contract.
- Doubled slashes are now collapsed EVERYWHERE in an asset path, not just at
  the front. `strings.ReplaceAll` is single-pass, so `a///b` used to survive
  as `a//b` - and Nexus answers a doubled slash with an error body. Found by
  fuzzing.
- A local directory named `..\evil` on unix (one harmless segment locally)
  could become a real `../` in the server URL after backslash normalisation.
  push now refuses any `..` segment, the same rule pull's safeJoin applies.
- `pull` checks the error from closing the `.part` file after sync, because a
  lost buffered write there would rename a short file past the verify.

## [1.0.7] - 2026-09-02

### Added
- `-Json` on push, pull, find and whoami: one stable JSON document on stdout
  for CI to parse, states drawn from a fixed contract
  (`transferred | skipped | would-transfer | refused | failed | errored`,
  plus `found` for find). Progress and liveness notes stay on stderr, so a
  throttled transfer still shows it is alive.
- `-DisableChecksum` as the honest name; `-DisableMd5Check` kept as an alias
  (the compare has preferred sha256 since v1.2.0 of the pre-release line).

### Changed
- `main.go` split into right-sized files (flags, creds, per-command files,
  JSON output) - a refactor, behaviour pinned by the existing suite.

### Fixed
- `-StallTimeout 0` printed "NO DATA" on every progress line; disabling
  stall detection now disables the warning too.

## [1.0.6] - 2026-09-02

### Added
- pull as easy as curl: `pull REPO PATH [LOCAL]`, the merged form
  `pull REPO/PATH`, and LOCAL as either a directory or a curl-`-o`-style
  output filename.
- Reads with no credential given default to anonymous, with a said-out-loud
  `-INFO-` note on stderr. Writes still require a credential.

### Fixed
- A lone password (flag or environment) with no account now refuses with
  exit 3 instead of silently downgrading to anonymous.
- A positional LOCAL no longer silently outvotes `-LocalTarget`; the
  conflict is refused.

## [1.0.5] - 2026-09-02

Two outside reviews (told to RUN the tool rather than
read it); this release carries every fix.

### Fixed
- `push -LocalSource <file>` works. It had never worked, despite being
  promised by `-AiHelp` and HOWTO from the beginning: a single file now
  roots at its parent and lands at `-RepositoryPath/<name>`.
- `tag -h` is help (exit 0), not an error; a missing verb or tag name is
  exit 2 like every other usage mistake.
- promote/tag `-Name` help teaches the full-path rule at the flag itself.

## [1.0.4] - 2026-09-02

### Changed
- `find` and `pull -Recurse` narrow the search server-side instead of paging
  every asset in the repository. The narrowed query's own day-one bug -
  files directly in the asked-for folder silently dropped - was caught live
  and fixed before any release carried it.

### Added
- `-Examples`: real, OS-detected, one-line commands against a permanent
  fixture. CI executes the lines the binary prints, so the examples and the
  tests cannot drift apart.

## [1.0.3] - 2026-08-30

### Added
- `-CheckUpdate` (changes nothing, always exit 0) and `-SelfUpdate`
  (download, verify in memory, atomic replace) against the raw repository
  the release already publishes to. Never automatic, by design.

## [1.0.2] - 2026-08-30

### Added
- `NXRM_XFER_PROXY`: a proxy setting only this tool reads, so it can live in
  a shell profile without sending curl, git and brew down the same tunnel.
  Precedence: `-Proxy`, then `NXRM_XFER_PROXY`, then `HTTPS_PROXY`/`HTTP_PROXY`.

## [1.0.1] - 2026-08-30

### Security
- The composite action's version input was command-injectable; inputs now
  arrive through the environment on both the bash and PowerShell paths.
- `safeJoin` was lexical, so a symlink already inside `-LocalTarget` could
  lead a pull outside it; now re-checked with symlinks resolved.

### Fixed
- promote/tag with no narrowing filter could match across every repository;
  narrowing beyond `-Repository` is required for mutations, with
  `-WholeRepository` / `-AllRepositories` as explicit, separate overrides.
- `Retry-After` now honours the RFC 7231 HTTP-date form.
- The release publishes itself to Nexus, using the tool it just built.

## [1.0.0] - 2026-08-29

The first release. One static binary, no dependencies, that moves files to
and from Sonatype Nexus and skips anything already at the far end with a
matching checksum - sha256 when the server offers it, md5 otherwise.

Proven live against the real internal Nexus from the CI fleet: push, pull,
find and whoami, on linux amd64, arm64 and Windows Server 2022. A 4 GB
transfer moves in 12 MB of memory, measured rather than claimed.
