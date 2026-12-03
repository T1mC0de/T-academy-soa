package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	"github.com/segmentio/kafka-go"
)

const (
	topic = "warehouse-events"
	dlq   = "warehouse-events-dlq"
	group = "warehouse-state-consumer"
)

var brokers = strings.Split(env("KAFKA_BOOTSTRAP_SERVERS", "kafka:9092"), ",")

func kafkaClient() *kafka.Client {
	return &kafka.Client{Addr: kafka.TCP(brokers...), Timeout: 3 * time.Second}
}

func topicPartitions(ctx context.Context, client *kafka.Client) ([]kafka.Partition, error) {
	resp, err := client.Metadata(ctx, &kafka.MetadataRequest{Topics: []string{topic}})
	if err != nil {
		return nil, err
	}
	for _, t := range resp.Topics {
		if t.Name != topic {
			continue
		}
		if t.Error != nil {
			return nil, t.Error
		}
		for _, p := range t.Partitions {
			if p.Error != nil {
				return nil, p.Error
			}
			if p.Leader.Host == "" {
				return nil, fmt.Errorf("partition %d has no leader", p.ID)
			}
		}
		if len(t.Partitions) > 0 {
			return t.Partitions, nil
		}
	}
	return nil, fmt.Errorf("%s has no partitions", topic)
}

func checkKafka(ctx context.Context, client *kafka.Client) error {
	// Metadata can be cached by kafka-go. Asking the leader for an offset
	// verifies that the partition still responds.
	offsets, err := client.ListOffsets(ctx, &kafka.ListOffsetsRequest{
		Topics: map[string][]kafka.OffsetRequest{topic: {kafka.LastOffsetOf(0)}},
	})
	if err != nil {
		return err
	}
	partitions := offsets.Topics[topic]
	if len(partitions) != 1 {
		return fmt.Errorf("%s partition 0 did not report an offset", topic)
	}
	return partitions[0].Error
}

func initKafka(ctx context.Context) error {
	client := kafkaClient()
	resp, err := client.CreateTopics(ctx, &kafka.CreateTopicsRequest{Topics: []kafka.TopicConfig{
		{Topic: topic, NumPartitions: 1, ReplicationFactor: 1, ConfigEntries: []kafka.ConfigEntry{{ConfigName: "retention.ms", ConfigValue: "-1"}}},
		{Topic: dlq, NumPartitions: 1, ReplicationFactor: 1},
	}})
	if err != nil {
		return err
	}
	for name, topicErr := range resp.Errors {
		if topicErr != nil && !errors.Is(topicErr, kafka.TopicAlreadyExists) {
			return fmt.Errorf("create %s: %w", name, topicErr)
		}
	}
	deadline, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	for {
		partitions, err := topicPartitions(deadline, client)
		if err == nil {
			if len(partitions) != 1 {
				return fmt.Errorf("%s must have exactly one partition", topic)
			}
			break
		}
		if deadline.Err() != nil {
			return err
		}
		time.Sleep(time.Second)
	}
	return newRegistry().register(ctx)
}

func kafkaWriter(name string) *kafka.Writer {
	return &kafka.Writer{
		Addr: kafka.TCP(brokers...), Topic: name, RequiredAcks: kafka.RequireAll,
		BatchTimeout: 5 * time.Millisecond, WriteTimeout: 3 * time.Second, MaxAttempts: 2,
		Balancer: &kafka.Hash{},
	}
}

func writeDLQ(ctx context.Context, writer *kafka.Writer, msg kafka.Message, original *Event, version int, failure *rejected) error {
	headers := make([]map[string]any, 0, len(msg.Headers))
	for _, header := range msg.Headers {
		headers = append(headers, map[string]any{"key": header.Key, "value_base64": header.Value})
	}
	metadata := map[string]any{
		"topic": msg.Topic, "partition": msg.Partition, "offset": msg.Offset,
		"timestamp_ms": msg.Time.UnixMilli(), "key_base64": msg.Key, "headers": headers,
	}
	value, err := json.Marshal(map[string]any{
		"original_event": original, "original_value_base64": msg.Value, "schema_version": version,
		"error_reason": failure.text, "error_code": failure.code, "failed_at": time.Now().UTC(),
		"kafka_metadata": metadata,
	})
	if err != nil {
		return err
	}
	key := fmt.Sprintf("%s:%d:%d", msg.Topic, msg.Partition, msg.Offset)
	return writer.WriteMessages(ctx, kafka.Message{Key: []byte(key), Value: value})
}

type outcome struct {
	id, kind, status string
}

func process(ctx context.Context, db store, sr *registry, writer *kafka.Writer, msg kafka.Message) (outcome, error) {
	saved, err := db.intent(ctx, msg.Partition, msg.Offset)
	if err != nil {
		return outcome{}, err
	}
	if saved != nil {
		return outcome{saved.ID, saved.Type, "applied"}, db.apply(ctx, msg.Partition, msg.Offset, saved)
	}

	e, version, err := sr.decode(ctx, msg.Value)
	var original *Event
	if err == nil {
		original = &e
		if validID(e.ID) {
			duplicate, err := db.processed(ctx, e.ID)
			if err != nil {
				return outcome{}, err
			}
			if duplicate {
				return outcome{e.ID, e.Type, "duplicate"}, nil
			}
		}
		var next *plan
		next, err = buildPlan(ctx, db, e, version)
		if err == nil {
			if next == nil {
				return outcome{e.ID, e.Type, "out_of_order"}, nil
			}
			saved, err := db.save(ctx, msg.Partition, msg.Offset, next)
			if err != nil {
				return outcome{}, err
			}
			if saved == nil {
				return outcome{}, errors.New("saved intent is not available")
			}
			return outcome{saved.ID, saved.Type, "applied"}, db.apply(ctx, msg.Partition, msg.Offset, saved)
		}
	}
	var failure *rejected
	if !errors.As(err, &failure) {
		return outcome{}, err
	}
	if err := writeDLQ(ctx, writer, msg, original, version, failure); err != nil {
		return outcome{}, err
	}
	log.Printf("DLQ partition=%d offset=%d code=%s reason=%s", msg.Partition, msg.Offset, failure.code, failure)
	return outcome{e.ID, e.Type, "dlq"}, nil
}

