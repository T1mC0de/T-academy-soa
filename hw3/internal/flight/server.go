package flight

import (
	"context"
	"errors"
	"log/slog"
	"regexp"
	"strconv"
	"time"

	pb "flightbooking/api/flightv1"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/types/known/timestamppb"
)

type Server struct {
	pb.UnimplementedFlightServiceServer
	db    *pgxpool.Pool
	cache *Cache
}

func NewServer(db *pgxpool.Pool, cache *Cache) *Server { return &Server{db: db, cache: cache} }

const flightColumns = `f.id, f.flight_number, a.name, f.origin, f.destination,
f.departure_time, f.arrival_time, f.total_seats, f.available_seats, f.price, f.status`
const flightQuery = `SELECT ` + flightColumns + ` FROM flights f JOIN airlines a ON a.id=f.airline_id`

func scanFlight(row pgx.Row) (*pb.Flight, error) {
	f := &pb.Flight{}
	var departure, arrival time.Time
	var state string
	err := row.Scan(&f.Id, &f.FlightNumber, &f.Airline, &f.Origin, &f.Destination,
		&departure, &arrival, &f.TotalSeats, &f.AvailableSeats, &f.Price, &state)
	if err != nil {
		return nil, err
	}
	f.DepartureTime, f.ArrivalTime = timestamppb.New(departure), timestamppb.New(arrival)
	f.Status = pb.FlightStatus(pb.FlightStatus_value[state])
	return f, nil
}

var iata = regexp.MustCompile(`^[A-Z]{3}$`)

func (s *Server) SearchFlights(ctx context.Context, req *pb.SearchFlightsRequest) (*pb.SearchFlightsResponse, error) {
	if !iata.MatchString(req.Origin) || !iata.MatchString(req.Destination) || req.Origin == req.Destination {
		return nil, status.Error(codes.InvalidArgument, "origin and destination must be different IATA codes")
	}
	date := "any"
	args := []any{req.Origin, req.Destination}
	query := flightQuery + ` WHERE f.origin=$1 AND f.destination=$2 AND f.status='SCHEDULED'`
	if req.Date != nil {
		if req.Date.CheckValid() != nil || !req.Date.AsTime().Equal(req.Date.AsTime().Truncate(24*time.Hour)) {
			return nil, status.Error(codes.InvalidArgument, "date must be midnight UTC")
		}
		start := req.Date.AsTime()
		date = start.Format(time.DateOnly)
		args = append(args, start, start.AddDate(0, 0, 1))
		query += ` AND f.departure_time >= $3 AND f.departure_time < $4`
	}
	key := searchKey(req.Origin, req.Destination, date)
	result := &pb.SearchFlightsResponse{}
	hit, version := s.cache.get(ctx, key, result)
	if hit {
		return result, nil
	}
	rows, err := s.db.Query(ctx, query+` ORDER BY f.departure_time, f.id`, args...)
	if err != nil {
		return nil, dbError(err)
	}
	defer rows.Close()
	for rows.Next() {
		f, err := scanFlight(rows)
		if err != nil {
			return nil, dbError(err)
		}
		result.Flights = append(result.Flights, f)
	}
	if rows.Err() != nil {
		return nil, dbError(rows.Err())
	}
	s.cache.set(ctx, key, version, result)
	return result, nil
}

func (s *Server) GetFlight(ctx context.Context, req *pb.GetFlightRequest) (*pb.Flight, error) {
	if req.Id <= 0 {
		return nil, status.Error(codes.InvalidArgument, "invalid flight_id")
	}
	f := &pb.Flight{}
	key := "flight:" + strconv.FormatInt(req.Id, 10)
	hit, version := s.cache.get(ctx, key, f)
	if hit {
		return f, nil
	}
	f, err := scanFlight(s.db.QueryRow(ctx, flightQuery+` WHERE f.id=$1`, req.Id))
	if err != nil {
		return nil, dbError(err)
	}
	s.cache.set(ctx, key, version, f)
	return f, nil
}

const reservationQuery = `SELECT id, flight_id, booking_id, seat_count, status FROM seat_reservations WHERE booking_id=$1`

func scanReservation(row pgx.Row) (*pb.SeatReservation, error) {
	r := &pb.SeatReservation{}
	var state string
	err := row.Scan(&r.Id, &r.FlightId, &r.BookingId, &r.SeatCount, &state)
	r.Status = pb.ReservationStatus(pb.ReservationStatus_value[state])
	return r, err
}

