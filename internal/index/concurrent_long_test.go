//go:build long

// This test is built only with "-tags long", and CI runs it in its own job. On a machine
// with few cores and the race detector on, it takes minutes: there, writers wait behind
// a steady stream of readers (see docs/engineering-notes.md). Keeping it out of the main
// test job keeps that job quick; its size is unchanged.

package index

import (
	"errors"
	"fmt"
	"math"
	"sync"
	"testing"
)

// Updates and queries run at the same time. Under the race detector this catches missing
// locking; afterwards the index must hold each vehicle's newest update.
func TestConcurrentUpdatesAndQueries(t *testing.T) {
	const (
		vehicles = 200
		seqs     = 60
		writers  = 4
		readers  = 4
	)
	ix := newIndex(t, 9)
	p := places(9)[0]
	position := func(vehicle, seq int) Update {
		x := math.Mod(float64(vehicle)*0.37+float64(seq)*0.011, 2) - 1
		y := math.Mod(float64(vehicle)*0.73+float64(seq)*0.017, 2) - 1
		lat, lng := p.at(x, y)
		return Update{VehicleID: fmt.Sprintf("v%03d", vehicle), Seq: int64(seq), Lat: lat, Lng: lng, Available: (vehicle+seq)%7 != 0}
	}
	var writing, reading sync.WaitGroup
	done := make(chan struct{})
	for w := range writers {
		writing.Go(func() {
			// Every writer sends every update, each starting somewhere else, so each
			// update arrives several times and out of order.
			for i := range vehicles * seqs {
				n := (i + w*vehicles*seqs/writers) % (vehicles * seqs)
				if err := ix.Apply(position(n%vehicles, n/vehicles+1)); err != nil && !errors.Is(err, ErrStaleSeq) {
					t.Errorf("Apply: %v", err)
					return
				}
			}
		})
	}
	queries := make([]int, readers)
	for r := range readers {
		reading.Go(func() {
			for {
				got, err := ix.Nearest(p.lat, p.lng, 10)
				if err != nil {
					t.Errorf("Nearest: %v", err)
					return
				}
				seen := map[string]bool{}
				for i, n := range got {
					if seen[n.VehicleID] || (i > 0 && n.closer(got[i-1])) {
						t.Errorf("duplicate or unsorted result: %+v", got)
						return
					}
					seen[n.VehicleID] = true
				}
				queries[r]++
				select {
				case <-done:
					return
				default:
				}
			}
		})
	}
	writing.Wait()
	close(done)
	reading.Wait()
	for r, n := range queries {
		if n == 0 {
			t.Errorf("reader %d ran no query", r)
		}
	}
	want := model{}
	for v := range vehicles {
		u := position(v, seqs)
		want[u.VehicleID] = u
	}
	compareNearest(t, ix, want, p.lat, p.lng, vehicles)
	checkInvariants(t, ix)
}
