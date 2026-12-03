# Smart Warehouse

Склад на Go 1.23. HTTP-сервис WMS публикует Avro-события в Kafka через `kafka-go` и `goavro`. Consumer группы `warehouse-state-consumer` обновляет состояние в Cassandra через `gocql`. Compose запускает Kafka, Schema Registry, три узла Cassandra, Prometheus и Grafana.

## Запуск и проверка

Из директории `hw6`:

```bash
docker compose up -d --build --wait --wait-timeout 420
./demo.sh
```

Достаточно и `docker compose up` для запуска в текущем терминале. При старте служба `kafka-init` создаёт топики и регистрирует схемы. Служба `migrate` применяет CQL-миграции после запуска Cassandra и ждёт согласования схемы. Повторный запуск сохраняет данные на именованных томах.

Сценарий `demo.sh` требует Bash, `curl` и `jq`. Он проверяет все восемь сценариев задания, использует уникальные ID и восстанавливает остановленные сервисы при выходе. Ему нужны свободные локальные порты из таблицы.

| Компонент | Адрес |
| --- | --- |
| Swagger UI | [localhost:8083](http://localhost:8083/) |
| WMS | `http://localhost:8080/events` |
| Consumer | `http://localhost:8082/health`, `http://localhost:8082/metrics` |
| Schema Registry | `http://localhost:8081/subjects` |
| Prometheus | `http://localhost:9090` |
| Grafana | `http://localhost:3000/d/smart-warehouse`, логин и пароль `admin` |

### Отправка через Swagger UI

Откройте [Swagger UI](http://localhost:8083/), разверните `POST /events`, выберите пример и нажмите **Execute**. После приёмки можно отправить резерв, перемещение или отгрузку с тем же SKU. Для `GET /health` и `GET /metrics` переключайте сервер между consumer и WMS. Спецификация доступна по адресу [localhost:8083/openapi.yaml](http://localhost:8083/openapi.yaml).

### Отправка через curl

```bash
curl -fsS http://localhost:8080/events -H 'Content-Type: application/json' -d '{
  "event_type": "PRODUCT_RECEIVED",
  "product_id": "SKU-MANUAL",
  "zone_id": "ZONE-A",
  "quantity": 100,
  "schema_version": 2,
  "supplier_id": "SUP-001"
}'

docker compose logs -f consumer
```

`202 Accepted` означает, что Kafka подтвердила публикацию. WMS генерирует `event_id` и `occurred_at`, если они опущены. Для повтора передайте тот же `event_id`. Поле `occurred_at` содержит миллисекунды Unix. Версия по умолчанию — 1. Корректно кодируемые события с ошибкой предметной области, например с отрицательным количеством, публикуются для проверки consumer и DLQ.

| Событие | Поля операции | Эффект |
| --- | --- | --- |
| `PRODUCT_RECEIVED` | `product_id`, `zone_id`, `quantity`, в V2 опционально `supplier_id` | Увеличивает доступный остаток |
| `PRODUCT_SHIPPED` | `product_id`, `zone_id`, `quantity` | Уменьшает доступный остаток |
| `PRODUCT_MOVED` | `product_id`, `from_zone_id`, `to_zone_id`, `quantity` | Переносит доступный остаток между зонами |
| `PRODUCT_RESERVED` | `product_id`, `zone_id`, `quantity` | Переносит доступный остаток в резерв |
| `PRODUCT_RELEASED` | `product_id`, `zone_id`, `quantity` | Возвращает резерв в доступный остаток |
| `INVENTORY_COUNTED` | `product_id`, `zone_id`, `counted_quantity` | Устанавливает доступный остаток по пересчёту |
| `ORDER_CREATED` | `order_id`, `items` с `product_id`, `zone_id`, `quantity` | Создаёт заказ и резервирует все позиции |
| `ORDER_COMPLETED` | `order_id` | Списывает резерв по сохранённым позициям и завершает заказ |

Зона создаётся при первой складской операции. Её вместимость по умолчанию — 1 000 000 единиц, включая резервы. Заказ содержит от 1 до 20 позиций. Остатки и резерв не могут быть отрицательными.

## Модель Cassandra

| Таблица | Partition key | Clustering key | Запрос |
| --- | --- | --- | --- |
| `inventory_by_product_zone` | `product_id` | `zone_id` | Точный остаток SKU в зоне или все зоны SKU |
| `inventory_by_zone` | `zone_id` | `product_id` | Все SKU зоны или конкретный SKU в ней |
| `inventory_by_product` | `product_id` | — | Общие доступный остаток и резерв SKU, время последнего события |
| `zones` | `zone_id` | — | Вместимость и занятость зоны |
| `orders` | `order_id` | — | Статус заказа и позиции для завершения |
| `processed_events` | `event_id` | — | Проверка дубликата и аудит применённого события по ID |
| `event_intents` | `(kafka_partition, kafka_offset)` | — | Восстановление подготовленных изменений по позиции Kafka |

Примеры CQL для `docker compose exec cassandra-1 cqlsh localhost`:

```sql
CONSISTENCY QUORUM;
SELECT * FROM warehouse.inventory_by_product_zone WHERE product_id = 'SKU-MANUAL' AND zone_id = 'ZONE-A';
SELECT * FROM warehouse.inventory_by_product_zone WHERE product_id = 'SKU-MANUAL';
SELECT * FROM warehouse.inventory_by_product WHERE product_id = 'SKU-MANUAL';
SELECT * FROM warehouse.inventory_by_zone WHERE zone_id = 'ZONE-A';
```

## Гарантии обработки

- `warehouse-events` имеет одну партицию на склад. Один владелец партиции последовательно обрабатывает события, включая перемещения и заказы с несколькими SKU. Пропускная способность ограничена одним потоком обработки.
- Перед применением consumer проверяет `event_id` в `processed_events`. Для нового события он рассчитывает итоговые значения и сохраняет их по позиции Kafka с `INSERT … IF NOT EXISTS`. Один Cassandra logged batch записывает все затронутые проекции, зоны, заказ и отметку о применении. После успешной записи consumer синхронно фиксирует в Kafka следующий offset. Cassandra batch обеспечивает атомарность применения через batchlog. Параллельное чтение нескольких партиций во время записи может видеть промежуточные значения.
- При сбое во время batch или перед commit повторная доставка берёт сохранённые значения и повторяет тот же batch с тем же CQL timestamp. Timestamp растёт с offset, поэтому поздний повтор старой записи Cassandra уступает более новой. История событий и подготовленных изменений хранится в Cassandra без TTL. Топик событий также хранится без временного ограничения. Топик и состояние Cassandra принадлежат одной истории склада.
- Время события сравнивается с последним сохранённым временем каждого затронутого SKU и заказа. Если хотя бы для одного из них время меньше или равно сохранённому, consumer пропускает всё событие. Это правило действует и для перемещений между зонами, и для заказов с несколькими SKU.
- Невалидное событие отправляется в `warehouse-events-dlq` с причиной, кодом, исходным Avro в Base64, декодированными полями при возможности, временем ошибки и Kafka-метаданными. Consumer фиксирует offset после подтверждения записи в DLQ. При сбое между этими операциями возможен повтор DLQ с тем же ключом `topic:partition:offset`. Временные сбои Cassandra, Kafka или Schema Registry ведут к повтору текущей доставки без commit.
- В `datacenter1` настроены `NetworkTopologyStrategy` и RF=3. Для записи и чтения состояния используется `QUORUM`: достаточно двух реплик, а кворумы чтения и записи пересекаются. `ONE` требует меньше ответов реплик и может вернуть устаревшие данные. `ALL` требует все три. В шестом сценарии скрипт останавливает `cassandra-2`, применяет отгрузку и показывает результат чтения с каждым уровнем.

## Мониторинг

`/health` проверяет доступность лидеров Kafka, назначение партиции и чтение из Cassandra на `QUORUM`. Ответ consumer — HTTP 200 при успехе и HTTP 503 при отказе проверки.

`/metrics` содержит `consumer_lag{partition}`, `events_processed_total{event_type}`, гистограмму `event_processing_duration_seconds` и `cassandra_write_errors_total`. Лаг равен разнице между последним offset Kafka и следующим offset, сохранённым для группы. До первого commit используется начало партиции.

Prometheus получает лаг от отдельного процесса, который читает Kafka без вступления в группу. Поэтому метрика доступна при остановленном consumer. Алерт `WarehouseConsumerLagHigh` срабатывает после 12 секунд с лагом больше пяти событий. Его можно открыть в `http://localhost:9090/alerts`. В Grafana загружаются панели лага, пропускной способности, ошибок Cassandra и p95 времени обработки.

## Эволюция Avro

В subject `warehouse-events-value` используется `BACKWARD`. V2 добавляет в конец V1 поле `supplier_id` типа `["null","string"]` с `default: null`. WMS пишет Confluent-префикс с ID схемы. Consumer определяет версию по этому ID, декодирует с writer schema и явно читает `supplier_id` для V2. Миграция 002 добавляет колонку в аудит и две проекции остатков. Приёмка сохраняет в этих проекциях поставщика последней приёмки SKU в зоне. У V1 и V2 без поставщика это значение `null`.

```bash
curl -fsS http://localhost:8081/config/warehouse-events-value | jq
curl -fsS http://localhost:8081/subjects/warehouse-events-value/versions | jq
```

Добавление следующей версии:

1. Скопируйте текущую Avro-схему и добавьте поле со значением по умолчанию. Сохраните полные имена записей.
2. Проверьте схему через `POST /compatibility/subjects/warehouse-events-value/versions/latest` с JSON-полями `schemaType: "AVRO"` и `schema`, содержащим текст схемы. Убедитесь, что ответ содержит `is_compatible: true`.
3. Добавьте миграцию Cassandra для нового поля и поддержку новой версии в кодеке consumer. Сохраните ветки для старых ID и их значения по умолчанию.
4. Зарегистрируйте новую схему через `POST /subjects/warehouse-events-value/versions` и добавьте её в `kafka-init` для чистого развёртывания. После обновления consumer разрешите выбор новой версии в WMS.
5. Отправьте события старой и новой версий в один топик и сравните значения в Cassandra и записи в Registry.

## Остановка

```bash
docker compose down
```
