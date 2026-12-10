package store

import (
	"fmt"
	"path/filepath"
	"sync"
	"testing"
)

// Many processes opening a new archive at once (parallel hooks on a fresh
// install) all run the column migrations; one that adds a column another
// has just added must not fail its open with "duplicate column name".
func TestConcurrentFirstOpensMigrate(t *testing.T) {
	for round := 0; round < 10; round++ {
		path := filepath.Join(t.TempDir(), fmt.Sprintf("archive-%d.sqlite", round))
		var wg sync.WaitGroup
		errs := make(chan error, 12)
		for i := 0; i < 12; i++ {
			wg.Add(1)
			go func() {
				defer wg.Done()
				st, err := Open(path)
				if err == nil {
					err = st.Close()
				}
				errs <- err
			}()
		}
		wg.Wait()
		close(errs)
		for err := range errs {
			if err != nil {
				t.Fatalf("round %d: %v", round, err)
			}
		}
	}
}
