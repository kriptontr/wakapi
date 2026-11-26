package v1

import (
	"encoding/json"
	"time"
)

// DurationsViewModel mimics https://wakatime.com/developers#durations
type DurationsViewModel struct {
	Data     []*DurationEntry `json:"data"`
	Start    string           `json:"start"`
	End      string           `json:"end"`
	Timezone string           `json:"timezone"`
	Timeout  int              `json:"timeout"` // keystroke timeout in minutes used to join heartbeats (not part of WakaTime's durations response)
}

// DurationEntry is a single duration. Its slice key is serialized under the name of the slice_by parameter,
// e.g. {"project": "wakapi", "time": 1764140400.5, "duration": 120.0} or {"language": "Go", ...}.
type DurationEntry struct {
	SliceBy  string  `json:"-"`
	Key      string  `json:"-"`
	Time     float64 `json:"time"`     // start as unix epoch seconds, fractions of a second after the decimal point
	Duration float64 `json:"duration"` // length in seconds
}

func NewDurationEntry(sliceBy, key string, start time.Time, duration time.Duration) *DurationEntry {
	return &DurationEntry{
		SliceBy:  sliceBy,
		Key:      key,
		Time:     float64(start.UnixMilli()) / 1000,
		Duration: duration.Seconds(),
	}
}

func (e *DurationEntry) MarshalJSON() ([]byte, error) {
	return json.Marshal(map[string]interface{}{
		e.SliceBy:  e.Key,
		"time":     e.Time,
		"duration": e.Duration,
	})
}
