// Package brain turns device audio into transcript segments, wake-phrase commands
// and meetings, and publishes what happens as Events for the web UI.
package brain

import "time"

// Event is one live update for subscribers (the web UI). The row it names is in the DB.
type Event struct {
	Kind EventKind
	ID   int64 // row id in the table matching Kind; 0 for device events
	Time time.Time
	Text string // segment/command text, meeting title, or device info line
	// Status is the command or meeting status, or "connected"/"disconnected" for device events.
	Status string
}

type EventKind string

const (
	EventSegment EventKind = "segment"
	EventCommand EventKind = "command"
	EventMeeting EventKind = "meeting"
	EventDevice  EventKind = "device"
)

// Status is a point-in-time snapshot for the UI.
type Status struct {
	DeviceConnected bool
	DeviceRemote    string    // device address while connected
	DeviceInfo      string    // last info frame (reset reason, rssi, dropped, uptime)
	DeviceSeen      time.Time // last audio received
	MeetingID       int64     // 0 = no meeting recording
}
