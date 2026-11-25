package main

import (
	"context"
	"encoding/json"
	"io"
	"log"
	"net/http"
	"os"
	"strings"
	"time"

	"cinema/hw5/internal/event"
	"cinema/hw5/internal/retry"
	"github.com/linkedin/goavro/v2"
	"github.com/segmentio/kafka-go"
)

type producer struct {
	writer   *kafka.Writer
	codec    *goavro.Codec
	schemaID uint32
}

func (p *producer) publish(ctx context.Context, e event.Event) error {
	value, err := e.Encode(p.codec, p.schemaID)
	if err != nil {
		return err
	}
	message := kafka.Message{Key: []byte(e.UserID), Value: value, Time: e.Timestamp}
	if err := retry.Do(ctx, 5, func() error { return p.writer.WriteMessages(ctx, message) }); err != nil {
		return err
	}
	log.Printf("published event_id=%s event_type=%s timestamp=%s", e.EventID, e.EventType, e.Timestamp.Format(time.RFC3339Nano))
	return nil
}

func (p *producer) handleEvent(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "POST required", http.StatusMethodNotAllowed)
		return
	}
	data, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 64<<10))
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	e, err := event.DecodeJSON(data)
	if err != nil {
		http.Error(w, err.Error(), http.StatusUnprocessableEntity)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 45*time.Second)
	defer cancel()
	if err := p.publish(ctx, e); err != nil {
		log.Printf("publish failed: %v", err)
		http.Error(w, "Kafka publication failed", http.StatusServiceUnavailable)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusCreated)
	json.NewEncoder(w).Encode(map[string]string{"event_id": e.EventID})
}

func healthcheck() {
	client := &http.Client{Timeout: 2 * time.Second}
	res, err := client.Get("http://localhost:8000/health")
	if err != nil || res.StatusCode != http.StatusOK {
		os.Exit(1)
	}
	res.Body.Close()
}

func main() {
	if len(os.Args) > 1 && os.Args[1] == "healthcheck" {
		healthcheck()
		return
	}
	schema, err := event.LoadSchema()
	if err != nil {
		log.Fatal(err)
	}
	codec, err := goavro.NewCodec(string(schema))
	if err != nil {
		log.Fatal(err)
	}
	id, version, err := registerSchema(context.Background(), schema)
	if err != nil {
		log.Fatal(err)
	}
	log.Printf("registered schema id=%d version=%d", id, version)
	brokers := strings.Split(os.Getenv("KAFKA_BOOTSTRAP_SERVERS"), ",")
	p := &producer{
		codec: codec, schemaID: id,
		writer: &kafka.Writer{
			Addr: kafka.TCP(brokers...), Topic: "movie-events", Balancer: &kafka.Hash{},
			RequiredAcks: kafka.RequireAll, BatchSize: 1, WriteTimeout: 20 * time.Second,
		},
	}
	defer p.writer.Close()
	if os.Getenv("GENERATE_EVENTS") == "true" {
		go p.generate(context.Background())
	}
	mux := http.NewServeMux()
	mux.HandleFunc("/events", p.handleEvent)
	mux.HandleFunc("/health", func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusOK) })
	log.Fatal(http.ListenAndServe(":8000", mux))
}
