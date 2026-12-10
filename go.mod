module github.com/mark-hubers/nxrm-xfer

go 1.25.5

// The PATCH version CI builds and releases with. Locally this line is a
// FLOOR, not a pin - a newer installed Go still builds dev binaries, which
// is fine (newer carries the same fixes). Verified on the released binary
// with `go version`: v1.0.8 reports go1.25.13. govulncheck gates on it:
// its first run found 18 reachable stdlib vulnerabilities in 1.25.5, fixed
// across 1.25.6-1.25.13, all reported with call traces into this code.
// Bump this line when govulncheck says to; the suite runs on the new
// toolchain in the same push, so a behaviour change cannot slip through.
// 2026-10-15: go1.25.13 had 9 reachable stdlib vulnerabilities and the 1.25
// line no longer gets fixes, so this moved to the newer supported line.
// 2026-12-09: go1.27.2 had 2 reachable stdlib vulnerabilities (net/http,
// crypto/x509), fixed by 1.27.4.
toolchain go1.27.5
