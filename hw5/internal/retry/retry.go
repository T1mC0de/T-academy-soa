package retry

import (
	"context"
	"fmt"
	"log"
	"time"
)

func Do(ctx context.Context, attempts int, fn func() error) error {
	var err error
	for i := range attempts {
		if err = fn(); err == nil {
			return nil
		}
		if i == attempts-1 {
			break
		}
		delay := time.Duration(1<<min(i, 4)) * 500 * time.Millisecond
		log.Printf("attempt %d/%d failed: %v; retry in %s", i+1, attempts, err, delay)
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(delay):
		}
	}
	return fmt.Errorf("failed after %d attempts: %w", attempts, err)
}
