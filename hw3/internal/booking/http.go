package booking

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"math"
	"net/http"
	"net/mail"
	"strconv"
	"strings"
	"time"

	pb "flightbooking/api/flightv1"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/encoding/protojson"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/timestamppb"
)

type Server struct {
	db      *pgxpool.Pool
	flights pb.FlightServiceClient
}

type Booking struct {
	ID             int64     `json:"id"`
	UserID         string    `json:"user_id"`
	FlightID       int64     `json:"flight_id"`
	PassengerName  string    `json:"passenger_name"`
	PassengerEmail string    `json:"passenger_email"`
	SeatCount      int32     `json:"seat_count"`
	TotalPrice     int64     `json:"total_price"`
	Status         string    `json:"status"`
	CreatedAt      time.Time `json:"created_at"`
}

type createRequest struct {
	UserID         string `json:"user_id"`
	FlightID       int64  `json:"flight_id"`
	PassengerName  string `json:"passenger_name"`
	PassengerEmail string `json:"passenger_email"`
	SeatCount      int32  `json:"seat_count"`
}

func NewServer(db *pgxpool.Pool, flights pb.FlightServiceClient) *Server {
	return &Server{db: db, flights: flights}
}

func (s *Server) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /flights", s.searchFlights)
	mux.HandleFunc("GET /flights/{id}", s.getFlight)
	mux.HandleFunc("POST /bookings", s.createBooking)
	mux.HandleFunc("GET /bookings/{id}", s.getBooking)
	mux.HandleFunc("GET /bookings", s.listBookings)
	mux.HandleFunc("POST /bookings/{id}/cancel", s.cancelBooking)
	mux.HandleFunc("GET /health", func(w http.ResponseWriter, r *http.Request) { writeJSON(w, 200, map[string]string{"status": "ok"}) })
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ctx, cancel := context.WithTimeout(r.Context(), 10*time.Second)
		defer cancel()
		mux.ServeHTTP(w, r.WithContext(ctx))
	})
}

func (s *Server) searchFlights(w http.ResponseWriter, r *http.Request) {
	query := r.URL.Query()
	req := &pb.SearchFlightsRequest{Origin: query.Get("origin"), Destination: query.Get("destination")}
	if date := query.Get("date"); date != "" {
		value, err := time.Parse(time.DateOnly, date)
		if err != nil {
			writeError(w, 400, "date must be YYYY-MM-DD")
			return
		}
		req.Date = timestamppb.New(value)
	}
	flights, err := s.flights.SearchFlights(r.Context(), req)
	if err != nil {
		rpcError(w, err)
		return
	}
	writeProto(w, flights)
}

func (s *Server) getFlight(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil || id <= 0 {
		writeError(w, 400, "invalid flight_id")
		return
	}
	f, err := s.flights.GetFlight(r.Context(), &pb.GetFlightRequest{Id: id})
	if err != nil {
		rpcError(w, err)
		return
	}
	writeProto(w, f)
}

func (s *Server) createBooking(w http.ResponseWriter, r *http.Request) {
	var req createRequest
	decoder := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&req); err != nil {
		writeError(w, 400, "invalid JSON body")
		return
	}
	if err := decoder.Decode(&struct{}{}); err != io.EOF {
		writeError(w, 400, "expected one JSON object")
		return
	}
	if req.FlightID <= 0 || strings.TrimSpace(req.UserID) == "" || strings.TrimSpace(req.PassengerName) == "" || req.SeatCount <= 0 {
		writeError(w, 400, "user_id, flight_id, passenger_name and positive seat_count are required")
		return
	}
	email, err := mail.ParseAddress(req.PassengerEmail)
	if err != nil || email.Address != req.PassengerEmail {
		writeError(w, 400, "invalid passenger_email")
		return
	}
	f, err := s.flights.GetFlight(r.Context(), &pb.GetFlightRequest{Id: req.FlightID})
	if err != nil {
		rpcError(w, err)
		return
	}
	if f.Price <= 0 || f.Price > math.MaxInt64/int64(req.SeatCount) {
		writeError(w, 400, "total_price is out of range")
		return
	}
	var bid int64
	// ID получаем до резервирования, чтобы все gRPC-попытки использовали один booking_id.
	if err := s.db.QueryRow(r.Context(), `SELECT nextval(pg_get_serial_sequence('bookings', 'id'))`).Scan(&bid); err != nil {
		internalError(w, err)
		return
	}
	if _, err := s.flights.ReserveSeats(r.Context(), &pb.ReserveSeatsRequest{FlightId: req.FlightID, BookingId: bid, SeatCount: req.SeatCount}); err != nil {
		rpcError(w, err)
		return
	}
	b, err := scanBooking(s.db.QueryRow(r.Context(), `INSERT INTO bookings
		(id,user_id,flight_id,passenger_name,passenger_email,seat_count,total_price,status)
		VALUES ($1,$2,$3,$4,$5,$6,$7,'CONFIRMED') RETURNING `+bookingColumns,
		bid, req.UserID, req.FlightID, req.PassengerName, req.PassengerEmail, req.SeatCount, int64(req.SeatCount)*f.Price))
	if err != nil {
		// Отдельный контекст: клиент мог отключиться, но места всё равно нужно вернуть.
		cleanupCtx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
		if _, cleanupErr := s.flights.ReleaseReservation(cleanupCtx, &pb.ReleaseReservationRequest{BookingId: bid}); cleanupErr != nil {
			slog.Error("reservation release failed", "booking_id", bid, "error", cleanupErr)
		}
		cancel()
		internalError(w, err)
		return
	}
	writeJSON(w, http.StatusCreated, b)
}

