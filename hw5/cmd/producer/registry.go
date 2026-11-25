package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"time"

	"cinema/hw5/internal/retry"
)

func registerSchema(ctx context.Context, schema []byte) (uint32, int, error) {
	baseURL := os.Getenv("SCHEMA_REGISTRY_URL")
	client := &http.Client{Timeout: 10 * time.Second}
	requestBody, err := json.Marshal(map[string]string{
		"schema": string(schema), "schemaType": "AVRO",
	})
	if err != nil {
		return 0, 0, err
	}
	var registered struct {
		ID uint32 `json:"id"`
	}
	err = retry.Do(ctx, 15, func() error {
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, baseURL+"/subjects/movie-events-value/versions", bytes.NewReader(requestBody))
		if err != nil {
			return err
		}
		req.Header.Set("Content-Type", "application/vnd.schemaregistry.v1+json")
		res, err := client.Do(req)
		if err != nil {
			return err
		}
		defer res.Body.Close()
		if res.StatusCode != http.StatusOK {
			body, _ := io.ReadAll(res.Body)
			return fmt.Errorf("register schema: %s: %s", res.Status, body)
		}
		return json.NewDecoder(res.Body).Decode(&registered)
	})
	if err != nil {
		return 0, 0, err
	}
	res, err := client.Get(baseURL + "/subjects/movie-events-value/versions/latest")
	if err != nil {
		return 0, 0, err
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		return 0, 0, fmt.Errorf("get schema version: %s", res.Status)
	}
	var latest struct {
		Version int `json:"version"`
	}
	if err := json.NewDecoder(res.Body).Decode(&latest); err != nil {
		return 0, 0, err
	}
	return registered.ID, latest.Version, nil
}
