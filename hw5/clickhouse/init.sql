CREATE DATABASE IF NOT EXISTS analytics;

CREATE TABLE IF NOT EXISTS analytics.raw_events
(
    event_id String,
    user_id String,
    movie_id String,
    event_type LowCardinality(String),
    timestamp DateTime64(3, 'UTC'),
    event_date Date MATERIALIZED toDate(timestamp),
    device_type LowCardinality(String),
    session_id String,
    progress_seconds Int32
)
ENGINE = ReplacingMergeTree
PARTITION BY toYYYYMM(timestamp)
ORDER BY (event_date, event_id);

CREATE TABLE IF NOT EXISTS analytics.kafka_events
(
    event_id String,
    user_id String,
    movie_id String,
    event_type String,
    timestamp DateTime64(3, 'UTC'),
    device_type String,
    session_id String,
    progress_seconds Int32
)
ENGINE = Kafka
SETTINGS kafka_broker_list = 'kafka-1:9092,kafka-2:9092',
         kafka_topic_list = 'movie-events',
         kafka_group_name = 'clickhouse-movie-events-v1',
         kafka_format = 'AvroConfluent',
         format_avro_schema_registry_url = 'http://schema-registry:8081',
         kafka_num_consumers = 3,
         kafka_thread_per_consumer = 1,
         kafka_handle_error_mode = 'stream';

CREATE MATERIALIZED VIEW IF NOT EXISTS analytics.events_ingest TO analytics.raw_events AS
SELECT event_id, user_id, movie_id, event_type,
       timestamp,
       device_type, session_id, progress_seconds
FROM analytics.kafka_events;

CREATE TABLE IF NOT EXISTS analytics.daily_metrics
(
    date Date,
    metric String,
    value Float64,
    calculated_at DateTime64(3, 'UTC')
)
ENGINE = ReplacingMergeTree(calculated_at)
PARTITION BY toYYYYMM(date)
ORDER BY (date, metric);

CREATE TABLE IF NOT EXISTS analytics.daily_top_movies
(
    date Date,
    movie_id String,
    views UInt64,
    rank UInt32,
    calculated_at DateTime64(3, 'UTC')
)
ENGINE = ReplacingMergeTree(calculated_at)
PARTITION BY toYYYYMM(date)
ORDER BY (date, movie_id);

CREATE TABLE IF NOT EXISTS analytics.cohort_retention
(
    cohort_date Date,
    day UInt8,
    cohort_size UInt64,
    returned UInt64,
    retention_pct Float64,
    calculated_at DateTime64(3, 'UTC')
)
ENGINE = ReplacingMergeTree(calculated_at)
PARTITION BY toYYYYMM(cohort_date)
ORDER BY (cohort_date, day);
