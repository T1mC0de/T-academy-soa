CREATE TABLE IF NOT EXISTS daily_metrics (
    date date NOT NULL,
    metric text NOT NULL,
    value double precision NOT NULL,
    calculated_at timestamptz NOT NULL,
    PRIMARY KEY (date, metric)
);
CREATE INDEX IF NOT EXISTS daily_metrics_metric_date_idx ON daily_metrics(metric, date);
