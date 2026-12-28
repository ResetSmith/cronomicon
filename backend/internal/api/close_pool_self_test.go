package api

import (
	"path/filepath"
	"testing"
	"time"

	"github.com/ResetSmith/cronomicon/internal/db"
)

// ClosePool returns only once a connection in use when it was called is given
// back, which Close alone does not wait for.
func TestClosePoolWaitsForAConnectionInUse(t *testing.T) {
	pool, err := db.Open(filepath.Join(t.TempDir(), "t.db"))
	if err != nil {
		t.Fatal(err)
	}
	tx, err := pool.Begin()
	if err != nil {
		t.Fatal(err)
	}
	const held = 50 * time.Millisecond
	start := time.Now()
	time.AfterFunc(held, func() { _ = tx.Rollback() })
	ClosePool(t, pool)
	if took := time.Since(start); took < held {
		t.Errorf("returned after %v with the transaction still open", took)
	}
}
