cd /Users/tim/go/T-academy-soa/hw3
docker compose up -d --build
docker compose ps

flight_id=1

docker compose logs --tail=20 booking flight

docker compose exec -T flight-db psql -U flight -d flight -c '\dt'
docker compose exec -T booking-db psql -U booking -d booking -c '\dt'
docker compose exec -T flight-db psql -U flight -d flight -c 'SELECT version, dirty FROM schema_migrations;'
docker compose exec -T booking-db psql -U booking -d booking -c 'SELECT version, dirty FROM schema_migrations;'
docker compose exec -T flight-db psql -U flight -d flight -c '\d flights'

curl -i 'http://localhost:8080/flights?origin=SVO&destination=LED&date=2026-12-01'
curl -i 'http://localhost:8080/flights?origin=SVO&destination=LED'
curl -i "http://localhost:8080/flights/$flight_id"

docker compose exec -T sentinel-1 redis-cli --raw -p 26379 SENTINEL get-master-addr-by-name mymaster
redis_node=$(docker compose exec -T sentinel-1 redis-cli --raw -p 26379 SENTINEL get-master-addr-by-name mymaster | head -n 1 | tr -d '\r')

if [ "$redis_node" = redis-master ]; then
  replica_node=redis-replica
else
  replica_node=redis-master
fi

docker compose exec -T "$redis_node" redis-cli INFO replication
docker compose exec -T "$replica_node" redis-cli INFO replication
docker compose exec -T sentinel-1 redis-cli -p 26379 SENTINEL ckquorum mymaster

docker compose exec -T "$redis_node" redis-cli DEL "flight:$flight_id" search:SVO:LED:2026-12-01 search:SVO:LED:any
curl -sS "http://localhost:8080/flights/$flight_id"
curl -sS "http://localhost:8080/flights/$flight_id"
curl -sS 'http://localhost:8080/flights?origin=SVO&destination=LED&date=2026-12-01'
curl -sS 'http://localhost:8080/flights?origin=SVO&destination=LED&date=2026-12-01'
curl -sS 'http://localhost:8080/flights?origin=SVO&destination=LED'
docker compose exec -T "$redis_node" redis-cli GET "flight:$flight_id"
docker compose exec -T "$redis_node" redis-cli TTL "flight:$flight_id"
docker compose exec -T "$redis_node" redis-cli TTL search:SVO:LED:2026-12-01
docker compose logs --tail=20 flight

curl -i -X POST http://localhost:8080/bookings \
  -H 'Content-Type: application/json' \
  -d '{"user_id":"defense-user","flight_id":1,"passenger_name":"Ivan Ivanov","passenger_email":"ivan@example.com","seat_count":2}'

booking_id=$(docker compose exec -T booking-db psql -U booking -d booking -Atqc "SELECT id FROM bookings WHERE user_id='defense-user' ORDER BY id DESC LIMIT 1;" | tr -d '\r')

docker compose exec -T "$redis_node" redis-cli EXISTS "flight:$flight_id" search:SVO:LED:2026-12-01 search:SVO:LED:any
docker compose exec -T flight-db psql -U flight -d flight -c "SELECT flight_number,total_seats,available_seats FROM flights WHERE id=$flight_id;"
docker compose exec -T flight-db psql -U flight -d flight -c "SELECT booking_id,seat_count,status FROM seat_reservations WHERE booking_id=$booking_id;"
docker compose exec -T booking-db psql -U booking -d booking -c "SELECT id,seat_count,total_price,status FROM bookings WHERE id=$booking_id;"
curl -sS "http://localhost:8080/bookings/$booking_id"
curl -sS 'http://localhost:8080/bookings?user_id=defense-user'
curl -sS "http://localhost:8080/flights/$flight_id"

curl -i -X POST "http://localhost:8080/bookings/$booking_id/cancel"
docker compose exec -T "$redis_node" redis-cli EXISTS "flight:$flight_id"
curl -i -X POST "http://localhost:8080/bookings/$booking_id/cancel"
docker compose exec -T flight-db psql -U flight -d flight -c "SELECT flight_number,available_seats FROM flights WHERE id=$flight_id;"
docker compose exec -T flight-db psql -U flight -d flight -c "SELECT booking_id,seat_count,status FROM seat_reservations WHERE booking_id=$booking_id;"
curl -sS "http://localhost:8080/bookings/$booking_id"

