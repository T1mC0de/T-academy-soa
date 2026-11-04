package rpc

import (
	"context"
	"log/slog"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

// Всего три попытки: первая сразу, затем паузы 100 и 200 ms.
func Retry(attemptTimeout time.Duration) grpc.UnaryClientInterceptor {
	return func(ctx context.Context, method string, req, reply any, cc *grpc.ClientConn, invoker grpc.UnaryInvoker, opts ...grpc.CallOption) error {
		var err error
		for attempt := range 3 {
			if attempt > 0 {
				delay := 100 * time.Millisecond * time.Duration(1<<(attempt-1))
				timer := time.NewTimer(delay)
				select {
				case <-ctx.Done():
					timer.Stop()
					return status.FromContextError(ctx.Err()).Err()
				case <-timer.C:
				}
			}
			if ctx.Err() != nil {
				return status.FromContextError(ctx.Err()).Err()
			}
			attemptCtx, cancel := context.WithTimeout(ctx, attemptTimeout)
			err = invoker(attemptCtx, method, req, reply, cc, opts...)
			cancel()
			if status.Code(err) != codes.Unavailable && status.Code(err) != codes.DeadlineExceeded {
				return err
			}
			slog.Warn("gRPC attempt failed", "method", method, "attempt", attempt+1, "error", err)
		}
		return err
	}
}