// Сериализует Reserve/Release одного booking_id, даже когда резервация ещё не создана.
func lockBooking(ctx context.Context, tx pgx.Tx, id int64) error {
	_, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock($1)`, id)
	return err
}

func (s *Server) ReserveSeats(ctx context.Context, req *pb.ReserveSeatsRequest) (*pb.SeatReservation, error) {
	if req.FlightId <= 0 {
		return nil, status.Error(codes.InvalidArgument, "invalid flight_id")
	}
	if req.BookingId <= 0 || req.SeatCount <= 0 {
		return nil, status.Error(codes.InvalidArgument, "invalid booking_id or seat_count")
	}
	fid, bid := req.FlightId, req.BookingId
	tx, err := s.db.Begin(ctx)
	if err != nil {
		return nil, dbError(err)
	}
	defer tx.Rollback(context.Background())
	if err := lockBooking(ctx, tx, bid); err != nil {
		return nil, dbError(err)
	}
	existing, err := scanReservation(tx.QueryRow(ctx, reservationQuery, bid))
	if err == nil {
		if existing.FlightId != fid || existing.SeatCount != req.SeatCount {
			return nil, status.Error(codes.AlreadyExists, "booking_id already used with different parameters")
		}
		if existing.Status != pb.ReservationStatus_ACTIVE {
			return nil, status.Error(codes.FailedPrecondition, "reservation is not active")
		}
		return existing, nil
	}
	if !errors.Is(err, pgx.ErrNoRows) {
		return nil, dbError(err)
	}
	f, err := scanFlight(tx.QueryRow(ctx, flightQuery+` WHERE f.id=$1 FOR UPDATE OF f`, fid))
	if err != nil {
		return nil, dbError(err)
	}
	if f.Status != pb.FlightStatus_SCHEDULED {
		return nil, status.Error(codes.FailedPrecondition, "flight is not scheduled")
	}
	if f.AvailableSeats < req.SeatCount {
		return nil, status.Error(codes.ResourceExhausted, "not enough seats")
	}
	r := &pb.SeatReservation{FlightId: fid, BookingId: bid, SeatCount: req.SeatCount, Status: pb.ReservationStatus_ACTIVE}
	if _, err := tx.Exec(ctx, `UPDATE flights SET available_seats=available_seats-$1 WHERE id=$2`, req.SeatCount, fid); err != nil {
		return nil, dbError(err)
	}
	if err := tx.QueryRow(ctx, `INSERT INTO seat_reservations (flight_id, booking_id, seat_count, status) VALUES ($1,$2,$3,'ACTIVE') RETURNING id`, fid, bid, req.SeatCount).Scan(&r.Id); err != nil {
		return nil, dbError(err)
	}
	if err := tx.Commit(ctx); err != nil {
		return nil, dbError(err)
	}
	s.cache.invalidate(fid, f.Origin, f.Destination, f.DepartureTime.AsTime())
	return r, nil
}

func (s *Server) ReleaseReservation(ctx context.Context, req *pb.ReleaseReservationRequest) (*pb.ReleaseReservationResponse, error) {
	if req.BookingId <= 0 {
		return nil, status.Error(codes.InvalidArgument, "invalid booking_id")
	}
	bid := req.BookingId
	tx, err := s.db.Begin(ctx)
	if err != nil {
		return nil, dbError(err)
	}
	defer tx.Rollback(context.Background())
	if err := lockBooking(ctx, tx, bid); err != nil {
		return nil, dbError(err)
	}
	r, err := scanReservation(tx.QueryRow(ctx, reservationQuery+` FOR UPDATE`, bid))
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return nil, dbError(err)
	}
	var f *pb.Flight
	if err == nil && r.Status == pb.ReservationStatus_ACTIVE {
		f, err = scanFlight(tx.QueryRow(ctx, flightQuery+` WHERE f.id=$1 FOR UPDATE OF f`, r.FlightId))
		if err != nil {
			return nil, dbError(err)
		}
		if _, err := tx.Exec(ctx, `UPDATE flights SET available_seats=available_seats+$1 WHERE id=$2`, r.SeatCount, r.FlightId); err != nil {
			return nil, dbError(err)
		}
		if _, err := tx.Exec(ctx, `UPDATE seat_reservations SET status='RELEASED' WHERE booking_id=$1`, bid); err != nil {
			return nil, dbError(err)
		}
	}
	if err := tx.Commit(ctx); err != nil {
		return nil, dbError(err)
	}
	if f != nil {
		s.cache.invalidate(f.Id, f.Origin, f.Destination, f.DepartureTime.AsTime())
	}
	return &pb.ReleaseReservationResponse{}, nil
}

func dbError(err error) error {
	if errors.Is(err, pgx.ErrNoRows) {
		return status.Error(codes.NotFound, "flight not found")
	}
	if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return status.FromContextError(err).Err()
	}
	slog.Error("database error", "error", err)
	return status.Error(codes.Internal, "database operation failed")
}
