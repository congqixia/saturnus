// Package report implements the periodic chiron-event report module: it
// discovers events through the chiron CLI (currently org instance changes),
// deduplicates them against SQLite, and notifies command-set recipients on
// Lark.
package report

import (
	"context"
	"fmt"
	"strconv"
	"strings"
	"time"
)

// Event is one discoverable change reported by a collector. Only safe display
// fields are carried; sensitive action params never reach this struct.
type Event struct {
	Source       string    `json:"source"`
	OrgID        string    `json:"org_id"`
	OrgName      string    `json:"org_name"`
	InstanceID   string    `json:"instance_id"`
	InstanceName string    `json:"instance_name"`
	Action       string    `json:"action"`
	Status       int       `json:"status"`
	Time         time.Time `json:"time"`
	Change       string    `json:"change"`
}

// DedupKey uniquely identifies an event so it is only notified once.
func (e Event) DedupKey() string {
	parts := []string{
		e.Source, e.OrgID, e.InstanceID, e.Action,
		e.Time.UTC().Format(time.RFC3339), strconv.Itoa(e.Status),
	}
	return strings.Join(parts, "|")
}

// Collector discovers events of one kind for one item in a time window. The
// window is inclusive at both bounds; the caller drops events older than the
// watermark.
type Collector interface {
	Name() string
	Collect(ctx context.Context, since, until time.Time) ([]Event, error)
}

// NewCollector builds a collector by name for an item. Unknown names are
// rejected so a misconfigured SATURNUS_REPORT_COLLECTORS fails fast.
func NewCollector(name string, item Item, bin string) (Collector, error) {
	switch name {
	case "changes":
		return &changesCollector{bin: bin, item: item}, nil
	default:
		return nil, fmt.Errorf("unknown report collector %q (supported: changes)", name)
	}
}
