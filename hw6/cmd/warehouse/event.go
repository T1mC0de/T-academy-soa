package main

import (
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"sync"
	"time"

	"github.com/linkedin/goavro/v2"
)

const subject = "warehouse-events-value"

const (
	received  = "PRODUCT_RECEIVED"
	shipped   = "PRODUCT_SHIPPED"
	moved     = "PRODUCT_MOVED"
	reserved  = "PRODUCT_RESERVED"
	released  = "PRODUCT_RELEASED"
	counted   = "INVENTORY_COUNTED"
	created   = "ORDER_CREATED"
	completed = "ORDER_COMPLETED"
)

var eventTypes = []string{received, shipped, moved, reserved, released, counted, created, completed}

type Event struct {
	ID       string  `json:"event_id"`
	Type     string  `json:"event_type"`
	At       int64   `json:"occurred_at"`
	Product  *string `json:"product_id"`
	Zone     *string `json:"zone_id"`
	From     *string `json:"from_zone_id"`
	To       *string `json:"to_zone_id"`
	Order    *string `json:"order_id"`
	Quantity *int64  `json:"quantity"`
	Count    *int64  `json:"counted_quantity"`
	Items    []Item  `json:"items"`
	Supplier *string `json:"supplier_id"`
}

type Item struct {
	Product  string `json:"product_id"`
	Zone     string `json:"zone_id"`
	Quantity int64  `json:"quantity"`
}

type rejected struct {
	code string
	text string
}

func (e *rejected) Error() string { return e.text }

func reject(code, format string, args ...any) error {
	return &rejected{code, fmt.Sprintf(format, args...)}
}

func invalid(format string, args ...any) error {
	return reject("VALIDATION_ERROR", format, args...)
}

type schema struct {
	ID      uint32 `json:"id"`
	Version int    `json:"version"`
	Subject string `json:"subject"`
	Text    string `json:"schema"`
	codec   *goavro.Codec
}

type registry struct {
	url       string
	client    http.Client
	mu        sync.Mutex
	byID      map[uint32]*schema
	byVersion map[int]*schema
}

func newRegistry() *registry {
	return &registry{
		url:    env("SCHEMA_REGISTRY_URL", "http://schema-registry:8081"),
		client: http.Client{Timeout: 4 * time.Second},
		byID:   make(map[uint32]*schema), byVersion: make(map[int]*schema),
	}
}

func (r *registry) request(ctx context.Context, method, path string, body, result any) error {
	var payload []byte
	if body != nil {
		var err error
		payload, err = json.Marshal(body)
		if err != nil {
			return err
		}
	}
	req, err := http.NewRequestWithContext(ctx, method, r.url+path, bytes.NewReader(payload))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/vnd.schemaregistry.v1+json")
	res, err := r.client.Do(req)
	if err != nil {
		return err
	}
	defer res.Body.Close()
	if res.StatusCode >= 300 {
		detail, _ := io.ReadAll(io.LimitReader(res.Body, 4096))
		if res.StatusCode == http.StatusNotFound {
			return reject("SCHEMA_ERROR", "Registry %s: %s", res.Status, detail)
		}
		return fmt.Errorf("registry %s: %s", res.Status, detail)
	}
	if result == nil {
		_, err = io.Copy(io.Discard, res.Body)
		return err
	}
	return json.NewDecoder(res.Body).Decode(result)
}

func (r *registry) register(ctx context.Context) error {
	if err := r.request(ctx, http.MethodPut, "/config/"+subject, map[string]string{"compatibility": "BACKWARD"}, nil); err != nil {
		return err
	}
	for version := 1; version <= 2; version++ {
		data, err := os.ReadFile(fmt.Sprintf("schemas/warehouse-event-v%d.avsc", version))
		if err != nil {
			return err
		}
		body := map[string]string{"schemaType": "AVRO", "schema": string(data)}
		var response schema
		if err := r.request(ctx, http.MethodPost, "/subjects/"+subject+"/versions", body, &response); err != nil {
			return err
		}
		s, err := r.version(ctx, version)
		if err != nil {
			return err
		}
		if response.ID != s.ID {
			return fmt.Errorf("schema v%d expected ID %d, got %d", version, s.ID, response.ID)
		}
	}
	return nil
}

