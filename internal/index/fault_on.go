//go:build faultinject

package index

import "time"

// HoldReadLock holds the index's read lock for d, as a slow query would. It exists only
// in builds with the faultinject tag, to prove that waiting for the lock is measured.
// acquired, if not nil, is called once the lock is held, before the d starts.
func (ix *Index) HoldReadLock(d time.Duration, acquired func()) {
	ix.mu.RLock()
	defer ix.mu.RUnlock()
	if acquired != nil {
		acquired()
	}
	time.Sleep(d)
}
