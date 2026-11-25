package integration

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/minio/minio-go/v7"
	"github.com/minio/minio-go/v7/pkg/credentials"
)

func postJSON(t *testing.T, url string, data map[string]any) {
	t.Helper()
	buf, err := json.Marshal(data)
	if err != nil {
		t.Fatal(err)
	}
	res, err := (&http.Client{Timeout: 45 * time.Second}).Post(url, "application/json", strings.NewReader(string(buf)))
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	if res.StatusCode != 201 {
		body, _ := io.ReadAll(res.Body)
		t.Fatalf("POST %s: %d %s", url, res.StatusCode, body)
	}
}

func postAction(t *testing.T, url string) {
	t.Helper()
	req, _ := http.NewRequest(http.MethodPost, url, nil)
	res, err := (&http.Client{Timeout: 60 * time.Second}).Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	if res.StatusCode != 200 {
		body, _ := io.ReadAll(res.Body)
		t.Fatalf("POST %s: %d %s", url, res.StatusCode, body)
	}
}

func query(t *testing.T, url, sql string) string {
	t.Helper()
	res, err := (&http.Client{Timeout: 15 * time.Second}).Post(url, "text/plain", strings.NewReader(sql))
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	data, _ := io.ReadAll(res.Body)
	if res.StatusCode != 200 {
		t.Fatalf("ClickHouse: %d %s", res.StatusCode, data)
	}
	return strings.TrimSpace(string(data))
}

func TestCohortAggregationAndS3Export(t *testing.T) {
	producer := os.Getenv("TEST_PRODUCER_URL")
	clickhouse := os.Getenv("TEST_CLICKHOUSE_URL")
	aggregator := os.Getenv("TEST_AGGREGATOR_URL")
	s3Endpoint := os.Getenv("TEST_S3_ENDPOINT")
	if producer == "" || clickhouse == "" || aggregator == "" || s3Endpoint == "" {
		t.Skip("run with make test")
	}
	day7 := time.Now().UTC().Truncate(24 * time.Hour)
	day0 := day7.AddDate(0, 0, -7)
	userA := "cohort-a-" + uuid()
	userB := "cohort-b-" + uuid()
	ids := make([]string, 0, 4)
	for _, item := range []struct {
		user string
		date time.Time
	}{{userA, day0}, {userB, day0}, {userA, day0.AddDate(0, 0, 1)}, {userA, day7}} {
		id := uuid()
		ids = append(ids, id)
		postJSON(t, producer+"/events", map[string]any{"event_id": id, "user_id": item.user, "movie_id": "cohort-movie", "event_type": "VIEW_STARTED", "timestamp": item.date.Add(10 * time.Hour).Format(time.RFC3339), "device_type": "DESKTOP", "session_id": uuid(), "progress_seconds": 0})
	}
	quoted := make([]string, len(ids))
	for i, id := range ids {
		quoted[i] = "'" + id + "'"
	}
	deadline := time.Now().Add(90 * time.Second)
	for {
		count := query(t, clickhouse, "SELECT count() FROM analytics.raw_events FINAL WHERE event_id IN ("+strings.Join(quoted, ",")+")")
		if count == "4" {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("only %s/4 cohort events reached ClickHouse", count)
		}
		time.Sleep(time.Second)
	}
	base := day0.Format("2006-01-02")
	postAction(t, aggregator+"/recalculate?date="+base)
	postAction(t, aggregator+"/recalculate?date="+day7.Format("2006-01-02"))
	got := query(t, clickhouse, fmt.Sprintf("SELECT retention_pct FROM analytics.cohort_retention FINAL WHERE cohort_date='%s' AND day=7", base))
	pct, err := strconv.ParseFloat(got, 64)
	if err != nil {
		t.Fatal(err)
	}
	if pct != 50 {
		t.Fatalf("D7 retention = %v, want 50", pct)
	}
	postAction(t, aggregator+"/export?date="+base)
	s3, err := minio.New(s3Endpoint, &minio.Options{Creds: credentials.NewStaticV4("cinema", "cinema-secret", ""), Secure: false})
	if err != nil {
		t.Fatal(err)
	}
	object, err := s3.GetObject(context.Background(), "movie-analytics", "daily/"+base+"/aggregates.json", minio.GetObjectOptions{})
	if err != nil {
		t.Fatal(err)
	}
	defer object.Close()
	var records []struct {
		Date         string    `json:"date"`
		Metric       string    `json:"metric"`
		Value        float64   `json:"value"`
		CalculatedAt time.Time `json:"calculated_at"`
	}
	if err := json.NewDecoder(object).Decode(&records); err != nil {
		t.Fatal(err)
	}
	foundDAU, foundD7 := false, false
	for _, record := range records {
		if record.Date != base || record.CalculatedAt.IsZero() {
			t.Fatalf("bad export date: %v", record)
		}
		if record.Metric == "dau" {
			foundDAU = true
		}
		if record.Metric == "retention_d7_pct" {
			if record.Value != 50 {
				t.Fatalf("bad exported D7: %v", record)
			}
			foundD7 = true
		}
	}
	if !foundDAU || !foundD7 {
		t.Fatalf("export missing DAU or D7: %v", records)
	}
}
