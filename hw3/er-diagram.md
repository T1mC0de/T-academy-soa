# ER-диаграмма Flight Booking

У каждого сервиса собственная PostgreSQL. `PK` — первичный ключ, `FK` — внешний
ключ внутри одной БД, `UK` — уникальный ключ. Связь `||--o{` означает
«одна запись слева — ноль или больше записей справа».

Все поля на диаграммах имеют `NOT NULL`. Проверки `CHECK` указаны в комментариях
справа от полей. Для статусов перечислены допустимые значения `CHECK IN (...)`.

## Flight Service — Flight DB

```mermaid
erDiagram
    AIRLINES ||--o{ FLIGHTS : operates
    FLIGHTS ||--o{ SEAT_RESERVATIONS : has

    AIRLINES {
        bigint id PK "IDENTITY"
        text name UK "Непустое название"
    }

    FLIGHTS {
        bigint id PK "IDENTITY"
        bigint airline_id FK
        text flight_number "Непустой; UNIQUE с датой вылета UTC"
        char3 origin "IATA: [A-Z]{3}; origin != destination"
        char3 destination "IATA: [A-Z]{3}"
        timestamptz departure_time
        timestamptz arrival_time "CHECK arrival_time > departure_time"
        integer total_seats "CHECK total_seats > 0"
        integer available_seats "CHECK 0 <= available_seats <= total_seats"
        bigint price "CHECK price > 0; RUB"
        text status "SCHEDULED, DEPARTED, CANCELLED, COMPLETED" 
    }

    SEAT_RESERVATIONS {
        bigint id PK "IDENTITY"
        bigint flight_id FK
        bigint booking_id UK "CHECK > 0; ссылка на Booking DB"
        integer seat_count "CHECK seat_count > 0"
        text status "ACTIVE, RELEASED, EXPIRED"
    }
```

## Booking Service — Booking DB

```mermaid
erDiagram
    BOOKINGS {
        bigint id PK "IDENTITY"
        text user_id "Непустой"
        bigint flight_id "CHECK > 0; ссылка на Flight DB"
        text passenger_name "Непустое имя"
        text passenger_email "Непустой email"
        integer seat_count "CHECK seat_count > 0"
        bigint total_price "CHECK total_price > 0; RUB"
        text status "CONFIRMED, CANCELLED"
        timestamptz created_at "DEFAULT now()"
    }
```

## Логические связи между базами

| Поле | Связанная запись |
|---|---|
| `Booking DB.bookings.flight_id` | `Flight DB.flights.id` |
| `Flight DB.seat_reservations.booking_id` | `Booking DB.bookings.id` |


## Соответствие 3NF

Поля описывают сущность, определяемую ключом таблицы. Название авиакомпании
хранится в `airlines`, а рейс ссылается на неё по `airline_id`: название не
дублируется в каждом рейсе. Поля пассажира и итоговая стоимость относятся к
конкретному бронированию и сохраняются как его собственные данные.

