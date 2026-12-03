#!/usr/bin/env bash
set -euo pipefail
cd "$(dirname "$0")"

producer=http://localhost:8080
consumer=http://localhost:8082
prometheus=http://localhost:9090
registry=http://localhost:8081
run="$(date +%s)-$$"
zone_a="ZONE-A-$run"
zone_b="ZONE-B-$run"
order="ORDER-$run"
clock="$(date +%s)000"
restore_consumer=false
restore_node=false

cleanup() {
  if $restore_node; then docker start cassandra-2 >/dev/null; fi
  if $restore_consumer; then docker compose start consumer >/dev/null; fi
}
trap cleanup EXIT

wait_for() {
  local description=$1
  shift
  local attempt
  for ((attempt=0; attempt<60; attempt++)); do
    if "$@"; then return 0; fi
    sleep 2
  done
  echo "Timed out: $description" >&2
  return 1
}

post() {
  curl -fsS "$producer/events" -H 'Content-Type: application/json' --data "$1" | jq -e .
}

event() {
  local step=$1 type=$2 extra=$3 payload
  clock=$((clock + 1))
  payload="$(jq -cn --arg id "$run-$step" --arg type "$type" --argjson time "$clock" \
    --argjson extra "$extra" '{event_id:$id,event_type:$type,occurred_at:$time} + $extra')"
  post "$payload" >/dev/null
}

stock_args() {
  jq -cn --arg product "SKU-$1-$run" --arg zone "${3:-$zone_a}" --argjson n "$2" \
    '{product_id:$product,zone_id:$zone,quantity:$n}'
}

cql() {
  docker compose exec -T cassandra-1 cqlsh localhost -e "CONSISTENCY ${2:-QUORUM}; $1"
}

cql_matches() {
  local rows
  rows="$(cql "$1")" || return 1
  jq -e "$2" <<<"$(awk '/^ *\{/ {print}' <<<"$rows")" >/dev/null
}

stock() {
  cql_matches "SELECT JSON available_quantity,reserved_quantity,supplier_id FROM warehouse.inventory_by_product_zone WHERE product_id='SKU-$1-$run' AND zone_id='$2'" "$3"
}

processed() {
  docker compose logs --no-color consumer | grep -F "event_id=$run-$1 " | grep -F "outcome=$2" >/dev/null
}

await_event() {
  wait_for "$1 to be $2" processed "$1" "$2"
}

three_nodes() {
  [ "$(docker compose exec -T cassandra-1 nodetool status | awk '/^UN / {n++} END {print n+0}')" -eq 3 ]
}

node_down() {
  docker compose exec -T cassandra-1 nodetool status | grep '^DN ' >/dev/null
}

lag_at_least() {
  local minimum=$1
  curl -fsSG "$prometheus/api/v1/query" --data-urlencode 'query=consumer_lag' |
    jq -e --argjson minimum "$minimum" 'any(.data.result[]; (.value[1] | tonumber) >= $minimum)' >/dev/null
}

lag_zero() {
  curl -fsSG "$prometheus/api/v1/query" --data-urlencode 'query=consumer_lag' |
    jq -e 'any(.data.result[]; (.value[1] | tonumber) == 0)' >/dev/null
}

alert_firing() {
  curl -fsS "$prometheus/api/v1/alerts" |
    jq -e '.data.alerts | any(.labels.alertname == "WarehouseConsumerLagHigh" and .state == "firing")' >/dev/null
}

grafana_ready() {
  curl -fsS -u admin:admin http://localhost:3000/api/dashboards/uid/smart-warehouse |
    jq -e '.dashboard.panels | length >= 3' >/dev/null
}

