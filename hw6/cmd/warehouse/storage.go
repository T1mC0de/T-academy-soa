package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/gocql/gocql"
)

const keyspace = "warehouse"

type store struct{ session *gocql.Session }

func openCassandra(ks string) (*gocql.Session, error) {
	hosts := strings.Split(env("CASSANDRA_HOSTS", "cassandra-1,cassandra-2,cassandra-3"), ",")
	cluster := gocql.NewCluster(hosts...)
	cluster.Keyspace = ks
	cluster.Consistency = gocql.Quorum
	cluster.ConnectTimeout = 5 * time.Second
	cluster.Timeout = 5 * time.Second
	cluster.PoolConfig.HostSelectionPolicy = gocql.DCAwareRoundRobinPolicy("datacenter1")
	return cluster.CreateSession()
}

func migrate(ctx context.Context) error {
	db, err := openCassandra("")
	if err != nil {
		return err
	}
	defer db.Close()
	paths, err := filepath.Glob("migrations/*.cql")
	if err != nil {
		return err
	}
	if len(paths) == 0 {
		return errors.New("no Cassandra migrations found")
	}
	for _, path := range paths {
		data, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		for _, cql := range strings.Split(string(data), ";") {
			cql = strings.TrimSpace(cql)
			if cql == "" {
				continue
			}
			if strings.HasPrefix(cql, "ALTER TABLE ") {
				fields := strings.Fields(cql)
				table := strings.SplitN(fields[2], ".", 2)
				var name string
				err := db.Query("SELECT column_name FROM system_schema.columns WHERE keyspace_name=? AND table_name=? AND column_name=?",
					table[0], table[1], fields[4]).WithContext(ctx).Scan(&name)
				if err == nil {
					continue
				}
				if !errors.Is(err, gocql.ErrNotFound) {
					return err
				}
			}
			if err := db.Query(cql).WithContext(ctx).Exec(); err != nil {
				return fmt.Errorf("%s: %w", path, err)
			}
			if err := db.AwaitSchemaAgreement(ctx); err != nil {
				return fmt.Errorf("%s: %w", path, err)
			}
		}
	}
	return nil
}

func missingOK(err error) error {
	if errors.Is(err, gocql.ErrNotFound) {
		return nil
	}
	return err
}

func (s store) stock(ctx context.Context, key stockKey) (stockRow, error) {
	row := stockRow{stockKey: key}
	err := s.session.Query("SELECT available_quantity,reserved_quantity,supplier_id FROM inventory_by_product_zone WHERE product_id=? AND zone_id=?",
		key.Product, key.Zone).WithContext(ctx).Scan(&row.Available, &row.Reserved, &row.Supplier)
	return row, missingOK(err)
}

func (s store) product(ctx context.Context, id string) (productRow, error) {
	row := productRow{Product: id}
	err := s.session.Query("SELECT total_available,total_reserved,last_event_at FROM inventory_by_product WHERE product_id=?",
		id).WithContext(ctx).Scan(&row.Available, &row.Reserved, &row.At)
	return row, missingOK(err)
}

func (s store) zone(ctx context.Context, id string) (zoneRow, error) {
	row := zoneRow{Zone: id, Capacity: zoneCapacity}
	err := s.session.Query("SELECT capacity,used_quantity FROM zones WHERE zone_id=?",
		id).WithContext(ctx).Scan(&row.Capacity, &row.Used)
	return row, missingOK(err)
}

func (s store) order(ctx context.Context, id string) (orderRow, error) {
	row := orderRow{ID: id}
	var items string
	err := s.session.Query("SELECT status,items,last_event_at FROM orders WHERE order_id=?",
		id).WithContext(ctx).Scan(&row.Status, &items, &row.At)
	if err != nil {
		return row, missingOK(err)
	}
	err = json.Unmarshal([]byte(items), &row.Items)
	return row, err
}

func (s store) processed(ctx context.Context, id string) (bool, error) {
	var found string
	err := s.session.Query("SELECT event_id FROM processed_events WHERE event_id=?", id).WithContext(ctx).Scan(&found)
	return err == nil, missingOK(err)
}

func (s store) intent(ctx context.Context, partition int, offset int64) (*plan, error) {
	var data string
	err := s.session.Query("SELECT plan FROM event_intents WHERE kafka_partition=? AND kafka_offset=?", partition, offset).
		WithContext(ctx).Scan(&data)
	if err != nil {
		return nil, missingOK(err)
	}
	var saved plan
	err = json.Unmarshal([]byte(data), &saved)
	return &saved, err
}

func (s store) save(ctx context.Context, partition int, offset int64, p *plan) (*plan, error) {
	data, err := json.Marshal(p)
	if err != nil {
		return nil, err
	}
	current := make(map[string]any)
	applied, err := s.session.Query("INSERT INTO event_intents (kafka_partition,kafka_offset,plan) VALUES (?,?,?) IF NOT EXISTS",
		partition, offset, string(data)).SerialConsistency(gocql.Serial).WithContext(ctx).MapScanCAS(current)
	if err != nil {
		writeErrors.Inc()
		return nil, err
	}
	if applied {
		return p, nil
	}
	return s.intent(ctx, partition, offset)
}

func (s store) apply(ctx context.Context, partition int, offset int64, p *plan) error {
	// All writes for a Kafka offset always use the same timestamp, even after an
	// ambiguous batch response. A newer offset wins if Cassandra replays a batch.
	const timestampOrigin = 1_700_000_000_000_000
	batch := s.session.NewBatch(gocql.LoggedBatch).WithContext(ctx).WithTimestamp(timestampOrigin + offset)
	for _, row := range p.Stock {
		for _, table := range []string{"inventory_by_product_zone", "inventory_by_zone"} {
			batch.Query("INSERT INTO "+table+" (product_id,zone_id,available_quantity,reserved_quantity,supplier_id) VALUES (?,?,?,?,?)",
				row.Product, row.Zone, row.Available, row.Reserved, row.Supplier)
		}
	}
	for _, row := range p.Products {
		batch.Query("INSERT INTO inventory_by_product (product_id,total_available,total_reserved,last_event_at) VALUES (?,?,?,?)",
			row.Product, row.Available, row.Reserved, row.At)
	}
	for _, row := range p.Zones {
		batch.Query("INSERT INTO zones (zone_id,capacity,used_quantity) VALUES (?,?,?)", row.Zone, row.Capacity, row.Used)
	}
	if row := p.Order; row != nil {
		items, err := json.Marshal(row.Items)
		if err != nil {
			return err
		}
		batch.Query("INSERT INTO orders (order_id,status,items,last_event_at) VALUES (?,?,?,?)",
			row.ID, row.Status, string(items), row.At)
	}
	batch.Query("INSERT INTO processed_events (event_id,event_type,occurred_at,kafka_partition,kafka_offset,schema_version,supplier_id) VALUES (?,?,?,?,?,?,?)",
		p.ID, p.Type, p.At, partition, offset, p.Version, p.Supplier)
	err := s.session.ExecuteBatch(batch)
	if err != nil {
		writeErrors.Inc()
	}
	return err
}

func (s store) health(ctx context.Context) error {
	var id string
	return missingOK(s.session.Query("SELECT product_id FROM inventory_by_product WHERE product_id=?", "__health_probe__").
		WithContext(ctx).Scan(&id))
}
