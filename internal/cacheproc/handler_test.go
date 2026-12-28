package cacheproc

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"io"
	"os"
	"testing"
	"time"

	"github.com/TaliaMarine/golang-cache/internal/protocol"
	"github.com/TaliaMarine/golang-cache/internal/storage"
)

// fakeBackend is an in-memory storage.Backend used to drive Handler
// without any real network dependency, so this test proves the stdio
// protocol <-> Backend wiring independently of which Backend is plugged
// in (S3Backend in `direct` mode, HTTPBackend in `client` mode).
type fakeBackend struct {
	objects map[string]fakeObject
	puts    int
}

type fakeObject struct {
	outputID []byte
	body     []byte
}

func newFakeBackend() *fakeBackend {
	return &fakeBackend{objects: make(map[string]fakeObject)}
}

func (f *fakeBackend) Get(ctx context.Context, actionID []byte) ([]byte, io.ReadCloser, int64, error) {
	obj, ok := f.objects[string(actionID)]
	if !ok {
		return nil, nil, 0, storage.ErrNotFound
	}
	return obj.outputID, io.NopCloser(bytes.NewReader(obj.body)), int64(len(obj.body)), nil
}

func (f *fakeBackend) Put(ctx context.Context, actionID, outputID []byte, body io.Reader, size int64) error {
	b, err := io.ReadAll(body)
	if err != nil {
		return err
	}
	f.objects[string(actionID)] = fakeObject{outputID: outputID, body: b}
	f.puts++
	return nil
}

// testHarness drives a Handler as if it were the go command: it writes
// Requests on reqW and reads Responses from respR, mirroring the exact
// framing cmd/go/internal/cache.ProgCache uses (see prog.go's
// writeToChild): a JSON header line, then, for a put with BodySize>0, a
// base64-encoded JSON string literal body on the following line.
type testHarness struct {
	t       *testing.T
	reqW    io.WriteCloser
	respDec *json.Decoder
}

func newTestHarness(t *testing.T) (*testHarness, *fakeBackend, func()) {
	t.Helper()
	reqR, reqW := io.Pipe()
	respR, respW := io.Pipe()

	backend := newFakeBackend()
	conn := protocol.NewStdioConn(reqR, respW)
	dir := t.TempDir()
	h, cleanup, err := New(conn, backend, nil, dir)
	if err != nil {
		t.Fatalf("New: %v", err)
	}

	done := make(chan error, 1)
	ctx, cancel := context.WithCancel(context.Background())
	go func() { done <- h.Run(ctx) }()

	stop := func() {
		cancel()
		cleanup()
		reqW.Close()
		respR.Close()
	}

	return &testHarness{t: t, reqW: reqW, respDec: json.NewDecoder(respR)}, backend, stop
}

func (h *testHarness) sendRequest(t *testing.T, req protocol.Request, body []byte) {
	t.Helper()
	enc, err := json.Marshal(req)
	if err != nil {
		t.Fatalf("marshal request: %v", err)
	}
	if _, err := h.reqW.Write(append(enc, '\n')); err != nil {
		t.Fatalf("write request: %v", err)
	}
	if req.BodySize > 0 {
		encoded := base64.StdEncoding.EncodeToString(body)
		quoted, err := json.Marshal(encoded)
		if err != nil {
			t.Fatalf("marshal body: %v", err)
		}
		if _, err := h.reqW.Write(append(quoted, '\n')); err != nil {
			t.Fatalf("write body: %v", err)
		}
	}
}

func (h *testHarness) readResponse(t *testing.T) protocol.Response {
	t.Helper()
	var res protocol.Response
	if err := h.respDec.Decode(&res); err != nil {
		t.Fatalf("decode response: %v", err)
	}
	return res
}

func TestHandler_CapabilityHandshake(t *testing.T) {
	h, _, stop := newTestHarness(t)
	defer stop()

	res := h.readResponse(t)
	if res.ID != 0 {
		t.Fatalf("capability handshake: ID = %d, want 0", res.ID)
	}
	want := map[protocol.Cmd]bool{protocol.CmdGet: true, protocol.CmdPut: true, protocol.CmdClose: true}
	if len(res.KnownCommands) != len(want) {
		t.Fatalf("KnownCommands = %v, want %v", res.KnownCommands, want)
	}
	for _, c := range res.KnownCommands {
		if !want[c] {
			t.Fatalf("unexpected command %q in KnownCommands", c)
		}
	}
}