wait_for "consumer health" curl -fs "$consumer/health"
printf '\n1. Базовый цикл\n'
event base-receive PRODUCT_RECEIVED "$(stock_args 001 100)"
await_event base-receive applied
stock 001 "$zone_a" '.available_quantity == 100 and .reserved_quantity == 0'
event base-reserve PRODUCT_RESERVED "$(stock_args 001 30)"
await_event base-reserve applied
stock 001 "$zone_a" '.available_quantity == 70 and .reserved_quantity == 30'
event base-move PRODUCT_MOVED "$(jq -cn --arg product "SKU-001-$run" --arg from "$zone_a" --arg to "$zone_b" \
  '{product_id:$product,from_zone_id:$from,to_zone_id:$to,quantity:20}')"
await_event base-move applied
stock 001 "$zone_a" '.available_quantity == 50'
stock 001 "$zone_b" '.available_quantity == 20'
event base-ship PRODUCT_SHIPPED "$(stock_args 001 10)"
event base-release PRODUCT_RELEASED "$(stock_args 001 3)"
event base-count INVENTORY_COUNTED "$(jq -cn --arg p "SKU-001-$run" --arg z "$zone_a" \
  '{product_id:$p,zone_id:$z,counted_quantity:40}')"
order_items="$(jq -cn --arg id "$order" --arg p "SKU-001-$run" --arg a "$zone_a" --arg b "$zone_b" \
  '{order_id:$id,items:[{product_id:$p,zone_id:$a,quantity:15},{product_id:$p,zone_id:$b,quantity:5}]}')"
event base-order ORDER_CREATED "$order_items"
await_event base-order applied
stock 001 "$zone_a" '.available_quantity == 25 and .reserved_quantity == 42'
stock 001 "$zone_b" '.available_quantity == 15 and .reserved_quantity == 5'
cql_matches "SELECT JSON status FROM warehouse.orders WHERE order_id='$order'" '.status == "CREATED"'
event base-complete ORDER_COMPLETED "$(jq -cn --arg id "$order" '{order_id:$id}')"
await_event base-complete applied
stock 001 "$zone_a" '.available_quantity == 25 and .reserved_quantity == 27'
stock 001 "$zone_b" '.available_quantity == 15 and .reserved_quantity == 0'
cql_matches "SELECT JSON status FROM warehouse.orders WHERE order_id='$order'" '.status == "COMPLETED"'

printf '\n2. Повтор события\n'
event duplicate PRODUCT_RECEIVED "$(stock_args 002 50)"
await_event duplicate applied
event duplicate PRODUCT_RECEIVED "$(stock_args 002 50 | jq --argjson ts "$clock" '. + {occurred_at:$ts}')"
await_event duplicate duplicate
stock 002 "$zone_a" '.available_quantity == 50'

printf '\n3. Три проекции в Cassandra\n'
event projections PRODUCT_RECEIVED "$(stock_args 003 100)"
await_event projections applied
stock 003 "$zone_a" '.available_quantity == 100'
cql_matches "SELECT JSON total_available,total_reserved FROM warehouse.inventory_by_product WHERE product_id='SKU-003-$run'" \
  '.total_available == 100 and .total_reserved == 0'
cql_matches "SELECT JSON available_quantity FROM warehouse.inventory_by_zone WHERE zone_id='$zone_a' AND product_id='SKU-003-$run'" \
  '.available_quantity == 100'

printf '\n4. Опоздавшее событие\n'
event old-receive PRODUCT_RECEIVED "$(stock_args 004 100 | jq '.occurred_at = 1000')"
event old-ship PRODUCT_SHIPPED "$(stock_args 004 20 | jq '.occurred_at = 5000')"
event old-late PRODUCT_RECEIVED "$(stock_args 004 50 | jq '.occurred_at = 2000')"
await_event old-late out_of_order
stock 004 "$zone_a" '.available_quantity == 80'

printf '\n5. DLQ и продолжение обработки\n'
event invalid PRODUCT_SHIPPED "$(stock_args 005 -5)"
event valid-after-dlq PRODUCT_RECEIVED "$(stock_args 005 10)"
await_event invalid dlq
await_event valid-after-dlq applied
stock 005 "$zone_a" '.available_quantity == 10'
dlq="$(docker compose exec -T kafka kafka-console-consumer --bootstrap-server kafka:9092 \
  --topic warehouse-events-dlq --from-beginning --timeout-ms 3000 2>/dev/null || true)"
