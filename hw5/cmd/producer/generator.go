package main

import (
	"context"
	"log"
	"math/rand"
	"strconv"
	"time"

	"cinema/hw5/internal/event"
	"github.com/google/uuid"
)

func (p *producer) generate(ctx context.Context) {
	for ctx.Err() == nil {
		userID := "user-" + strconv.Itoa(rand.Intn(60)+1)
		movieID := "movie-" + strconv.Itoa(rand.Intn(15)+1)
		sessionID := uuid.NewString()
		device := []string{"MOBILE", "DESKTOP", "TV", "TABLET"}[rand.Intn(4)]
		steps := []struct {
			kind     string
			progress int32
		}{
			{"VIEW_STARTED", 0},
			{"VIEW_PAUSED", 180},
			{"VIEW_RESUMED", 181},
			{"VIEW_FINISHED", int32(1800 + rand.Intn(5400))},
		}
		if rand.Intn(4) == 0 {
			steps = steps[:1+rand.Intn(3)]
		}
		for _, step := range steps {
			e := event.Event{
				EventID: uuid.NewString(), UserID: userID, MovieID: movieID,
				EventType: step.kind, Timestamp: time.Now().UTC(), DeviceType: device,
				SessionID: sessionID, ProgressSeconds: step.progress,
			}
			if err := p.publish(ctx, e); err != nil {
				log.Printf("generator: %v", err)
			}
			if !wait(ctx, 200*time.Millisecond) {
				return
			}
		}
		if rand.Intn(3) == 0 {
			kind := "LIKED"
			if rand.Intn(2) == 0 {
				kind = "SEARCHED"
			}
			e := event.Event{
				EventID: uuid.NewString(), UserID: userID, MovieID: movieID,
				EventType: kind, Timestamp: time.Now().UTC(), DeviceType: device,
				SessionID: sessionID,
			}
			if err := p.publish(ctx, e); err != nil {
				log.Printf("generator: %v", err)
			}
		}
		if !wait(ctx, 3*time.Second) {
			return
		}
	}
}

func wait(ctx context.Context, duration time.Duration) bool {
	select {
	case <-ctx.Done():
		return false
	case <-time.After(duration):
		return true
	}
}