func TestHandler_PutThenGet(t *testing.T) {
	h, backend, stop := newTestHarness(t)
	defer stop()

	_ = h.readResponse(t) // capability handshake

	actionID := bytes.Repeat([]byte{0xAA}, 32)
	outputID := bytes.Repeat([]byte{0xBB}, 32)
	body := []byte("the quick brown fox jumps over the lazy dog")

	h.sendRequest(t, protocol.Request{
		ID:       1,
		Command:  protocol.CmdPut,
		ActionID: actionID,
		OutputID: outputID,
		BodySize: int64(len(body)),
	}, body)

	putRes := h.readResponse(t)
	if putRes.ID != 1 {
		t.Fatalf("put response ID = %d, want 1", putRes.ID)
	}
	if putRes.Err != "" {
		t.Fatalf("put response Err = %q", putRes.Err)
	}
	if putRes.DiskPath == "" {
		t.Fatalf("put response DiskPath is empty")
	}
	if got, err := os.ReadFile(putRes.DiskPath); err != nil || !bytes.Equal(got, body) {
		t.Fatalf("put DiskPath content = %q, %v; want %q", got, err, body)
	}
	if backend.puts != 1 {
		t.Fatalf("backend.puts = %d, want 1", backend.puts)
	}

	h.sendRequest(t, protocol.Request{
		ID:       2,
		Command:  protocol.CmdGet,
		ActionID: actionID,
	}, nil)

	getRes := h.readResponse(t)
	if getRes.ID != 2 {
		t.Fatalf("get response ID = %d, want 2", getRes.ID)
	}
	if getRes.Miss {
		t.Fatalf("expected a cache hit, got a miss")
	}
	if !bytes.Equal(getRes.OutputID, outputID) {
		t.Fatalf("get response OutputID = %x, want %x", getRes.OutputID, outputID)
	}
	if getRes.Size != int64(len(body)) {
		t.Fatalf("get response Size = %d, want %d", getRes.Size, len(body))
	}
	if got, err := os.ReadFile(getRes.DiskPath); err != nil || !bytes.Equal(got, body) {
		t.Fatalf("get DiskPath content = %q, %v; want %q", got, err, body)
	}
}

func TestHandler_GetMiss(t *testing.T) {
	h, _, stop := newTestHarness(t)
	defer stop()

	_ = h.readResponse(t) // capability handshake

	h.sendRequest(t, protocol.Request{
		ID:       1,
		Command:  protocol.CmdGet,
		ActionID: bytes.Repeat([]byte{0xCC}, 32),
	}, nil)

	res := h.readResponse(t)
	if !res.Miss {
		t.Fatalf("expected a cache miss")
	}
}

func TestHandler_Close(t *testing.T) {
	reqR, reqW := io.Pipe()
	respR, respW := io.Pipe()
	backend := newFakeBackend()
	conn := protocol.NewStdioConn(reqR, respW)
	h, cleanup, err := New(conn, backend, nil, t.TempDir())
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	defer cleanup()

	done := make(chan error, 1)
	go func() { done <- h.Run(context.Background()) }()

	dec := json.NewDecoder(respR)
	var hs protocol.Response
	if err := dec.Decode(&hs); err != nil {
		t.Fatalf("decode handshake: %v", err)
	}

	enc, _ := json.Marshal(protocol.Request{ID: 1, Command: protocol.CmdClose})
	reqW.Write(append(enc, '\n'))

	var closeRes protocol.Response
	if err := dec.Decode(&closeRes); err != nil {
		t.Fatalf("decode close response: %v", err)
	}
	if closeRes.ID != 1 {
		t.Fatalf("close response ID = %d, want 1", closeRes.ID)
	}

	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("Run returned error after close: %v", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatalf("Run did not return after a close request")
	}

	reqW.Close()
	respR.Close()
}
