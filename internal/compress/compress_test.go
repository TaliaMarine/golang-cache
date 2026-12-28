package compress

import (
	"bytes"
	"crypto/rand"
	"io"
	"testing"
)

func TestRoundTrip(t *testing.T) {
	tests := []struct {
		name string
		data []byte
	}{
		{"empty", nil},
		{"small", []byte("hello, golang-cache")},
		{"repetitive", bytes.Repeat([]byte("abcdefgh"), 10_000)},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			compressed := CompressingReader(bytes.NewReader(tt.data))
			defer compressed.Close()

			decompressed, err := DecompressingReader(compressed)
			if err != nil {
				t.Fatalf("DecompressingReader: %v", err)
			}
			defer decompressed.Close()

			got, err := io.ReadAll(decompressed)
			if err != nil {
				t.Fatalf("reading decompressed data: %v", err)
			}
			if !bytes.Equal(got, tt.data) {
				t.Fatalf("round trip mismatch: got %d bytes, want %d bytes", len(got), len(tt.data))
			}
		})
	}
}

func TestRoundTrip_Random(t *testing.T) {
	data := make([]byte, 256*1024)
	if _, err := rand.Read(data); err != nil {
		t.Fatal(err)
	}

	compressed := CompressingReader(bytes.NewReader(data))
	defer compressed.Close()

	compressedBytes, err := io.ReadAll(compressed)
	if err != nil {
		t.Fatalf("reading compressed stream: %v", err)
	}

	decompressed, err := DecompressingReader(bytes.NewReader(compressedBytes))
	if err != nil {
		t.Fatalf("DecompressingReader: %v", err)
	}
	defer decompressed.Close()

	got, err := io.ReadAll(decompressed)
	if err != nil {
		t.Fatalf("reading decompressed data: %v", err)
	}
	if !bytes.Equal(got, data) {
		t.Fatalf("round trip mismatch on random data")
	}
}
