// Command celldensity works out how many vehicles share an H3 cell when a fleet is spread
// evenly over GeoPulse's simulator area. It prints the averages used to choose a resolution.
//
//	go run ./tools/celldensity
package main

import (
	"fmt"
	"log"
	"math"

	"github.com/uber/h3-go/v4"

	"github.com/suryatejb/geodispatch/internal/geo"
)

// The area in which GeoPulse's simulator/vehicle_simulator.py places vehicles, uniformly
// at random.
const (
	minLat, maxLat = 40.700, 40.800
	minLng, maxLng = -74.020, -73.900
	fleetSize      = 10_000
)

// boxAreaKm2 is the exact area on a sphere between two parallels and two meridians.
func boxAreaKm2() float64 {
	const rad = math.Pi / 180
	r := geo.EarthRadiusMeters / 1000
	return r * r * (math.Sin(maxLat*rad) - math.Sin(minLat*rad)) * (maxLng - minLng) * rad
}

func main() {
	area := boxAreaKm2()
	fmt.Printf("area: latitude %.3f to %.3f, longitude %.3f to %.3f\n", minLat, maxLat, minLng, maxLng)
	fmt.Printf("size: %.2f km2, %.1f vehicles per km2 for %d vehicles\n\n", area, fleetSize/area, fleetSize)
	fmt.Println("resolution  cells centered in area  mean cell area (km2)  area / cell area  vehicles per cell")
	box := h3.GeoPolygon{GeoLoop: h3.GeoLoop{
		{Lat: minLat, Lng: minLng}, {Lat: minLat, Lng: maxLng}, {Lat: maxLat, Lng: maxLng}, {Lat: maxLat, Lng: minLng},
	}}
	for resolution := 8; resolution <= 10; resolution++ {
		// The cells whose center is inside the area. H3 cells vary in size across the
		// world, so the mean is taken here and not from a global table.
		cells, err := h3.PolygonToCells(box, resolution)
		if err != nil {
			log.Fatal(err)
		}
		total := 0.0
		for _, c := range cells {
			a, err := h3.CellAreaKm2(c)
			if err != nil {
				log.Fatal(err)
			}
			total += a
		}
		mean := total / float64(len(cells))
		fmt.Printf("%10d  %22d  %20.5f  %16.1f  %17.2f\n", resolution, len(cells), mean, area/mean, fleetSize*mean/area)
	}
}
