INSERT INTO airlines (name) VALUES ('Аэрофлот');
INSERT INTO flights (id, airline_id, flight_number, origin, destination,
                     departure_time, arrival_time, total_seats, available_seats, price, status)
VALUES (1, 1, 'SU1234', 'SVO', 'LED',
        '2026-12-01 09:00:00+00', '2026-12-01 10:30:00+00', 100, 100, 500000, 'SCHEDULED'),
       (2, 1, 'SU1235', 'LED', 'SVO',
        '2026-12-01 12:00:00+00', '2026-12-01 13:30:00+00', 2, 2, 600000, 'SCHEDULED');

SELECT setval(pg_get_serial_sequence('flights', 'id'), (SELECT max(id) FROM flights));
