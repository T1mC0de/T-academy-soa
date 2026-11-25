package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"
)

var clickhouseHTTP = &http.Client{Timeout: 60 * time.Second}

func (a *app) clickhouse(ctx context.Context, sql string) ([]byte, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, a.chURL, strings.NewReader(sql))
	if err != nil {
		return nil, err
	}
	res, err := clickhouseHTTP.Do(req)
	if err != nil {
		return nil, err
	}
	defer res.Body.Close()
	data, err := io.ReadAll(res.Body)
	if err != nil {
		return nil, err
	}
	if res.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("ClickHouse %s: %s", res.Status, strings.TrimSpace(string(data)))
	}
	return data, nil
}

func queryRows[T any](ctx context.Context, a *app, sql string) ([]T, error) {
	data, err := a.clickhouse(ctx, sql+"\nFORMAT JSONEachRow")
	if err != nil {
		return nil, err
	}
	var rows []T
	scanner := bufio.NewScanner(bytes.NewReader(data))
	scanner.Buffer(make([]byte, 4096), 1024*1024)
	for scanner.Scan() {
		var row T
		if err := json.Unmarshal(scanner.Bytes(), &row); err != nil {
			return nil, err
		}
		rows = append(rows, row)
	}
	return rows, scanner.Err()
}

func insertRows[T any](ctx context.Context, a *app, table string, rows []T) error {
	if len(rows) == 0 {
		return nil
	}
	var body bytes.Buffer
	encoder := json.NewEncoder(&body)
	for _, row := range rows {
		if err := encoder.Encode(row); err != nil {
			return err
		}
	}
	_, err := a.clickhouse(ctx, "INSERT INTO analytics."+table+" FORMAT JSONEachRow\n"+body.String())
	return err
}
