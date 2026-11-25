package main

import (
	"context"
	"fmt"
	"log"
	"time"

	"cinema/hw5/internal/retry"
)

type metric struct {
	Date         string  `json:"date"`
	Metric       string  `json:"metric"`
	Value        float64 `json:"value"`
	CalculatedAt string  `json:"calculated_at"`
}

type summary struct {
	DAU       uint64  `json:"dau"`
	Started   uint64  `json:"started"`
	Finished  uint64  `json:"finished"`
	AvgWatch  float64 `json:"avg_watch"`
	Processed uint64  `json:"processed"`
}

type movie struct {
	MovieID string `json:"movie_id"`
	Views   uint64 `json:"views"`
}

type movieRow struct {
	Date         string `json:"date"`
	MovieID      string `json:"movie_id"`
	Views        uint64 `json:"views"`
	Rank         uint32 `json:"rank"`
	CalculatedAt string `json:"calculated_at"`
}

type cohortSize struct {
	CohortDate string `json:"cohort_date"`
	Size       uint64 `json:"cohort_size"`
}

type cohortReturn struct {
	CohortDate string `json:"cohort_date"`
	Day        uint8  `json:"day"`
	Returned   uint64 `json:"returned"`
}

type cohortRow struct {
	CohortDate   string  `json:"cohort_date"`
	Day          uint8   `json:"day"`
	CohortSize   uint64  `json:"cohort_size"`
	Returned     uint64  `json:"returned"`
	RetentionPct float64 `json:"retention_pct"`
	CalculatedAt string  `json:"calculated_at"`
}

const dateLayout = "2006-01-02"
const timestampLayout = "2006-01-02 15:04:05.000"

func (a *app) calculate(ctx context.Context, target time.Time) (int, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	startedAt := time.Now()
	date := target.Format(dateLayout)
	calculatedAt := startedAt.UTC().Format(timestampLayout)
	log.Printf("aggregation started date=%s", date)

	stats, err := a.dailySummary(ctx, date)
	if err != nil {
		return 0, err
	}
	metrics := []metric{
		{date, "dau", float64(stats.DAU), calculatedAt},
		{date, "avg_watch_seconds", stats.AvgWatch, calculatedAt},
		{date, "view_conversion_pct", conversion(stats.Started, stats.Finished), calculatedAt},
		{date, "retention_d1_pct", 0, calculatedAt},
		{date, "retention_d7_pct", 0, calculatedAt},
	}

	movies, movieMetrics, err := a.topMovies(ctx, date, calculatedAt)
	if err != nil {
		return 0, err
	}
	metrics = append(metrics, movieMetrics...)
	cohorts, retentionMetrics, err := a.cohortRetention(ctx, target, calculatedAt)
	if err != nil {
		return 0, err
	}
	metrics = append(metrics, retentionMetrics...)

	if err := insertRows(ctx, a, "daily_metrics", metrics); err != nil {
		return 0, err
	}
	if err := insertRows(ctx, a, "daily_top_movies", movies); err != nil {
		return 0, err
	}
	if err := insertRows(ctx, a, "cohort_retention", cohorts); err != nil {
		return 0, err
	}
	if err := a.savePostgres(ctx, date, metrics); err != nil {
		return 0, err
	}
	log.Printf("aggregation finished date=%s raw_records=%d duration=%s", date, stats.Processed, time.Since(startedAt))
	return int(stats.Processed), nil
}

func conversion(started, finished uint64) float64 {
	if started == 0 {
		return 0
	}
	return 100 * float64(finished) / float64(started)
}

func (a *app) dailySummary(ctx context.Context, date string) (summary, error) {
	query := fmt.Sprintf(`
SELECT
    uniqExact(user_id) AS dau,
    countIf(event_type = 'VIEW_STARTED') AS started,
    countIf(event_type = 'VIEW_FINISHED') AS finished,
    if(finished = 0, 0, avgIf(progress_seconds, event_type = 'VIEW_FINISHED')) AS avg_watch,
    count() AS processed
FROM analytics.raw_events FINAL
WHERE event_date = '%s'`, date)
	rows, err := queryRows[summary](ctx, a, query)
	if err != nil {
		return summary{}, err
	}
	if len(rows) != 1 {
		return summary{}, fmt.Errorf("daily summary returned %d rows", len(rows))
	}
	return rows[0], nil
}