const bookingColumns = `id,user_id,flight_id,passenger_name,passenger_email,seat_count,total_price,status,created_at`

func scanBooking(row pgx.Row) (*Booking, error) {
	b := &Booking{}
	err := row.Scan(&b.ID, &b.UserID, &b.FlightID, &b.PassengerName, &b.PassengerEmail, &b.SeatCount, &b.TotalPrice, &b.Status, &b.CreatedAt)
	return b, err
}

func (s *Server) getBooking(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil || id <= 0 {
		writeError(w, 400, "invalid booking_id")
		return
	}
	b, err := scanBooking(s.db.QueryRow(r.Context(), `SELECT `+bookingColumns+` FROM bookings WHERE id=$1`, id))
	if errors.Is(err, pgx.ErrNoRows) {
		writeError(w, 404, "booking not found")
		return
	}
	if err != nil {
		internalError(w, err)
		return
	}
	writeJSON(w, 200, b)
}

func (s *Server) listBookings(w http.ResponseWriter, r *http.Request) {
	user := r.URL.Query().Get("user_id")
	if strings.TrimSpace(user) == "" {
		writeError(w, 400, "user_id is required")
		return
	}
	rows, err := s.db.Query(r.Context(), `SELECT `+bookingColumns+` FROM bookings WHERE user_id=$1 ORDER BY created_at,id`, user)
	if err != nil {
		internalError(w, err)
		return
	}
	defer rows.Close()
	result := make([]*Booking, 0)
	for rows.Next() {
		b, err := scanBooking(rows)
		if err != nil {
			internalError(w, err)
			return
		}
		result = append(result, b)
	}
	if err := rows.Err(); err != nil {
		internalError(w, err)
		return
	}
	writeJSON(w, 200, result)
}

func (s *Server) cancelBooking(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil || id <= 0 {
		writeError(w, 400, "invalid booking_id")
		return
	}
	bid := id
	tx, err := s.db.Begin(r.Context())
	if err != nil {
		internalError(w, err)
		return
	}
	defer tx.Rollback(context.Background())
	b, err := scanBooking(tx.QueryRow(r.Context(), `SELECT `+bookingColumns+` FROM bookings WHERE id=$1 FOR UPDATE`, bid))
	if errors.Is(err, pgx.ErrNoRows) {
		writeError(w, 404, "booking not found")
		return
	}
	if err != nil {
		internalError(w, err)
		return
	}
	if b.Status == "CANCELLED" {
		writeJSON(w, 200, b)
		return
	}
	if _, err := s.flights.ReleaseReservation(r.Context(), &pb.ReleaseReservationRequest{BookingId: bid}); err != nil {
		rpcError(w, err)
		return
	}
	b, err = scanBooking(tx.QueryRow(r.Context(), `UPDATE bookings SET status='CANCELLED' WHERE id=$1 RETURNING `+bookingColumns, bid))
	if err != nil {
		internalError(w, err)
		return
	}
	if err := tx.Commit(r.Context()); err != nil {
		internalError(w, err)
		return
	}
	writeJSON(w, 200, b)
}

func writeJSON(w http.ResponseWriter, code int, value any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	if err := json.NewEncoder(w).Encode(value); err != nil {
		slog.Warn("write response", "error", err)
	}
}

func writeProto(w http.ResponseWriter, message proto.Message) {
	data, err := (protojson.MarshalOptions{UseProtoNames: true, EmitUnpopulated: true}).Marshal(message)
	if err != nil {
		internalError(w, err)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(200)
	_, _ = w.Write(data)
}

func writeError(w http.ResponseWriter, code int, message string) {
	writeJSON(w, code, map[string]string{"error": message})
}

func internalError(w http.ResponseWriter, err error) {
	slog.Error("booking operation failed", "error", err)
	writeError(w, 500, "internal server error")
}

func rpcError(w http.ResponseWriter, err error) {
	if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		err = status.FromContextError(err).Err()
	}
	code := 500
	switch status.Code(err) {
	case codes.InvalidArgument:
		code = 400
	case codes.NotFound:
		code = 404
	case codes.AlreadyExists, codes.FailedPrecondition, codes.ResourceExhausted:
		code = 409
	case codes.Unauthenticated:
		code = 401
	case codes.PermissionDenied:
		code = 403
	case codes.Unavailable:
		code = 503
	case codes.DeadlineExceeded:
		code = 504
	case codes.Canceled:
		code = 408
	}
	if code == 500 {
		internalError(w, err)
		return
	}
	writeError(w, code, status.Convert(err).Message())
}
