//go:build faultinject

package index

import "time"

// HoldReadLock holds the index's read lock for d, as a slow query would. It exists only
// in builds with the faultinject tag, to prove that waiting for the lock is measured.
func (ix *Index) HoldReadLock(d time.Duration) {
	ix.mu.RLock()
	defer ix.mu.RUnlock()
	time.Sleep(d)
}
