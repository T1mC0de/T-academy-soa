package event

import (
	"bytes"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/linkedin/goavro/v2"
)

type Event struct {
	EventID         string    `json:"event_id"`
	UserID          string    `json:"user_id"`
	MovieID         string    `json:"movie_id"`
	EventType       string    `json:"event_type"`
	Timestamp       time.Time `json:"timestamp"`
	DeviceType      string    `json:"device_type"`
	SessionID       string    `json:"session_id"`
	ProgressSeconds int32     `json:"progress_seconds"`
}

var eventTypes = map[string]bool{
	"VIEW_STARTED":  true,
	"VIEW_FINISHED": true,
	"VIEW_PAUSED":   true,
	"VIEW_RESUMED":  true,
	"LIKED":         true,
	"SEARCHED":      true,
}

var deviceTypes = map[string]bool{
	"MOBILE":  true,
	"DESKTOP": true,
	"TV":      true,
	"TABLET":  true,
}

func (e Event) Validate() error {
	if _, err := uuid.Parse(e.EventID); err != nil {
		return errors.New("event_id must be a UUID")
	}
	if strings.TrimSpace(e.UserID) == "" || strings.TrimSpace(e.MovieID) == "" || strings.TrimSpace(e.SessionID) == "" {
		return errors.New("user_id, movie_id and session_id are required")
	}
	if !eventTypes[e.EventType] {
		return errors.New("invalid event_type")
	}
	if !deviceTypes[e.DeviceType] {
		return errors.New("invalid device_type")
	}
	if e.Timestamp.IsZero() || e.Timestamp.Location() != time.UTC {
		return errors.New("timestamp must be UTC")
	}
	if e.ProgressSeconds < 0 {
		return errors.New("progress_seconds must be nonnegative")
	}
	if (e.EventType == "LIKED" || e.EventType == "SEARCHED") && e.ProgressSeconds != 0 {
		return errors.New("non-view events must have zero progress")
	}
	return nil
}

func DecodeJSON(data []byte) (Event, error) {
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(data, &fields); err != nil {
		return Event{}, err
	}
	for _, name := range []string{"event_id", "user_id", "movie_id", "event_type", "timestamp", "device_type", "session_id", "progress_seconds"} {
		if _, ok := fields[name]; !ok {
			return Event{}, fmt.Errorf("missing field %q", name)
		}
	}
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.DisallowUnknownFields()
	var e Event
	if err := decoder.Decode(&e); err != nil {
		return Event{}, err
	}
	var timestamp string
	if err := json.Unmarshal(fields["timestamp"], &timestamp); err != nil || !strings.HasSuffix(timestamp, "Z") {
		return Event{}, errors.New("timestamp must end in Z (UTC)")
	}
	return e, e.Validate()
}

func LoadSchema() ([]byte, error) {
	return os.ReadFile("/schema/movie_event.avsc")
}

// Encode uses the registered Avro schema and adds the Confluent schema-ID prefix.
func (e Event) Encode(codec *goavro.Codec, schemaID uint32) ([]byte, error) {
	if err := e.Validate(); err != nil {
		return nil, err
	}
	value := map[string]any{
		"event_id":         e.EventID,
		"user_id":          e.UserID,
		"movie_id":         e.MovieID,
		"event_type":       e.EventType,
		"timestamp":        e.Timestamp,
		"device_type":      e.DeviceType,
		"session_id":       e.SessionID,
		"progress_seconds": e.ProgressSeconds,
	}
	encoded, err := codec.BinaryFromNative(nil, value)
	if err != nil {
		return nil, fmt.Errorf("encode Avro event: %w", err)
	}
	message := make([]byte, 5, 5+len(encoded))
	binary.BigEndian.PutUint32(message[1:], schemaID)
	return append(message, encoded...), nil
}