func (a *app) topMovies(ctx context.Context, date, calculatedAt string) ([]movieRow, []metric, error) {
	query := fmt.Sprintf(`
SELECT movie_id, countIf(event_type = 'VIEW_STARTED') AS views
FROM analytics.raw_events FINAL
WHERE event_date = '%s'
GROUP BY movie_id
HAVING views > 0
ORDER BY views DESC, movie_id`, date)
	rows, err := queryRows[movie](ctx, a, query)
	if err != nil {
		return nil, nil, err
	}
	movies := make([]movieRow, 0, len(rows))
	metrics := make([]metric, 0, len(rows))
	for rank, row := range rows {
		movies = append(movies, movieRow{date, row.MovieID, row.Views, uint32(rank + 1), calculatedAt})
		metrics = append(metrics, metric{date, "movie_views:" + row.MovieID, float64(row.Views), calculatedAt})
	}
	return movies, metrics, nil
}

func (a *app) cohortRetention(ctx context.Context, target time.Time, calculatedAt string) ([]cohortRow, []metric, error) {
	date := target.Format(dateLayout)
	firstDate := target.AddDate(0, 0, -7).Format(dateLayout)
	sizeQuery := fmt.Sprintf(`
SELECT cohort_date, count() AS cohort_size
FROM (
    SELECT user_id, min(event_date) AS cohort_date
    FROM analytics.raw_events FINAL
    WHERE event_type = 'VIEW_STARTED'
    GROUP BY user_id
)
WHERE cohort_date BETWEEN '%s' AND '%s'
GROUP BY cohort_date`, firstDate, date)
	sizes, err := queryRows[cohortSize](ctx, a, sizeQuery)
	if err != nil {
		return nil, nil, err
	}
	returnQuery := fmt.Sprintf(`
WITH
    first_views AS (
        SELECT user_id, min(event_date) AS cohort_date
        FROM analytics.raw_events FINAL
        WHERE event_type = 'VIEW_STARTED'
        GROUP BY user_id
    ),
    active AS (
        SELECT DISTINCT user_id, event_date
        FROM analytics.raw_events FINAL
        WHERE event_type = 'VIEW_STARTED'
    )
SELECT
    first_views.cohort_date AS cohort_date,
    dateDiff('day', first_views.cohort_date, active.event_date) AS day,
    uniqExact(first_views.user_id) AS returned
FROM first_views
INNER JOIN active ON first_views.user_id = active.user_id
WHERE first_views.cohort_date BETWEEN '%s' AND '%s'
  AND day BETWEEN 0 AND 7
  AND active.event_date <= '%s'
GROUP BY cohort_date, day`, firstDate, date, date)
	returns, err := queryRows[cohortReturn](ctx, a, returnQuery)
	if err != nil {
		return nil, nil, err
	}
	returnedByDay := make(map[string]map[uint8]uint64)
	for _, row := range returns {
		if returnedByDay[row.CohortDate] == nil {
			returnedByDay[row.CohortDate] = make(map[uint8]uint64)
		}
		returnedByDay[row.CohortDate][row.Day] = row.Returned
	}
	var cohorts []cohortRow
	var metrics []metric
	for _, size := range sizes {
		cohortDate, err := time.Parse(dateLayout, size.CohortDate)
		if err != nil {
			return nil, nil, err
		}
		age := min(int(target.Sub(cohortDate).Hours()/24), 7)
		for day := 0; day <= age; day++ {
			returned := returnedByDay[size.CohortDate][uint8(day)]
			percent := 100 * float64(returned) / float64(size.Size)
			cohorts = append(cohorts, cohortRow{size.CohortDate, uint8(day), size.Size, returned, percent, calculatedAt})
			if day == 1 || day == 7 {
				metrics = append(metrics, metric{size.CohortDate, fmt.Sprintf("retention_d%d_pct", day), percent, calculatedAt})
			}
		}
	}
	return cohorts, metrics, nil
}

func (a *app) savePostgres(ctx context.Context, date string, metrics []metric) error {
	return retry.Do(ctx, 5, func() error {
		tx, err := a.db.BeginTx(ctx, nil)
		if err != nil {
			return err
		}
		defer tx.Rollback()
		if _, err := tx.ExecContext(ctx, "DELETE FROM daily_metrics WHERE date=$1 AND metric LIKE 'movie_views:%'", date); err != nil {
			return err
		}
		for _, row := range metrics {
			_, err := tx.ExecContext(ctx, `
INSERT INTO daily_metrics(date, metric, value, calculated_at)
VALUES ($1, $2, $3, $4)
ON CONFLICT (date, metric)
DO UPDATE SET value = EXCLUDED.value, calculated_at = EXCLUDED.calculated_at`, row.Date, row.Metric, row.Value, row.CalculatedAt)
			if err != nil {
				return err
			}
		}
		return tx.Commit()
	})
}
