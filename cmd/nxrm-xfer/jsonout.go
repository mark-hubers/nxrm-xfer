package main

// -Json: one JSON document on stdout, nothing else there.
//
// The human output was always for humans - the table, the summary sentence -
// and scripts were told to branch on exit codes, which carry the VERDICT but
// not the DETAIL. A CI step that wants "which files moved" had to parse prose.
// -Json is the detail contract: per-file results plus the summary, as one
// document, machine-stable.
//
// The rules that make it dependable:
//
//   - stdout carries the JSON document and NOTHING else. -Json implies the
//     table and the chatty header lines are suppressed; progress and notes
//     stay on stderr, where they always were.
//   - the state names are a CONTRACT, spelled here once: transferred,
//     skipped, would-transfer, refused, failed, errored. They are not the
//     human table's column words, and changing one is a breaking change to
//     somebody's jq expression.
//   - exit codes are unchanged. The document is detail, not verdict; a
//     pipeline still branches on the code and reads the JSON for the "what".
//   - every document carries schemaVersion. It moves ONLY when a stable
//     field changes meaning or goes away - new optional fields do not bump
//     it, so an agent checks schemaVersion <= what it knows and need not
//     fear additions.

import (
	"encoding/json"
	"fmt"
	"os"

	"github.com/mark-hubers/nxrm-xfer/internal/nexus"
	"github.com/mark-hubers/nxrm-xfer/internal/ui"
	"github.com/mark-hubers/nxrm-xfer/internal/xfer"
)

// jsonSchemaVersion is the compatibility version of every -Json document.
// Bump it ONLY when a stable field changes meaning or disappears; adding an
// optional field is not a bump.
const jsonSchemaVersion = 1

// jsonStates maps internal states to the stable wire names. Deliberately not
// State.String(): that method feeds the human table ("TRANSFER", "WOULD") and
// must stay free to change wording without breaking machine consumers.
var jsonStates = map[xfer.State]string{
	xfer.StateTransferred:   "transferred",
	xfer.StateSkipped:       "skipped",
	xfer.StateWouldTransfer: "would-transfer",
	xfer.StateRefused:       "refused",
	xfer.StateFailed:        "failed",
	xfer.StateErrored:       "errored",
}

type jsonFile struct {
	State          string `json:"state"`
	Local          string `json:"local,omitempty"`
	Remote         string `json:"remote,omitempty"`
	Size           int64  `json:"size"`
	HashAlgo       string `json:"hashAlgo,omitempty"`
	LocalHash      string `json:"localHash,omitempty"`
	RemoteHash     string `json:"remoteHash,omitempty"`
	LocalModified  string `json:"localModified,omitempty"`
	RemoteModified string `json:"remoteModified,omitempty"`
	Reason         string `json:"reason,omitempty"`
	Error          string `json:"error,omitempty"`
}

type jsonSummary struct {
	Transferred   int   `json:"transferred"`
	Skipped       int   `json:"skipped"`
	Refused       int   `json:"refused"`
	Failed        int   `json:"failed"`
	Errored       int   `json:"errored"`
	BytesMoved    int64 `json:"bytesMoved"`
	BytesNotMoved int64 `json:"bytesNotMoved"`
}

type jsonResult struct {
	SchemaVersion int         `json:"schemaVersion"`
	Command       string      `json:"command"`
	Repository    string      `json:"repository"`
	Path          string      `json:"path"`
	DryRun        bool        `json:"dryRun"`
	Files         []jsonFile  `json:"files"`
	Summary       jsonSummary `json:"summary"`
}

