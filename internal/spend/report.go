package spend

import "time"

// Amount is what some calls cost.
type Amount struct {
	Cost USD
	// Unpriced counts the calls whose cost is unknown and so is not in Cost.
	Unpriced int64
}

// Grouping is what a report adds up by.
type Grouping string

const (
	// BySchema adds up by workflow schema.
	BySchema Grouping = "schema"
	// ByDay adds up by UTC day.
	ByDay Grouping = "day"
	// ByMetadata adds up by a value of runMetadata (ADR-0098).
	ByMetadata Grouping = "metadata"
)

type (
	// ReportQuery asks what was spent in a period.
	ReportQuery struct {
		// From is the first day and Until the day after the last one, both in UTC.
		From, Until time.Time
		GroupBy     Grouping
		// GroupName is the name of the value of ByMetadata.
		GroupName string
		SchemaID  string // only this schema, if set
		// MetadataName and MetadataValue leave only the runs with this value, if set.
		MetadataName, MetadataValue string
		// Limit is the most groups to return.
		Limit int
	}

	// Report is what was spent in a period.
	Report struct {
		// Total has everything the filters let through, also runs without the value of ByMetadata.
		Total Amount
		// Groups are the days in order, or the others from the most to the least expensive.
		Groups []Group
		// More tells that there are more groups than the limit.
		More bool
	}

	// Group is one line of a report. Key is a schema id, a day such as 2026-12-31 or a value.
	Group struct {
		Key string
		Amount
	}
)

// Cut keeps the groups within limit. The stores read one more to know that there are others.
func (r *Report) Cut(limit int) {
	if len(r.Groups) > limit {
		r.Groups, r.More = r.Groups[:limit], true
	}
}
