package event

import (
	"encoding/binary"
	"os"
	"testing"
	"time"

	"github.com/linkedin/goavro/v2"
)

func TestEncode(t *testing.T) {
	schema, err := os.ReadFile("../../schema/movie_event.avsc")
	if err != nil {
		t.Fatal(err)
	}
	codec, err := goavro.NewCodec(string(schema))
	if err != nil {
		t.Fatal(err)
	}
	e := Event{
		EventID: "550e8400-e29b-41d4-a716-446655440000", UserID: "u", MovieID: "m",
		EventType: "VIEW_STARTED", Timestamp: time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC),
		DeviceType: "TV", SessionID: "s", ProgressSeconds: 0,
	}
	message, err := e.Encode(codec, 42)
	if err != nil {
		t.Fatal(err)
	}
	if message[0] != 0 || binary.BigEndian.Uint32(message[1:5]) != 42 {
		t.Fatalf("invalid schema-ID prefix: %v", message[:5])
	}
	decoded, _, err := codec.NativeFromBinary(message[5:])
	if err != nil {
		t.Fatal(err)
	}
	if decoded.(map[string]any)["user_id"] != e.UserID {
		t.Fatal("Avro round trip changed user_id")
	}
}

func TestDecodeJSON(t *testing.T) {
	valid := `{"event_id":"550e8400-e29b-41d4-a716-446655440000","user_id":"u","movie_id":"m","event_type":"VIEW_STARTED","timestamp":"2026-01-01T00:00:00Z","device_type":"TV","session_id":"s","progress_seconds":0}`
	if _, err := DecodeJSON([]byte(valid)); err != nil {
		t.Fatal(err)
	}
	if _, err := DecodeJSON([]byte(valid[:len(valid)-1] + `,"extra":1}`)); err == nil {
		t.Fatal("unknown field accepted")
	}
}
