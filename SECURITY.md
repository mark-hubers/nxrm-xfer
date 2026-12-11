# Security

nxrm-xfer handles Nexus credentials, so a security problem here matters.

## Reporting a problem

Please do not open a public issue for a security problem.

Report it privately on GitHub. On the repository page, open the Security
tab and choose "Report a vulnerability".

     https://github.com/mark-hubers/nxrm-xfer/security/advisories/new

Or send email to the address in `AUTHORS`.

Say which version you ran. `nxrm-xfer -v` prints it. Say what you did and
what happened. Leave real passwords and tokens out of the report.

## Which versions get fixes

The latest release. A fix ships as a new release.

## What the tool does to protect a credential

`docs/nxrm-xfer.md` has the full account. In short:

- A password is not written to the debug log by default. The log shows
  where the credential came from and a fingerprint of it. One flag,
  `-ShowCredentialPrefix`, shows part of it on purpose and warns first.
- A download is checked against `SHA256SUMS` before it replaces anything.
  That proves delivery, not authenticity. The README says why.
- CI scans every push against the Go vulnerability database.
