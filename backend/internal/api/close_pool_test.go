package api

import (
	"database/sql"
	"testing"
	"time"
)

// ClosePool closes a test's database and waits until nothing holds it. A
// workflow a test started is still walked when the test ends, and Close does
// not wait for a connection in use: that one went on writing beside the database
// while the test's folder was removed, which then failed the test by chance
// ("TempDir RemoveAll cleanup: directory not empty").
func ClosePool(t testing.TB, pool *sql.DB) {
	t.Helper()
	_ = pool.Close()
	for end := time.Now().Add(10 * time.Second); pool.Stats().OpenConnections > 0; time.Sleep(time.Millisecond) {
		if time.Now().After(end) {
			t.Errorf("%d connections still open 10 s after the database was closed", pool.Stats().OpenConnections)
			return
		}
	}
}
