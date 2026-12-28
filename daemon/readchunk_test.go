package main

import (
	"bytes"
	"os"
	"testing"
)

// The content rules are one file kept identical in both modules.
func TestReadChunkCheckInSync(t *testing.T) {
	a, err := os.ReadFile("readchunk_check.go")
	if err != nil {
		t.Fatal(err)
	}
	b, err := os.ReadFile("../fcguest/readchunk_check.go")
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(a, b) {
		t.Fatal("daemon/readchunk_check.go and fcguest/readchunk_check.go differ")
	}
}
