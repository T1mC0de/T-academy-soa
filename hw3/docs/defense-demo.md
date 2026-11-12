# Маршрут демонстрации Flight Booking

Выполняй блоки по порядку. Все команды, кроме просмотра логов, выполняй в одном
терминале: дальше используются переменные из предыдущих шагов.

## 1. Поднять систему и открыть логи

В основном терминале:

```bash
cd /Users/tim/go/T-academy-soa/hw3
docker compose up -d --build
docker compose ps

flight_id=1
```

Должны работать одиннадцать контейнеров: `booking`, `flight`, две PostgreSQL,
два Redis, три Sentinel, `swagger-ui` и `grpc-ui`. У БД и Sentinel должен появиться статус `healthy`;
у приложения и реплики достаточно `Up` — у них отдельный healthcheck не задан.

Во втором терминале открой логи приложений:

```bash
cd /Users/tim/go/T-academy-soa/hw3
docker compose logs -f --tail=20 booking flight
```

Здесь будут видны `cache hit`, `cache miss`, попытки gRPC и ошибки.
`Ctrl+C` завершает просмотр логов, сервисы продолжают работать.

### Выполнение запросов через браузер

Вместо команд `curl` ниже можно пользоваться [Swagger UI](http://localhost:8081):
раскрой нужный метод, заполни параметры и нажми **Execute**. JSON для создания
бронирования уже заполнен примером. Логи, SQL и команды Redis остаются теми же.

Для прямого gRPC вместо команд `flight_rpc` в шаге 9 можно открыть
[gRPC UI](http://localhost:8082). Выбери метод, введи поля в **Request Form**
или вставь JSON в **Raw Request**. В **Request Metadata** заполни значение
`x-api-key` (по умолчанию `homework-secret`) и нажми **Invoke**. Чтобы показать
`UNAUTHENTICATED`, удали или измени значение ключа. Ключ вводится вручную.

Пример `GetFlight`:

```json
{"id":1}
```

## 2. Показать контракт, диаграмму и базы

В IDE открой:

- `api/flight.proto`: четыре метода, `Timestamp`, `enum`, сообщения запросов и ответов.
- `api/flightv1/flight_grpc.pb.go`: отметка `Code generated`, клиент, интерфейс сервера,
  функция регистрации и серверные обработчики.
- `docs/er-diagram.md`: таблицы, связи, PK/FK/UK и проверки CHECK.
- `Makefile`: команда генерации из `.proto`.

В терминале покажи реальные таблицы и состояние миграций:

```bash
docker compose exec -T flight-db psql -U flight -d flight -c '\dt'
docker compose exec -T booking-db psql -U booking -d booking -c '\dt'

docker compose exec -T flight-db psql -U flight -d flight -c 'SELECT version, dirty FROM schema_migrations;'
docker compose exec -T booking-db psql -U booking -d booking -c 'SELECT version, dirty FROM schema_migrations;'

docker compose exec -T flight-db psql -U flight -d flight -c '\d flights'
```

В Flight DB: `airlines`, `flights`, `seat_reservations`. В Booking DB: `bookings`.
В обеих БД также есть служебная таблица `schema_migrations`. Версии — 2 и 1,
`dirty = f`. В описании `flights` видны ограничения мест и цены, внешние ключи,
допустимые статусы и уникальный индекс номера рейса с датой.

Фраза для объяснения: «У сервисов отдельные базы. Между ними передаются ID через
gRPC; внешние ключи действуют внутри каждой БД. Миграции применяются из Go при старте».

## 3. Проверить поиск и получение рейса

```bash
curl -i 'http://localhost:8080/flights?origin=SVO&destination=LED&date=2026-12-01'
curl -i 'http://localhost:8080/flights?origin=SVO&destination=LED'
curl -i "http://localhost:8080/flights/$flight_id"
```

Ожидается HTTP `200`, рейс `SU1234`, статус `SCHEDULED`, цена `500000` копеек.
На исходных демоданных доступно 100 мест. Запомни текущее количество: после покупки
двух мест оно уменьшится на 2, а после отмены вернётся к этому значению.

Покажи путь: REST-запрос принимает Booking, затем его сгенерированный клиент
вызывает Flight по gRPC, наш обработчик Flight получает рейс из кеша или БД.

## 4. Найти мастер и реплику Redis

```bash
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
```

У текущего мастера — `role:master`. У реплики — `role:slave`,
`master_link_status:up` и `master_sync_in_progress:0`. В выводе Redis слово `slave`
обозначает роль реплики. Проверка кворума должна завершиться сообщением `OK`.

Названия контейнеров постоянные, роли могут меняться. Переменная `redis_node`
содержит имя текущего мастера. Все команды чтения кеша ниже используют её.

## 5. Показать cache miss, cache hit и TTL

Удали только демонстрационные записи кеша, чтобы первое чтение точно было промахом:

```bash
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
```

В логах первое чтение каждого удалённого ключа даёт `cache miss`, повторное —
`cache hit`. Redis возвращает JSON рейса; TTL находится в диапазоне от 1 до 300 секунд.
TTL `-2` означает отсутствие ключа, `-1` — отсутствие срока жизни.

Объяснение: «Сначала смотрим Redis. При промахе читаем PostgreSQL и сохраняем
копию на пять минут. PostgreSQL остаётся источником данных».

## 6. Создать бронирование и показать инвалидацию

```bash
curl -i -X POST http://localhost:8080/bookings \
  -H 'Content-Type: application/json' \
  -d '{"user_id":"defense-user","flight_id":1,"passenger_name":"Ivan Ivanov","passenger_email":"ivan@example.com","seat_count":2}'
```

Ожидается HTTP `201`, `status: CONFIRMED`, `seat_count: 2`,
`total_price: 1000000` копеек. Скопируй из ответа поле `id` и подставь:

```bash
booking_id='ВСТАВЬ_ID_СОЗДАННОГО_БРОНИРОВАНИЯ'
```

**До следующего GET рейса или поиска** проверь удаление кеша:

```bash
docker compose exec -T "$redis_node" redis-cli EXISTS "flight:$flight_id" search:SVO:LED:2026-12-01 search:SVO:LED:any
```

Ожидается `0`: после изменения мест кеш рейса и поиска удалён.
Если сначала выполнить GET, он снова заполнит кеш и `EXISTS` уже может быть больше нуля.

Посмотри записи в обеих БД:

```bash
docker compose exec -T flight-db psql -U flight -d flight -c "SELECT flight_number,total_seats,available_seats FROM flights WHERE id='$flight_id';"
docker compose exec -T flight-db psql -U flight -d flight -c "SELECT booking_id,seat_count,status FROM seat_reservations WHERE booking_id='$booking_id';"
docker compose exec -T booking-db psql -U booking -d booking -c "SELECT id,seat_count,total_price,status FROM bookings WHERE id='$booking_id';"

curl -sS "http://localhost:8080/bookings/$booking_id"
curl -sS 'http://localhost:8080/bookings?user_id=defense-user'
curl -sS "http://localhost:8080/flights/$flight_id"
```

При исходных 100 местах теперь доступно 98. Резервация — `ACTIVE`, бронирование —
`CONFIRMED`. Последний GET заново заполняет кеш свежими данными и даёт `cache miss`.

## 7. Отменить бронирование и повторить отмену

```bash
curl -i -X POST "http://localhost:8080/bookings/$booking_id/cancel"
docker compose exec -T "$redis_node" redis-cli EXISTS "flight:$flight_id"
curl -i -X POST "http://localhost:8080/bookings/$booking_id/cancel"

docker compose exec -T flight-db psql -U flight -d flight -c "SELECT flight_number,available_seats FROM flights WHERE id='$flight_id';"
docker compose exec -T flight-db psql -U flight -d flight -c "SELECT booking_id,seat_count,status FROM seat_reservations WHERE booking_id='$booking_id';"
curl -sS "http://localhost:8080/bookings/$booking_id"
```

Оба HTTP-ответа — `200`, бронирование — `CANCELLED`, резервация — `RELEASED`.
После первой отмены ключ рейса удалён. Количество мест вернулось к исходному:
повторная отмена не прибавляет места второй раз.

## 8. Показать ошибки и отсутствие бронирования при нехватке мест

```bash
curl -i 'http://localhost:8080/flights?origin=SVO'
curl -i http://localhost:8080/flights/999999999

curl -i -X POST http://localhost:8080/bookings \
  -H 'Content-Type: application/json' \
  -d '{"user_id":"defense-no-seats","flight_id":1,"passenger_name":"Ivan Ivanov","passenger_email":"ivan@example.com","seat_count":101}'

curl -sS 'http://localhost:8080/bookings?user_id=defense-no-seats'
```

Ожидаются соответственно `400`, `404`, `409` и пустой список `[]`.
У первого деморейса всего 100 мест, поэтому 101 место зарезервировать нельзя.
В Flight это `RESOURCE_EXHAUSTED`, Booking преобразует его в HTTP `409`.

## 9. Прямой gRPC: API key и идемпотентность

Для отправки gRPC-запросов используем одноразовый контейнер `grpcurl`.
При первом вызове Docker скачает образ утилиты. Установка программы на ноутбук
не требуется. Контракт передаём через файл, потому что server reflection не включён.

В этом проекте стандартное имя сети Compose — `hw3_default`. Вспомогательная
функция существует только в текущем терминале:

```bash
flight_rpc() {
  docker run --rm --network hw3_default \
    -v "$PWD/api:/protos:ro" \
    ghcr.io/fullstorydev/grpcurl:latest \
    -plaintext -import-path /protos -proto flight.proto "$@"
}

grpc_demo_key=$(docker compose exec -T flight printenv GRPC_API_KEY | tr -d '\r')
```

Без ключа:

```bash
flight_rpc -d "{\"id\":$flight_id}" \
  flight:50051 flight.v1.FlightService/GetFlight
```

Ожидается `Code: Unauthenticated`. С неправильным ключом будет та же ошибка:

```bash
flight_rpc -H 'x-api-key: wrong-key' -d "{\"id\":$flight_id}" \
  flight:50051 flight.v1.FlightService/GetFlight
```

С ключом из окружения Flight:

```bash
flight_rpc -H "x-api-key: $grpc_demo_key" -d "{\"id\":$flight_id}" \
  flight:50051 flight.v1.FlightService/GetFlight
```

Ожидается JSON рейса. Это прямой вызов Flight, минуя REST Booking.

Для проверки повторного резервирования выдели отдельный числовой ID из последовательности Booking DB:

```bash
reservation_booking_id=$(docker compose exec -T booking-db psql -U booking -d booking -Atqc "SELECT nextval(pg_get_serial_sequence('bookings', 'id'));" | tr -d '\r')

flight_rpc -H "x-api-key: $grpc_demo_key" \
  -d "{\"flight_id\":$flight_id,\"booking_id\":$reservation_booking_id,\"seat_count\":1}" \
  flight:50051 flight.v1.FlightService/ReserveSeats

flight_rpc -H "x-api-key: $grpc_demo_key" \
  -d "{\"flight_id\":$flight_id,\"booking_id\":$reservation_booking_id,\"seat_count\":1}" \
  flight:50051 flight.v1.FlightService/ReserveSeats

docker compose exec -T flight-db psql -U flight -d flight -c "SELECT id,booking_id,seat_count,status FROM seat_reservations WHERE booking_id='$reservation_booking_id';"
```

Оба ответа содержат один и тот же ID резервации. В таблице одна запись,
мест стало меньше на 1, а не на 2. HTTP POST бронирования не подходит для этой
демонстрации: каждый новый POST генерирует новый `booking_id`.

Верни место после прямого резервирования:

```bash
flight_rpc -H "x-api-key: $grpc_demo_key" -d "{\"booking_id\":$reservation_booking_id}" \
  flight:50051 flight.v1.FlightService/ReleaseReservation
flight_rpc -H "x-api-key: $grpc_demo_key" -d "{\"booking_id\":$reservation_booking_id}" \
  flight:50051 flight.v1.FlightService/ReleaseReservation
```

Ожидается `{}` без ошибки. Место вернётся один раз. Запись бронирования через
Booking в этом шаге не создаётся: напрямую вызывается только Flight API.

Утилита и её Docker-запуск описаны в [документации grpcurl](https://github.com/fullstorydev/grpcurl).

## 10. Показать retry при недоступности Flight

```bash
docker compose stop flight
curl -i --max-time 15 "http://localhost:8080/flights/$flight_id"
docker compose logs --since=1m --tail=30 booking
```

Ожидается HTTP `503` для `UNAVAILABLE` либо `504` для `DEADLINE_EXCEEDED`.
В логах Booking видны `gRPC attempt failed` с `attempt=1`, `attempt=2`, `attempt=3`.
Booking остаётся работающим. В `internal/rpc/retry.go` покажи максимум три попытки,
паузы 100/200 ms и фильтр двух временных кодов. Бизнес-ошибки не повторяются.

Обязательно верни Flight и после его запуска повтори запрос:

```bash
docker compose start flight
curl -i --max-time 15 "http://localhost:8080/flights/$flight_id"
```

Когда gRPC-сервер снова доступен, ожидается `200`. Если запрашиваешь сразу после
старта и сервер ещё запускается, подожди несколько секунд и повтори GET.

## 11. Показать переключение Sentinel

Перед остановкой проверь текущий адрес мастера и синхронизацию реплики:

```bash
redis_node=$(docker compose exec -T sentinel-1 redis-cli --raw -p 26379 SENTINEL get-master-addr-by-name mymaster | head -n 1 | tr -d '\r')

if [ "$redis_node" = redis-master ]; then
  replica_node=redis-replica
else
  replica_node=redis-master
fi

docker compose exec -T "$replica_node" redis-cli INFO replication
docker compose exec -T sentinel-1 redis-cli -p 26379 SENTINEL ckquorum mymaster
```

Нужны `master_link_status:up`, `master_sync_in_progress:0` и успешный кворум.

В отдельном терминале открой логи Sentinel:

```bash
cd /Users/tim/go/T-academy-soa/hw3
docker compose logs -f --tail=20 sentinel-1 sentinel-2 sentinel-3
```

В основном терминале останови текущий мастер:

```bash
stopped_redis_node="$redis_node"
docker compose stop "$stopped_redis_node"
curl -i --max-time 15 "http://localhost:8080/flights/$flight_id"
```

В текущем коде при ошибке кеша предусмотрено чтение PostgreSQL. Подожди примерно
10–30 секунд и запроси адрес снова:

```bash
docker compose exec -T sentinel-1 redis-cli --raw -p 26379 SENTINEL get-master-addr-by-name mymaster
docker compose logs --since=2m --tail=50 sentinel-1 sentinel-2 sentinel-3
docker compose logs --since=2m --tail=30 flight
```

Адрес мастера должен измениться. В Sentinel ищи `+sdown`, `+odown`,
`+switch-master`; в логах Redis-клиента Flight — `new master`.
Flight не перезапускали, клиент сам узнал новый адрес.

Верни остановленный узел:

```bash
docker compose start "$stopped_redis_node"

redis_node=$(docker compose exec -T sentinel-1 redis-cli --raw -p 26379 SENTINEL get-master-addr-by-name mymaster | head -n 1 | tr -d '\r')
docker compose exec -T "$redis_node" redis-cli INFO replication
docker compose exec -T "$stopped_redis_node" redis-cli INFO replication
docker compose ps
```

После синхронизации возвращённый узел имеет роль реплики и `master_link_status:up`.
Все одиннадцать контейнеров снова работают. Если роль ещё не изменилась или идёт
синхронизация, подожди несколько секунд и повтори INFO.

## 12. Какие места кода показать

| Что объясняешь | Что открыть |
|---|---|
| Контракт и кодогенерация | `api/flight.proto`, `api/flightv1/*.pb.go`, `Makefile` |
| Связь сгенерированного кода с нашим | `RegisterFlightServiceServer` в `cmd/flight/main.go`, `NewFlightServiceClient` в `cmd/booking/main.go` |
| Схема, 3NF, ограничения | `docs/er-diagram.md`, SQL в `migrations` |
| Автоматические миграции | `OpenDB` в `internal/platform/platform.go` |
| Создание бронирования | `createBooking` в `internal/booking/http.go`: GetFlight → ReserveSeats → INSERT |
| Транзакция резервирования | `ReserveSeats` в `internal/flight/server.go`: Begin → FOR UPDATE → UPDATE и INSERT → Commit |
| Транзакция возврата мест | `ReleaseReservation` в том же файле: UPDATE мест и статуса через один tx |
| Идемпотентность | Проверка существующей резервации по booking_id, UNIQUE в SQL, статус RELEASED при отмене |
| Ошибки | `status.Error(...)` в Flight и `rpcError` в Booking |
| API key | `internal/rpc/auth.go`, GRPC_API_KEY в Compose |
| Retry | `internal/rpc/retry.go` и подключение interceptor в Booking |
| Cache-aside, TTL, инвалидация | `internal/flight/cache.go` и вызовы кеша из `server.go` |
| Sentinel | `deploy/sentinel.conf`, Redis/Sentinel в Compose, `NewFailoverClient` в Flight |

Ограничение, которое важно честно объяснить: локальные транзакции PostgreSQL
атомарны, но между двумя сервисами нет общей атомарной транзакции. При ошибке
сохранения бронирования вызывается возврат мест; падение процесса или ошибка
самого возврата могут оставить частично выполненную межсервисную операцию.
Поэтому строгое требование пункта 5 о любых частичных изменениях полностью
не гарантировано. Circuit breaker из пункта 10 не реализован.

## Завершить демонстрацию

Оставить сервисы работающими — достаточно закрыть просмотр логов через Ctrl+C.
Для остановки всего проекта с сохранением данных в именованных томах:

```bash
docker compose down
```