// emitJSON writes the whole result as one indented JSON document to stdout.
func emitJSON(command, repository, path string, dryRun bool,
	outcomes []xfer.Outcome, sum ui.Summary) error {
	res := jsonResult{
		SchemaVersion: jsonSchemaVersion,
		Command:       command, Repository: repository, Path: path, DryRun: dryRun,
		Files: make([]jsonFile, 0, len(outcomes)),
		Summary: jsonSummary{
			Transferred: sum.Count, Skipped: sum.Skipped, Refused: sum.Refused,
			Failed: sum.Failed, Errored: sum.Errored,
			BytesMoved: sum.Bytes, BytesNotMoved: sum.SkipBytes,
		},
	}
	for _, o := range outcomes {
		f := jsonFile{
			State:         jsonStates[o.State],
			Local:         o.LocalPath,
			Remote:        o.AssetPath,
			Size:          o.Size,
			HashAlgo:      o.HashAlgo,
			LocalHash:     o.LocalHash,
			RemoteHash:    o.RemoteHash,
			LocalModified: o.LocalModified, RemoteModified: o.RemoteModified,
			Reason: o.Reason,
		}
		if f.State == "" {
			// A state this map does not know is a bug worth failing loudly on:
			// silently emitting "" would hand a consumer an impossible value.
			return fmt.Errorf("internal: no JSON name for state %v", o.State)
		}
		if o.Err != nil {
			f.Error = o.Err.Error()
		}
		res.Files = append(res.Files, f)
	}
	out, err := json.MarshalIndent(res, "", "  ")
	if err != nil {
		return err
	}
	_, err = fmt.Fprintln(os.Stdout, string(out))
	return err
}

// jsonFindResult is find's document: existence as data, not prose. The exit
// code still carries the verdict (0 found, 6 not) - the document says WHAT
// was found, and is emitted in both verdicts so a parser always has one.
type jsonFindResult struct {
	SchemaVersion int        `json:"schemaVersion"`
	Command       string     `json:"command"`
	Repository    string     `json:"repository"`
	Path          string     `json:"path"`
	Found         bool       `json:"found"`
	Files         []jsonFile `json:"files"`
}

// emitFindJSON writes find's document to stdout.
func emitFindJSON(repository, path string, assets []nexus.Asset) error {
	res := jsonFindResult{
		SchemaVersion: jsonSchemaVersion,
		Command:       "find", Repository: repository, Path: path,
		Found: len(assets) > 0, Files: make([]jsonFile, 0, len(assets)),
	}
	for _, a := range assets {
		algo, hash := a.Checksum.Best()
		res.Files = append(res.Files, jsonFile{
			State: "found", Remote: a.Path, Size: a.FileSize,
			HashAlgo: algo, RemoteHash: hash, RemoteModified: a.LastModified,
		})
	}
	out, err := json.MarshalIndent(res, "", "  ")
	if err != nil {
		return err
	}
	_, err = fmt.Fprintln(os.Stdout, string(out))
	return err
}

// jsonWhoamiResult is whoami's document. Emitted once the server has
// ANSWERED - an auth verdict is data; a transport or credential-resolution
// failure before any answer stays a plain error, because there is no verdict
// to report, only a fault.
type jsonWhoamiResult struct {
	SchemaVersion int    `json:"schemaVersion"`
	Command       string `json:"command"`
	Server        string `json:"server"`
	ServerVersion string `json:"serverVersion,omitempty"` // Nexus's own, when disclosed
	ServerHeader  string `json:"serverHeader,omitempty"`  // raw; may be a proxy's
	As            string `json:"as"`
	Authenticated bool   `json:"authenticated"`
	Anonymous     bool   `json:"anonymous"`
	ServerFault   bool   `json:"serverFault"`
	Detail        string `json:"detail,omitempty"`
	StatusCode    int    `json:"statusCode,omitempty"`
	RepoName      string `json:"repositoryName,omitempty"`
	RepoFormat    string `json:"repositoryFormat,omitempty"`
	RepoType      string `json:"repositoryType,omitempty"`
	RepoError     string `json:"repositoryError,omitempty"`
}

// emitWhoamiJSON writes whoami's document to stdout.
func emitWhoamiJSON(res jsonWhoamiResult) error {
	res.SchemaVersion = jsonSchemaVersion
	out, err := json.MarshalIndent(res, "", "  ")
	if err != nil {
		return err
	}
	_, err = fmt.Fprintln(os.Stdout, string(out))
	return err
}
