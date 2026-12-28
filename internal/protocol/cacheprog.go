// Package protocol implements the wire format of Go's GOCACHEPROG protocol
// (see https://go.dev/doc/go1.24#gocacheprog) plus a parallel HTTP framing
// used between golang-cache's "proxy" and "client" modes.
//
// The GOCACHEPROG shapes here were derived by reading the Go standard
// library's cmd/go/internal/cacheprog package documentation and the
// cmd/go/internal/cache/prog.go driver (both part of the Go toolchain
// source, BSD-licensed, not imported here since they're internal
// packages) to confirm the exact framing: newline-delimited JSON objects on
// stdin/stdout, an initial capability handshake sent by the child as a
// Response with ID 0, and "put" request bodies transmitted as a
// base64-encoded JSON string literal on the line(s) following the request's
// JSON object. This package is an independent, from-scratch implementation
// of that wire format; no code was copied from the Go toolchain.
package protocol

import "time"

// Cmd identifies a GOCACHEPROG command.
type Cmd string

const (
	// CmdGet asks the cache for the object stored under ActionID.
	CmdGet Cmd = "get"
	// CmdPut asks the cache to store OutputID/Body under ActionID.
	CmdPut Cmd = "put"
	// CmdClose asks the child to acknowledge and exit.
	CmdClose Cmd = "close"
)

// Request is a single JSON object sent from the go command (or, in
// golang-cache's "client" mode, synthesized locally) to a GOCACHEPROG child
// over stdin. A CmdPut request with BodySize > 0 is immediately followed on
// the stream by a base64-encoded JSON string literal holding the body,
// terminated by a newline.
type Request struct {
	ID       int64  `json:"ID"`
	Command  Cmd    `json:"Command"`
	ActionID []byte `json:"ActionID,omitempty"`
	OutputID []byte `json:"OutputID,omitempty"`
	BodySize int64  `json:"BodySize,omitempty"`
}

// Response is a single JSON object sent from the child back to the go
// command. The very first Response the child writes, unprompted, must have
// ID 0 and a populated KnownCommands field: this is the capability
// handshake the go command waits for before sending any Request.
type Response struct {
	ID            int64      `json:"ID"`
	Err           string     `json:"Err,omitempty"`
	KnownCommands []Cmd      `json:"KnownCommands,omitempty"`
	Miss          bool       `json:"Miss,omitempty"`
	OutputID      []byte     `json:"OutputID,omitempty"`
	Size          int64      `json:"Size,omitempty"`
	Time          *time.Time `json:"Time,omitempty"`
	DiskPath      string     `json:"DiskPath,omitempty"`
}
