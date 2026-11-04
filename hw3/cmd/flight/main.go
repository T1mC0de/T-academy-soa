package main

import (
	"context"
	"errors"
	"log/slog"
	"net"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	pb "flightbooking/api/flightv1"
	"flightbooking/internal/flight"
	"flightbooking/internal/platform"
	"flightbooking/internal/rpc"
	"github.com/redis/go-redis/v9"
	"google.golang.org/grpc"
)

func run() error {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	key := os.Getenv("GRPC_API_KEY")
	if key == "" {
		return errors.New("GRPC_API_KEY is required")
	}
	db, err := platform.OpenDB(ctx, os.Getenv("DATABASE_URL"), platform.Env("MIGRATIONS_DIR", "migrations/flight"))
	if err != nil {
		return err
	}
	defer db.Close()
	cache := redis.NewFailoverClient(&redis.FailoverOptions{
		MasterName:    platform.Env("REDIS_MASTER_NAME", "mymaster"),
		SentinelAddrs: strings.Split(platform.Env("REDIS_SENTINELS", "localhost:26379"), ","),
		DialTimeout:   time.Second, ReadTimeout: time.Second, WriteTimeout: time.Second,
		MaxRetries: 1,
	})
	defer cache.Close()
	listener, err := net.Listen("tcp", platform.Env("GRPC_ADDR", ":50051"))
	if err != nil {
		return err
	}
	server := grpc.NewServer(grpc.UnaryInterceptor(rpc.ServerAuth(key)))
	pb.RegisterFlightServiceServer(server, flight.NewServer(db, flight.NewCache(cache)))
	go func() { <-ctx.Done(); server.Stop() }()
	slog.Info("Flight Service started", "address", listener.Addr().String())
	return server.Serve(listener)
}

func main() {
	if err := run(); err != nil {
		slog.Error("Flight Service stopped", "error", err)
		os.Exit(1)
	}
}
