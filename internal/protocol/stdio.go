package protocol

import (
	"bufio"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"sync"
)

// StdioConn reads Requests from r and writes Responses to w, implementing
// the GOCACHEPROG child side of the wire protocol. It is safe for one
// reader goroutine and one writer goroutine to use concurrently (WriteResponse
// takes its own lock), matching the go command's own usage pattern where
// requests may be handled concurrently and replied to out of order.
type StdioConn struct {
	dec *json.Decoder
	r   *bufio.Reader

	writeMu sync.Mutex
	bw      *bufio.Writer
	enc     *json.Encoder
}

// NewStdioConn wraps r/w for GOCACHEPROG framing.
func NewStdioConn(r io.Reader, w io.Writer) *StdioConn {
	br := bufio.NewReader(r)
	bw := bufio.NewWriter(w)
	return &StdioConn{
		dec: json.NewDecoder(br),
		r:   br,
		bw:  bw,
		enc: json.NewEncoder(bw),
	}
}

// ReadRequest reads the next Request header from stdin. If the request is a
// CmdPut with BodySize > 0, the caller MUST call ReadBody exactly once
// before calling ReadRequest again, since the body is framed as the very
// next JSON value on the stream (a base64-encoded JSON string literal).
func (c *StdioConn) ReadRequest() (*Request, error) {
	req := new(Request)
	if err := c.dec.Decode(req); err != nil {
		return nil, err
	}
	return req, nil
}

// ReadBody reads and base64-decodes the body belonging to the most recently
// read CmdPut request. It must be called exactly once per Put request with
// BodySize > 0, immediately after ReadRequest returns that request.
func (c *StdioConn) ReadBody() ([]byte, error) {
	var encoded string
	if err := c.dec.Decode(&encoded); err != nil {
		return nil, fmt.Errorf("reading base64 body: %w", err)
	}
	return base64.StdEncoding.DecodeString(encoded)
}

// WriteResponse writes a Response as a single JSON line. Safe for
// concurrent use.
func (c *StdioConn) WriteResponse(res *Response) error {
	c.writeMu.Lock()
	defer c.writeMu.Unlock()
	if err := c.enc.Encode(res); err != nil {
		return err
	}
	return c.bw.Flush()
}