curl -i 'http://localhost:8080/flights?origin=SVO'
curl -i http://localhost:8080/flights/999999999
curl -i -X POST http://localhost:8080/bookings \
  -H 'Content-Type: application/json' \
  -d '{"user_id":"defense-no-seats","flight_id":1,"passenger_name":"Ivan Ivanov","passenger_email":"ivan@example.com","seat_count":101}'
curl -sS 'http://localhost:8080/bookings?user_id=defense-no-seats'

flight_rpc() {
  docker run --rm --network hw3_default \
    -v "$PWD/api:/protos:ro" \
    ghcr.io/fullstorydev/grpcurl:latest \
    -plaintext -import-path /protos -proto flight.proto "$@"
}

grpc_demo_key=$(docker compose exec -T flight printenv GRPC_API_KEY | tr -d '\r')

flight_rpc -d "{\"id\":$flight_id}" \
  flight:50051 flight.v1.FlightService/GetFlight

flight_rpc -H 'x-api-key: wrong-key' -d "{\"id\":$flight_id}" \
  flight:50051 flight.v1.FlightService/GetFlight

flight_rpc -H "x-api-key: $grpc_demo_key" -d "{\"id\":$flight_id}" \
  flight:50051 flight.v1.FlightService/GetFlight

reservation_booking_id=$(docker compose exec -T booking-db psql -U booking -d booking -Atqc "SELECT nextval(pg_get_serial_sequence('bookings', 'id'));" | tr -d '\r')

flight_rpc -H "x-api-key: $grpc_demo_key" \
  -d "{\"flight_id\":$flight_id,\"booking_id\":$reservation_booking_id,\"seat_count\":1}" \
  flight:50051 flight.v1.FlightService/ReserveSeats

flight_rpc -H "x-api-key: $grpc_demo_key" \
  -d "{\"flight_id\":$flight_id,\"booking_id\":$reservation_booking_id,\"seat_count\":1}" \
  flight:50051 flight.v1.FlightService/ReserveSeats

docker compose exec -T flight-db psql -U flight -d flight -c "SELECT id,booking_id,seat_count,status FROM seat_reservations WHERE booking_id=$reservation_booking_id;"

flight_rpc -H "x-api-key: $grpc_demo_key" -d "{\"booking_id\":$reservation_booking_id}" \
  flight:50051 flight.v1.FlightService/ReleaseReservation

flight_rpc -H "x-api-key: $grpc_demo_key" -d "{\"booking_id\":$reservation_booking_id}" \
  flight:50051 flight.v1.FlightService/ReleaseReservation

docker compose stop flight
curl -i --max-time 15 "http://localhost:8080/flights/$flight_id"
docker compose logs --since=1m --tail=30 booking
docker compose start flight
sleep 2
curl -i --max-time 15 "http://localhost:8080/flights/$flight_id"

redis_node=$(docker compose exec -T sentinel-1 redis-cli --raw -p 26379 SENTINEL get-master-addr-by-name mymaster | head -n 1 | tr -d '\r')

if [ "$redis_node" = redis-master ]; then
  replica_node=redis-replica
else
  replica_node=redis-master
fi

docker compose exec -T "$replica_node" redis-cli INFO replication
docker compose exec -T sentinel-1 redis-cli -p 26379 SENTINEL ckquorum mymaster

stopped_redis_node="$redis_node"
docker compose stop "$stopped_redis_node"
curl -i --max-time 15 "http://localhost:8080/flights/$flight_id"
sleep 15
docker compose exec -T sentinel-1 redis-cli --raw -p 26379 SENTINEL get-master-addr-by-name mymaster
docker compose logs --since=2m --tail=50 sentinel-1 sentinel-2 sentinel-3
docker compose logs --since=2m --tail=30 flight

docker compose start "$stopped_redis_node"
sleep 5
redis_node=$(docker compose exec -T sentinel-1 redis-cli --raw -p 26379 SENTINEL get-master-addr-by-name mymaster | head -n 1 | tr -d '\r')
docker compose exec -T "$redis_node" redis-cli INFO replication
docker compose exec -T "$stopped_redis_node" redis-cli INFO replication
docker compose ps