jq -s -e --arg id "$run-invalid" 'any(.[]; .original_event.event_id == $id and
  .original_event.quantity == -5 and .error_code == "VALIDATION_ERROR" and
  (.error_reason | length > 0) and .kafka_metadata.partition == 0 and
  (.original_value_base64 | length > 0) and .failed_at != null)' <<<"$dlq" >/dev/null

printf '\n6. Три узла Cassandra и QUORUM при отказе одного узла\n'
wait_for "three Cassandra nodes in state UN" three_nodes
event outage-receive PRODUCT_RECEIVED "$(stock_args 006 200)"
await_event outage-receive applied
restore_node=true
docker stop cassandra-2 >/dev/null
wait_for "Cassandra detects the stopped node" node_down
event outage-ship PRODUCT_SHIPPED "$(stock_args 006 50)"
await_event outage-ship applied
stock 006 "$zone_a" '.available_quantity == 150'
read_total="SELECT total_available FROM warehouse.inventory_by_product WHERE product_id='SKU-006-$run';"
cql "$read_total" ONE
cql "$read_total" QUORUM
if cql "$read_total" ALL; then
  echo "CL=ALL unexpectedly succeeded with a node down" >&2
  exit 1
fi
docker start cassandra-2 >/dev/null
restore_node=false
wait_for "Cassandra node rejoins" three_nodes

printf '\n7. Метрики, Grafana и алерт лага\n'
curl -fsS "$consumer/health" | jq -e '.status == "ok"' >/dev/null
metrics="$(curl -fsS "$consumer/metrics")"
grep -E 'events_processed_total\{event_type="PRODUCT_RECEIVED"\} [1-9]' <<<"$metrics"
grep -E 'event_processing_duration_seconds_count [1-9]' <<<"$metrics"
grep -F 'cassandra_write_errors_total ' <<<"$metrics"
grep -F 'consumer_lag{partition="0"}' <<<"$metrics"
wait_for "Grafana dashboard" grafana_ready
restore_consumer=true
docker compose stop consumer >/dev/null
for ((i=1; i<=10; i++)); do
  event "lag-$i" PRODUCT_RECEIVED "$(stock_args 007 1)"
done
wait_for "lag to reach ten" lag_at_least 10
wait_for "Prometheus lag alert" alert_firing
docker compose start consumer >/dev/null
restore_consumer=false
await_event lag-10 applied
wait_for "lag to return to zero" lag_zero
stock 007 "$zone_a" '.available_quantity == 10'

printf '\n8. V1 и V2 в одном topic\n'
event schema-v1 PRODUCT_RECEIVED "$(stock_args 008-V1 5)"
event schema-v2 PRODUCT_RECEIVED "$(stock_args 008-V2 6 | jq '. + {schema_version:2,supplier_id:"SUP-001"}')"
event schema-v1-again PRODUCT_RECEIVED "$(stock_args 008-V1 1)"
await_event schema-v1-again applied
stock 008-V1 "$zone_a" '.available_quantity == 6 and .supplier_id == null'
stock 008-V2 "$zone_a" '.available_quantity == 6 and .supplier_id == "SUP-001"'
cql_matches "SELECT JSON supplier_id,schema_version FROM warehouse.processed_events WHERE event_id='$run-schema-v1'" \
  '.schema_version == 1 and .supplier_id == null'
cql_matches "SELECT JSON supplier_id,schema_version FROM warehouse.processed_events WHERE event_id='$run-schema-v2'" \
  '.schema_version == 2 and .supplier_id == "SUP-001"'
curl -fsS "$registry/subjects/warehouse-events-value/versions" | jq -e '. == [1,2]'
curl -fsS "$registry/config/warehouse-events-value" | jq -e '.compatibilityLevel == "BACKWARD"'
printf '\nВсе восемь сценариев пройдены. ID запуска %s\n' "$run"