func consume(ctx context.Context, db store, assigned *atomic.Bool) error {
	cg, err := kafka.NewConsumerGroup(kafka.ConsumerGroupConfig{
		ID: group, Brokers: brokers, Topics: []string{topic}, StartOffset: kafka.FirstOffset,
		SessionTimeout: 10 * time.Second, HeartbeatInterval: 2 * time.Second,
	})
	if err != nil {
		return err
	}
	defer cg.Close()
	sr, writer := newRegistry(), kafkaWriter(dlq)
	defer writer.Close()

	for {
		generation, err := cg.Next(ctx)
		if ctx.Err() != nil {
			return nil
		}
		if err != nil {
			log.Printf("join Kafka group: %v", err)
			continue
		}
		for _, assignment := range generation.Assignments[topic] {
			generation.Start(func(genCtx context.Context) {
				reader := kafka.NewReader(kafka.ReaderConfig{
					Brokers: brokers, Topic: topic, Partition: assignment.ID, MinBytes: 1,
					MaxBytes: 1 << 20, MaxWait: 500 * time.Millisecond, QueueCapacity: 1,
				})
				defer reader.Close()
				if err := reader.SetOffset(assignment.Offset); err != nil {
					log.Printf("Kafka set offset: %v", err)
					return
				}
				assigned.Store(true)
				defer assigned.Store(false)
				for genCtx.Err() == nil {
					msg, err := reader.FetchMessage(genCtx)
					if err != nil {
						if genCtx.Err() == nil {
							log.Printf("Kafka fetch: %v", err)
						}
						return
					}
					result, err := processDelivery(genCtx, db, sr, writer, msg)
					if err != nil || genCtx.Err() != nil {
						return
					}
					offsets := map[string]map[int]int64{topic: {msg.Partition: msg.Offset + 1}}
					if err := generation.CommitOffsets(offsets); err != nil {
						log.Printf("commit partition=%d offset=%d: %v", msg.Partition, msg.Offset, err)
						return
					}
					if result.status == "applied" {
						processed.WithLabelValues(result.kind).Inc()
					}
					log.Printf("event_id=%s event_type=%s offset=%d partition=%d outcome=%s",
						result.id, result.kind, msg.Offset, msg.Partition, result.status)
				}
			})
		}
	}
}

func processDelivery(ctx context.Context, db store, sr *registry, writer *kafka.Writer, msg kafka.Message) (outcome, error) {
	for {
		start := time.Now()
		attempt, cancel := context.WithTimeout(ctx, 10*time.Second)
		result, err := process(attempt, db, sr, writer, msg)
		cancel()
		duration.Observe(time.Since(start).Seconds())
		if err == nil {
			return result, nil
		}
		log.Printf("retry partition=%d offset=%d: %v", msg.Partition, msg.Offset, err)
		select {
		case <-ctx.Done():
			return outcome{}, ctx.Err()
		case <-time.After(time.Second):
		}
	}
}

func readLag(ctx context.Context, client *kafka.Client) (map[string]float64, error) {
	partitions, err := topicPartitions(ctx, client)
	if err != nil {
		return nil, err
	}
	ids := make([]int, 0, len(partitions))
	requests := make([]kafka.OffsetRequest, 0, len(partitions)*2)
	for _, p := range partitions {
		ids = append(ids, p.ID)
		requests = append(requests, kafka.FirstOffsetOf(p.ID), kafka.LastOffsetOf(p.ID))
	}
	commits, err := client.OffsetFetch(ctx, &kafka.OffsetFetchRequest{GroupID: group, Topics: map[string][]int{topic: ids}})
	if err != nil {
		return nil, err
	}
	if commits.Error != nil && !errors.Is(commits.Error, kafka.GroupIdNotFound) {
		return nil, commits.Error
	}

	offsets := make(map[int]int64)
	for _, commit := range commits.Topics[topic] {
		if commit.Error != nil {
			return nil, commit.Error
		}
		offsets[commit.Partition] = commit.CommittedOffset
	}
	bounds, err := client.ListOffsets(ctx, &kafka.ListOffsetsRequest{Topics: map[string][]kafka.OffsetRequest{topic: requests}})
	if err != nil {
		return nil, err
	}
	result := make(map[string]float64)
	for _, p := range bounds.Topics[topic] {
		if p.Error != nil {
			return nil, p.Error
		}
		committed, ok := offsets[p.Partition]
		if !ok || committed < p.FirstOffset {
			committed = p.FirstOffset
		}
		result[strconv.Itoa(p.Partition)] = float64(max(0, p.LastOffset-committed))
	}
	return result, nil
}
