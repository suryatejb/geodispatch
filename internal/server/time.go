package server

import (
	"time"

	"google.golang.org/protobuf/types/known/timestamppb"
)

// timestamp leaves the field empty for an unknown time rather than sending year 1.
func timestamp(t time.Time) *timestamppb.Timestamp {
	if t.IsZero() {
		return nil
	}
	return timestamppb.New(t)
}
