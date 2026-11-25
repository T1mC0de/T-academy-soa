# Online Cinema Analytics

## Запуск

Из каталога `hw5`:

```bash
docker compose up --build -d
```

Инициализация Kafka topic, ClickHouse и PostgreSQL выполняется при запуске. Producer регистрирует Avro-схему в Schema Registry и создаёт тестовые события. Grafana доступна по адресу `http://localhost:3000` (admin/admin).

## Как идут данные

`POST http://localhost:8080/events` принимает JSON, проверяет поля события и отправляет Avro-сообщение в Kafka topic `movie-events`. Ключ сообщения — `user_id`, чтобы действия одного пользователя оставались в одной партиции. У topic 3 партиции и 2 реплики. ClickHouse читает сообщения через Kafka Engine, а materialized view сохраняет их в `raw_events`.

```bash
curl -X POST http://localhost:8080/events -H 'Content-Type: application/json' -d '{"event_id":"550e8400-e29b-41d4-a716-446655440000","user_id":"u-1","movie_id":"m-1","event_type":"VIEW_STARTED","timestamp":"2026-12-03T12:00:00Z","device_type":"TV","session_id":"s-1","progress_seconds":0}'
```

Отдельный aggregator читает `raw_events` и считает DAU, средний прогресс завершённых просмотров, топ фильмов, конверсию `VIEW_FINISHED / VIEW_STARTED` и retention D1/D7 от первого просмотра. Результаты записываются в таблицы ClickHouse и в PostgreSQL. Повторный расчёт обновляет значения. Интервал задаётся `AGGREGATION_INTERVAL` (по умолчанию 5 минут).

```bash
curl -X POST 'http://localhost:8082/recalculate?date=2026-12-03'
curl -X POST 'http://localhost:8082/export?date=2026-12-03'
```

После расчёта прошедшего дня aggregator выгружает метрики из PostgreSQL в JSON по адресу `s3://movie-analytics/daily/YYYY-MM-DD/aggregates.json`. Повторная выгрузка перезаписывает этот объект. В Compose используется RustFS как разрешённое заданием S3-совместимое хранилище. Grafana показывает cohort heatmap Day 0–7, DAU и конверсию по агрегатам ClickHouse.

## Проверка

```bash
make test
```

Команда поднимает стек и запускает Go-тесты, включая проверку пути события до ClickHouse, агрегации и выгрузки в S3. Остановить сервисы: `docker compose down`.
