package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	pb "flightbooking/api/flightv1"
	"flightbooking/internal/booking"
	"flightbooking/internal/platform"
	"flightbooking/internal/rpc"
	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials/insecure"
)

func run() error {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	key := os.Getenv("GRPC_API_KEY")
	if key == "" {
		return fmt.Errorf("GRPC_API_KEY is required")
	}
	db, err := platform.OpenDB(ctx, os.Getenv("DATABASE_URL"), platform.Env("MIGRATIONS_DIR", "migrations/booking"))
	if err != nil {
		return err
	}
	defer db.Close()
	conn, err := grpc.NewClient(platform.Env("FLIGHT_GRPC_ADDR", "localhost:50051"),
		grpc.WithTransportCredentials(insecure.NewCredentials()),
		grpc.WithChainUnaryInterceptor(rpc.Retry(2*time.Second), rpc.ClientAuth(key)))
	if err != nil {
		return err
	}
	defer conn.Close()
	service := booking.NewServer(db, pb.NewFlightServiceClient(conn))
	server := &http.Server{Addr: platform.Env("HTTP_ADDR", ":8080"), Handler: service.Handler(),
		ReadHeaderTimeout: 5 * time.Second, ReadTimeout: 10 * time.Second, WriteTimeout: 25 * time.Second, IdleTimeout: 60 * time.Second}
	shutdownDone := make(chan struct{})
	go func() {
		defer close(shutdownDone)
		<-ctx.Done()
		shutdownCtx, cancel := context.WithTimeout(context.Background(), 25*time.Second)
		defer cancel()
		if err := server.Shutdown(shutdownCtx); err != nil {
			slog.Warn("HTTP shutdown", "error", err)
		}
	}()
	slog.Info("Booking Service started", "address", server.Addr)
	err = server.ListenAndServe()
	stop()
	<-shutdownDone
	if errors.Is(err, http.ErrServerClosed) {
		return nil
	}
	return err
}

func main() {
	if err := run(); err != nil {
		slog.Error("Booking Service stopped", "error", err)
		os.Exit(1)
	}
}
