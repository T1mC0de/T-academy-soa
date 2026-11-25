package main

import (
	"context"
	"database/sql"
	"encoding/json"
	"log"
	"net/http"
	"os"
	"sync"
	"time"

	"cinema/hw5/internal/retry"
	_ "github.com/jackc/pgx/v5/stdlib"
	"github.com/minio/minio-go/v7"
	"github.com/minio/minio-go/v7/pkg/credentials"
)

type app struct {
	db    *sql.DB
	s3    *minio.Client
	chURL string
	mu    sync.Mutex
}

func newApp(ctx context.Context) (*app, error) {
	db, err := sql.Open("pgx", os.Getenv("POSTGRES_DSN"))
	if err != nil {
		return nil, err
	}
	if err := retry.Do(ctx, 15, func() error { return db.PingContext(ctx) }); err != nil {
		db.Close()
		return nil, err
	}
	s3, err := minio.New(os.Getenv("S3_ENDPOINT"), &minio.Options{
		Creds: credentials.NewStaticV4(os.Getenv("S3_ACCESS_KEY"), os.Getenv("S3_SECRET_KEY"), ""),
	})
	if err != nil {
		db.Close()
		return nil, err
	}
	if err := retry.Do(ctx, 15, func() error {
		exists, err := s3.BucketExists(ctx, "movie-analytics")
		if err != nil || exists {
			return err
		}
		return s3.MakeBucket(ctx, "movie-analytics", minio.MakeBucketOptions{})
	}); err != nil {
		db.Close()
		return nil, err
	}
	a := &app{db: db, s3: s3, chURL: os.Getenv("CLICKHOUSE_URL")}
	if err := retry.Do(ctx, 15, func() error {
		_, err := a.clickhouse(ctx, "SELECT 1")
		return err
	}); err != nil {
		db.Close()
		return nil, err
	}
	return a, nil
}

func (a *app) runSchedule(ctx context.Context, interval time.Duration) {
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		today := time.Now().UTC()
		for _, date := range []time.Time{today.AddDate(0, 0, -1), today} {
			if _, err := a.calculate(ctx, date); err != nil {
				log.Printf("scheduled aggregation failed date=%s: %v", date.Format(dateLayout), err)
			}
		}
		// D1 and D7 change after the original daily export.
		for age := 1; age <= 8; age++ {
			date := today.AddDate(0, 0, -age)
			var exists bool
			err := a.db.QueryRowContext(ctx, "SELECT EXISTS(SELECT 1 FROM daily_metrics WHERE date=$1)", date.Format(dateLayout)).Scan(&exists)
			if err != nil {
				log.Printf("scheduled export lookup failed: %v", err)
				continue
			}
			if exists {
				if err := a.export(ctx, date); err != nil {
					log.Printf("scheduled export failed date=%s: %v", date.Format(dateLayout), err)
				}
			}
		}
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}

func requestDate(w http.ResponseWriter, r *http.Request) (time.Time, bool) {
	date, err := time.Parse(dateLayout, r.URL.Query().Get("date"))
	if err != nil {
		http.Error(w, "date must be YYYY-MM-DD", http.StatusBadRequest)
		return time.Time{}, false
	}
	return date, true
}

func (a *app) handleRecalculate(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "POST required", http.StatusMethodNotAllowed)
		return
	}
	date, ok := requestDate(w, r)
	if !ok {
		return
	}
	processed, err := a.calculate(r.Context(), date)
	if err != nil {
		log.Printf("recalculation failed: %v", err)
		http.Error(w, err.Error(), http.StatusServiceUnavailable)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(map[string]any{"date": date.Format(dateLayout), "processed": processed})
}

func (a *app) handleExport(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "POST required", http.StatusMethodNotAllowed)
		return
	}
	date, ok := requestDate(w, r)
	if !ok {
		return
	}
	if err := a.export(r.Context(), date); err != nil {
		log.Printf("export failed: %v", err)
		http.Error(w, err.Error(), http.StatusServiceUnavailable)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(map[string]string{"key": "daily/" + date.Format(dateLayout) + "/aggregates.json"})
}

func main() {
	if len(os.Args) > 1 && os.Args[1] == "healthcheck" {
		res, err := (&http.Client{Timeout: 2 * time.Second}).Get("http://localhost:8000/health")
		if err != nil || res.StatusCode != http.StatusOK {
			os.Exit(1)
		}
		res.Body.Close()
		return
	}
	a, err := newApp(context.Background())
	if err != nil {
		log.Fatal(err)
	}
	defer a.db.Close()
	interval, err := time.ParseDuration(os.Getenv("AGGREGATION_INTERVAL"))
	if err != nil || interval <= 0 {
		interval = 5 * time.Minute
	}
	go a.runSchedule(context.Background(), interval)
	mux := http.NewServeMux()
	mux.HandleFunc("/health", func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusOK) })
	mux.HandleFunc("/recalculate", a.handleRecalculate)
	mux.HandleFunc("/export", a.handleExport)
	log.Fatal(http.ListenAndServe(":8000", mux))
}
