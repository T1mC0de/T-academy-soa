package integration

import (
	"bytes"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"strings"
	"testing"
	"time"
)

func uuid() string {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		panic(err)
	}
	b[6] = (b[6] & 0x0f) | 0x40
	b[8] = (b[8] & 0x3f) | 0x80
	s := hex.EncodeToString(b[:])
	return s[:8] + "-" + s[8:12] + "-" + s[12:16] + "-" + s[16:20] + "-" + s[20:]
}

func TestProducerKafkaClickHouse(t *testing.T) {
	producer := os.Getenv("TEST_PRODUCER_URL")
	clickhouse := os.Getenv("TEST_CLICKHOUSE_URL")
	if producer == "" || clickhouse == "" {
		t.Skip("run with make test")
	}
	id := uuid()
	user := "integration-" + id
	stamp := time.Now().UTC().Truncate(time.Millisecond)
	event := map[string]any{"event_id": id, "user_id": user, "movie_id": "movie-integration", "event_type": "VIEW_STARTED", "timestamp": stamp.Format("2006-01-02T15:04:05.000Z"), "device_type": "TV", "session_id": uuid(), "progress_seconds": 0}
	data, _ := json.Marshal(event)
	request, err := http.NewRequest("POST", producer+"/events", bytes.NewReader(data))
	if err != nil {
		t.Fatal(err)
	}
	request.Header.Set("Content-Type", "application/json")
	response, err := (&http.Client{Timeout: 30 * time.Second}).Do(request)
	if err != nil {
		t.Fatal(err)
	}
	body, _ := io.ReadAll(response.Body)
	response.Body.Close()
	if response.StatusCode != 201 {
		t.Fatalf("producer status %d: %s", response.StatusCode, body)
	}
	var accepted struct {
		EventID string `json:"event_id"`
	}
	if err := json.Unmarshal(body, &accepted); err != nil {
		t.Fatal(err)
	}
	if accepted.EventID != id {
		t.Fatalf("event_id = %q, want %q", accepted.EventID, id)
	}
	query := fmt.Sprintf("SELECT event_id,user_id,movie_id,event_type,device_type,session_id,progress_seconds,toString(timestamp) AS timestamp FROM analytics.raw_events FINAL WHERE event_id='%s' FORMAT JSONEachRow", id)
	deadline := time.Now().Add(90 * time.Second)
	for time.Now().Before(deadline) {
		res, err := (&http.Client{Timeout: 10 * time.Second}).Post(clickhouse, "text/plain", strings.NewReader(query))
		if err == nil {
			raw, _ := io.ReadAll(res.Body)
			res.Body.Close()
			if res.StatusCode == 200 && len(raw) > 0 {
				var actual map[string]any
				if err := json.Unmarshal(raw, &actual); err != nil {
					t.Fatal(err)
				}
				for _, key := range []string{"event_id", "user_id", "movie_id", "event_type", "device_type", "session_id", "progress_seconds"} {
					if fmt.Sprint(actual[key]) != fmt.Sprint(event[key]) {
						t.Errorf("%s: got %v, want %v", key, actual[key], event[key])
					}
				}
				stored, err := time.ParseInLocation("2006-01-02 15:04:05.000", fmt.Sprint(actual["timestamp"]), time.UTC)
				if err != nil {
					t.Fatal(err)
				}
				if !stored.Equal(stamp) {
					t.Errorf("timestamp: got %s, want %s", stored, stamp)
				}
				return
			}
		}
		time.Sleep(time.Second)
	}
	t.Fatal("event did not appear in ClickHouse within 90 seconds")
}
