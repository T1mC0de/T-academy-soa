package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"log"
	"time"

	"cinema/hw5/internal/retry"
	"github.com/minio/minio-go/v7"
)

type exportedMetric struct {
	Date         string    `json:"date"`
	Metric       string    `json:"metric"`
	Value        float64   `json:"value"`
	CalculatedAt time.Time `json:"calculated_at"`
}

func (a *app) export(ctx context.Context, date time.Time) error {
	day := date.Format(dateLayout)
	return retry.Do(ctx, 5, func() error {
		rows, err := a.db.QueryContext(ctx, `
SELECT date::text, metric, value, calculated_at
FROM daily_metrics
WHERE date = $1
ORDER BY metric`, day)
		if err != nil {
			return err
		}
		defer rows.Close()

		var metrics []exportedMetric
		for rows.Next() {
			var row exportedMetric
			if err := rows.Scan(&row.Date, &row.Metric, &row.Value, &row.CalculatedAt); err != nil {
				return err
			}
			metrics = append(metrics, row)
		}
		if err := rows.Err(); err != nil {
			return err
		}
		if len(metrics) == 0 {
			return fmt.Errorf("no metrics for %s", day)
		}
		data, err := json.Marshal(metrics)
		if err != nil {
			return err
		}
		key := "daily/" + day + "/aggregates.json"
		_, err = a.s3.PutObject(ctx, "movie-analytics", key, bytes.NewReader(data), int64(len(data)), minio.PutObjectOptions{ContentType: "application/json"})
		if err == nil {
			log.Printf("exported s3://movie-analytics/%s rows=%d", key, len(metrics))
		}
		return err
	})
}