func (r *registry) version(ctx context.Context, version int) (*schema, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if cached := r.byVersion[version]; cached != nil {
		return cached, nil
	}
	var s schema
	path := fmt.Sprintf("/subjects/%s/versions/%d", subject, version)
	if err := r.request(ctx, http.MethodGet, path, nil, &s); err != nil {
		return nil, err
	}
	codec, err := goavro.NewCodec(s.Text)
	if err != nil {
		return nil, err
	}
	s.codec = codec
	r.byVersion[version], r.byID[s.ID] = &s, &s
	return &s, nil
}

func (r *registry) lookup(ctx context.Context, id uint32) (*schema, error) {
	r.mu.Lock()
	cached := r.byID[id]
	r.mu.Unlock()
	if cached != nil {
		return cached, nil
	}
	var registrations []schema
	if err := r.request(ctx, http.MethodGet, fmt.Sprintf("/schemas/ids/%d/versions", id), nil, &registrations); err != nil {
		return nil, err
	}
	for _, entry := range registrations {
		if entry.Subject == subject && (entry.Version == 1 || entry.Version == 2) {
			return r.version(ctx, entry.Version)
		}
	}
	return nil, reject("SCHEMA_ERROR", "unsupported schema ID %d", id)
}

func union[T any](branch string, value *T) any {
	if value == nil {
		return nil
	}
	return goavro.Union(branch, *value)
}

func encode(e Event, s *schema) ([]byte, error) {
	items := make([]any, 0, len(e.Items))
	for _, item := range e.Items {
		items = append(items, map[string]any{"product_id": item.Product, "zone_id": item.Zone, "quantity": item.Quantity})
	}
	data := map[string]any{
		"event_id": e.ID, "event_type": e.Type, "occurred_at": e.At,
		"product_id": union("string", e.Product), "zone_id": union("string", e.Zone),
		"from_zone_id": union("string", e.From), "to_zone_id": union("string", e.To),
		"order_id": union("string", e.Order), "quantity": union("long", e.Quantity),
		"counted_quantity": union("long", e.Count), "items": items,
	}
	if s.Version == 2 {
		data["supplier_id"] = union("string", e.Supplier)
	}
	prefix := make([]byte, 5)
	binary.BigEndian.PutUint32(prefix[1:], s.ID)
	return s.codec.BinaryFromNative(prefix, data)
}

func fromUnion[T any](data any, branch string) *T {
	if data == nil {
		return nil
	}
	value := data.(map[string]any)[branch].(T)
	return &value
}

func (r *registry) decode(ctx context.Context, payload []byte) (Event, int, error) {
	if len(payload) < 5 || payload[0] != 0 {
		return Event{}, 0, reject("DESERIALIZATION_ERROR", "invalid Confluent Avro envelope")
	}
	s, err := r.lookup(ctx, binary.BigEndian.Uint32(payload[1:5]))
	if err != nil {
		return Event{}, 0, err
	}
	record, rest, err := s.codec.NativeFromBinary(payload[5:])
	if err != nil || len(rest) != 0 {
		if err == nil {
			err = errors.New("trailing bytes after Avro record")
		}
		return Event{}, s.Version, reject("DESERIALIZATION_ERROR", "%s", err)
	}
	data := record.(map[string]any)
	e := Event{
		ID: data["event_id"].(string), Type: data["event_type"].(string), At: data["occurred_at"].(int64),
		Product: fromUnion[string](data["product_id"], "string"), Zone: fromUnion[string](data["zone_id"], "string"),
		From: fromUnion[string](data["from_zone_id"], "string"), To: fromUnion[string](data["to_zone_id"], "string"),
		Order: fromUnion[string](data["order_id"], "string"), Quantity: fromUnion[int64](data["quantity"], "long"),
		Count: fromUnion[int64](data["counted_quantity"], "long"),
	}
	e.Items = make([]Item, 0, len(data["items"].([]any)))
	for _, v := range data["items"].([]any) {
		item := v.(map[string]any)
		e.Items = append(e.Items, Item{item["product_id"].(string), item["zone_id"].(string), item["quantity"].(int64)})
	}
	if s.Version == 2 {
		e.Supplier = fromUnion[string](data["supplier_id"], "string")
	}
	return e, s.Version, nil
}
