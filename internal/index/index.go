// Package index is the in-memory spatial index: it knows where every vehicle was last
// seen and finds the available ones nearest to a point.
//
// It holds soft state. A vehicle's position is decided by its highest sequence number, so
// updates can arrive late, twice or out of order, and the index can always be rebuilt by
// replaying them.
package index

import (
	"errors"
	"fmt"
	"math"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/uber/h3-go/v4"
)

// Limits on what the index accepts. MaxVehicleIDLength is GeoPulse's limit, in characters.
const (
	MinResolution      = 8
	MaxResolution      = 10
	MaxVehicleIDLength = 100
)

// Reasons for not applying an update or answering a query.
var (
	// ErrStaleSeq matches both ErrDuplicateSeq and ErrOutOfOrderSeq.
	ErrStaleSeq         = errors.New("sequence number is not newer than the stored one")
	ErrDuplicateSeq     = staleError("sequence number equals the stored one")
	ErrOutOfOrderSeq    = staleError("sequence number is lower than the stored one")
	ErrInvalidVehicleID = errors.New("vehicle ID must have 1 to 100 characters")
	ErrInvalidSeq       = errors.New("sequence number must be at least 1")
	ErrInvalidPosition  = errors.New("latitude must be -90 to 90 and longitude -180 to 180")
	ErrInvalidK         = errors.New("k must be at least 1")
)

// Update is one position report.
type Update struct {
	VehicleID string
	Seq       int64
	Lat, Lng  float64 // degrees
	// Available is the vehicle's own status hint. Vehicles that are not available keep
	// their place in the index but are never returned by Nearest.
	Available bool
	EventTime time.Time
}

// entry is the newest known state of one vehicle.
type entry struct {
	vehicleID string
	seq       int64
	lat, lng  float64
	cell      h3.Cell
	available bool
	updatedAt time.Time
}

// bucket holds the available vehicles in one cell.
type bucket struct {
	centerLat, centerLng float64
	vehicles             map[string]*entry
}

// Index is safe for concurrent use. One lock guards everything: many queries can run
// together, and an update waits for them and runs alone.
type Index struct {
	resolution int
	reach      float64 // see cellReachMeters

	mu        sync.RWMutex
	vehicles  map[string]*entry
	cells     map[h3.Cell]*bucket // only cells with at least one available vehicle
	available int
}

// New returns an empty index whose cells have the given H3 resolution (8, 9 or 10). Finer
// cells hold fewer vehicles each, but a search has to visit more of them.
func New(resolution int) (*Index, error) {
	if resolution < MinResolution || resolution > MaxResolution {
		return nil, fmt.Errorf("resolution %d is not between %d and %d", resolution, MinResolution, MaxResolution)
	}
	return &Index{
		resolution: resolution,
		reach:      cellReachMeters(resolution),
		vehicles:   map[string]*entry{},
		cells:      map[h3.Cell]*bucket{},
	}, nil
}

// Len returns the number of vehicles known, available or not.
func (ix *Index) Len() int {
	ix.mu.RLock()
	defer ix.mu.RUnlock()
	return len(ix.vehicles)
}

// Apply stores an update if it is valid and newer than what is known about the vehicle.
// Otherwise it changes nothing and returns one of the errors above.
func (ix *Index) Apply(u Update) error {
	if n := utf8.RuneCountInString(u.VehicleID); n < 1 || n > MaxVehicleIDLength {
		return ErrInvalidVehicleID
	}
	if u.Seq < 1 {
		return ErrInvalidSeq
	}
	if !validPosition(u.Lat, u.Lng) {
		return ErrInvalidPosition
	}
	// Everything that only depends on the update happens before taking the lock.
	cell, err := h3.LatLngToCell(h3.NewLatLng(u.Lat, u.Lng), ix.resolution)
	if err != nil {
		return fmt.Errorf("finding the cell: %w", err)
	}
	center, err := cell.LatLng()
	if err != nil {
		return fmt.Errorf("finding the cell center: %w", err)
	}

	ix.mu.Lock()
	defer ix.mu.Unlock()
	e := ix.vehicles[u.VehicleID]
	if e == nil {
		e = &entry{vehicleID: u.VehicleID}
		ix.vehicles[u.VehicleID] = e
	} else if u.Seq == e.seq {
		return ErrDuplicateSeq
	} else if u.Seq < e.seq {
		return ErrOutOfOrderSeq
	}
	if e.available && (!u.Available || e.cell != cell) {
		ix.removeFromCell(e)
	}
	e.seq, e.lat, e.lng, e.cell, e.updatedAt = u.Seq, u.Lat, u.Lng, cell, u.EventTime
	if u.Available && !e.available {
		b := ix.cells[cell]
		if b == nil {
			b = &bucket{centerLat: center.Lat, centerLng: center.Lng, vehicles: map[string]*entry{}}
			ix.cells[cell] = b
		}
		b.vehicles[e.vehicleID] = e
		e.available = true
		ix.available++
	}
	return nil
}

// removeFromCell takes an available vehicle out of its cell and marks it unavailable. The
// caller holds the write lock.
func (ix *Index) removeFromCell(e *entry) {
	b := ix.cells[e.cell]
	delete(b.vehicles, e.vehicleID)
	if len(b.vehicles) == 0 {
		delete(ix.cells, e.cell)
	}
	e.available = false
	ix.available--
}

// staleError is an update that is valid but not newer. Each kind also matches ErrStaleSeq.
type staleError string

func (e staleError) Error() string        { return string(e) }
func (e staleError) Is(target error) bool { return target == ErrStaleSeq }

// validPosition is also false for NaN, which fails every comparison.
func validPosition(lat, lng float64) bool {
	return math.Abs(lat) <= 90 && math.Abs(lng) <= 180
}
