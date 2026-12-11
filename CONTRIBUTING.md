# Contributing

## Build it

It needs Go and nothing else.

     git clone https://github.com/mark-hubers/nxrm-xfer
     cd nxrm-xfer
     ./build-nxrm-xfer

## Test it

     gofmt -l .                    must print nothing
     go vet ./...
     go test ./... -race

The tests need no network and no Nexus server.

CI runs more than that on every pull request. The README lists each check
under "Working on it".

## Sending a change

Open an issue first if the change is large, so the idea can be talked over
before the work is done.

A bug fix comes with a test that fails without the fix.

If the change is something a user would notice, add a line to
`CHANGELOG.md` under Unreleased.

## Security problems

Not in a public issue. See `SECURITY.md`.
