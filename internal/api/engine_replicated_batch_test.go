package api

import (
	"path/filepath"
	"testing"

	"github.com/ChromaBeast/beastdb/internal/wal"
)

// A follower is read-only for clients but must still apply its leader's batches.
func TestReadOnlyEngineAppliesReplicatedBatch(t *testing.T) {
	dir := t.TempDir()
	e, err := NewEngine(filepath.Join(dir, "r.bin"), filepath.Join(dir, "r.wal"), 64)
	if err != nil {
		t.Fatal(err)
	}
	defer e.Close()
	e.SetReadOnly(true)
	payload, err := wal.EncodeBatchPayload([]wal.BatchOp{{Type: wal.OpPut, Key: []byte{7, 0, 0, 0, 0, 0, 0, 0}, Value: []byte("v")}})
	if err != nil {
		t.Fatal(err)
	}
	if err := e.ApplyReplicatedRecord(wal.OpBatch, nil, payload); err != nil {
		t.Fatalf("replicated batch refused: %v", err)
	}
	if v, ok, err := e.Get(7); err != nil || !ok || string(v) != "v" {
		t.Fatalf("batch not applied: %q %v %v", v, ok, err)
	}
}
