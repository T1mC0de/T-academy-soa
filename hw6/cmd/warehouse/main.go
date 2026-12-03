package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"os"
	"os/signal"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/google/uuid"
	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/promauto"
	"github.com/prometheus/client_golang/prometheus/promhttp"
	"github.com/segmentio/kafka-go"
)

var (
	lag = promauto.NewGaugeVec(prometheus.GaugeOpts{
		Name: "consumer_lag", Help: "Latest Kafka offset minus committed offset.",
	}, []string{"partition"})
	processed = promauto.NewCounterVec(prometheus.CounterOpts{
		Name: "events_processed_total", Help: "Events applied and acknowledged.",
	}, []string{"event_type"})
	duration = promauto.NewHistogram(prometheus.HistogramOpts{
		Name: "event_processing_duration_seconds", Help: "Processing duration for each delivery attempt.",
	})
	writeErrors = promauto.NewCounter(prometheus.CounterOpts{
		Name: "cassandra_write_errors_total", Help: "Failed Cassandra write attempts.",
	})
)

func env(name, fallback string) string {
	if value := os.Getenv(name); value != "" {
		return value
	}
	return fallback
}

func sampleLag(ctx context.Context, client *kafka.Client) {
	ticker := time.NewTicker(3 * time.Second)
	defer ticker.Stop()
	previous := make(map[string]float64)
	for {
		request, cancel := context.WithTimeout(ctx, 4*time.Second)
		values, err := readLag(request, client)
		cancel()
		if err != nil && ctx.Err() == nil {
			log.Printf("read consumer lag: %v", err)
		}
		for partition := range previous {
			if _, exists := values[partition]; !exists {
				lag.DeleteLabelValues(partition)
			}
		}
		for partition, value := range values {
			lag.WithLabelValues(partition).Set(value)
		}
		previous = values
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}

func respond(w http.ResponseWriter, status int, body any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	if err := json.NewEncoder(w).Encode(body); err != nil {
		log.Printf("write HTTP response: %v", err)
	}
}

func producerHandler(sr *registry, writer *kafka.Writer) http.HandlerFunc {
	var lock sync.Mutex
	var lastGenerated int64
	return func(w http.ResponseWriter, r *http.Request) {
		input := &struct {
			Event
			Version int `json:"schema_version"`
		}{Version: 1}
		decoder := json.NewDecoder(http.MaxBytesReader(w, r.Body, 64<<10))
		decoder.DisallowUnknownFields()
		if err := decoder.Decode(&input); err != nil {
			respond(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
			return
		}
		if err := decoder.Decode(new(any)); !errors.Is(err, io.EOF) {
			respond(w, http.StatusBadRequest, map[string]string{"error": "expected one JSON object"})
			return
		}
		if input == nil {
			respond(w, http.StatusBadRequest, map[string]string{"error": "expected a JSON object"})
			return
		}
		if (input.Version != 1 && input.Version != 2) || (input.Version == 1 && input.Supplier != nil) {
			respond(w, http.StatusBadRequest, map[string]string{"error": "schema_version must be 1 or 2; supplier_id requires v2"})
			return
		}
		if input.ID == "" {
			input.ID = uuid.NewString()
		}
		if !validID(input.ID) {
			respond(w, http.StatusBadRequest, map[string]string{"error": "invalid event_id"})
			return
		}
		ctx, cancel := context.WithTimeout(r.Context(), 10*time.Second)
		defer cancel()
		s, err := sr.version(ctx, input.Version)
		if err != nil {
			log.Printf("load producer schema: %v", err)
			respond(w, http.StatusServiceUnavailable, map[string]string{"error": "Schema Registry unavailable"})
			return
		}

		lock.Lock()
		defer lock.Unlock()
		if input.At == 0 {
			lastGenerated = max(time.Now().UnixMilli(), lastGenerated+1)
			input.At = lastGenerated
		}
		payload, err := encode(input.Event, s)
		if err != nil {
			respond(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
			return
		}
		err = writer.WriteMessages(ctx, kafka.Message{Key: []byte(input.ID), Value: payload})
		if err != nil {
			log.Printf("publish event: %v", err)
			respond(w, http.StatusServiceUnavailable, map[string]string{"error": "could not publish to Kafka"})
			return
		}
		respond(w, http.StatusAccepted, map[string]any{"event_id": input.ID, "schema_version": input.Version})
	}
}

func runHTTP(ctx context.Context, mode string) error {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	var assigned atomic.Bool
	client := kafkaClient()
	mux := http.NewServeMux()
	mux.Handle("GET /metrics", promhttp.Handler())
	var db *store
	var workerErr <-chan error
	switch mode {
	case "producer":
		writer := kafkaWriter(topic)
		defer writer.Close()
		mux.HandleFunc("POST /events", producerHandler(newRegistry(), writer))
	case "consumer":
		session, err := openCassandra(keyspace)
		if err != nil {
			return err
		}
		defer session.Close()
		db = &store{session: session}
		for _, kind := range eventTypes {
			processed.WithLabelValues(kind)
		}
		done := make(chan error, 1)
		workerErr = done
		go func() { done <- consume(ctx, *db, &assigned) }()
		go sampleLag(ctx, client)
	case "lag-exporter":
		go sampleLag(ctx, client)
	}

	mux.HandleFunc("GET /health", func(w http.ResponseWriter, r *http.Request) {
		probe, cancel := context.WithTimeout(r.Context(), 5*time.Second)
		defer cancel()
		err := checkKafka(probe, client)
		if err == nil && db != nil {
			if !assigned.Load() {
				err = errors.New("Kafka partition is not assigned")
			} else {
				err = db.health(probe)
			}
		}
		if err != nil {
			respond(w, http.StatusServiceUnavailable, map[string]string{"status": "unavailable", "reason": err.Error()})
			return
		}
		respond(w, http.StatusOK, map[string]string{"status": "ok"})
	})

	server := &http.Server{Addr: ":8000", Handler: mux, ReadHeaderTimeout: 5 * time.Second, ReadTimeout: 10 * time.Second}
	serverErr := make(chan error, 1)
	go func() { serverErr <- server.ListenAndServe() }()
	select {
	case err := <-serverErr:
		return err
	case err := <-workerErr:
		return err
	case <-ctx.Done():
		shutdown, stop := context.WithTimeout(context.Background(), 5*time.Second)
		defer stop()
		err := server.Shutdown(shutdown)
		if workerErr != nil {
			select {
			case <-workerErr:
			case <-shutdown.Done():
			}
		}
		return err
	}
}

func healthcheck() error {
	client := http.Client{Timeout: 7 * time.Second}
	response, err := client.Get("http://127.0.0.1:8000/health")
	if err != nil {
		return err
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		return errors.New(response.Status)
	}
	return nil
}

func run(ctx context.Context, command string) error {
	switch command {
	case "producer", "consumer", "lag-exporter":
		return runHTTP(ctx, command)
	case "migrate":
		return migrate(ctx)
	case "kafka-init":
		return initKafka(ctx)
	case "healthcheck":
		return healthcheck()
	default:
		return fmt.Errorf("unknown command %q", command)
	}
}

func main() {
	if len(os.Args) != 2 {
		log.Fatal("usage: warehouse producer|consumer|lag-exporter|migrate|kafka-init|healthcheck")
	}
	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer cancel()
	if err := run(ctx, os.Args[1]); err != nil {
		log.Fatal(err)
	}
}
