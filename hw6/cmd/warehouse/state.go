package main

import (
	"context"
	"math"
	"strings"
)

const zoneCapacity int64 = 1_000_000

type stockKey struct {
	Product string
	Zone    string
}

type balance struct {
	Available int64
	Reserved  int64
}

type stockRow struct {
	stockKey
	balance
	Supplier *string
}

type productRow struct {
	Product string
	balance
	At int64
}

type zoneRow struct {
	Zone     string
	Capacity int64
	Used     int64
}

type orderRow struct {
	ID     string
	Status string
	Items  []Item
	At     int64
}

type plan struct {
	ID       string
	Type     string
	At       int64
	Version  int
	Supplier *string
	Stock    []stockRow
	Products []productRow
	Zones    []zoneRow
	Order    *orderRow
}

type stateReader interface {
	stock(context.Context, stockKey) (stockRow, error)
	product(context.Context, string) (productRow, error)
	zone(context.Context, string) (zoneRow, error)
	order(context.Context, string) (orderRow, error)
}

func validID(s string) bool { return strings.TrimSpace(s) != "" && len(s) <= 160 }

func textValue(p *string) string {
	if p == nil {
		return ""
	}
	return *p
}

func validAmount(n *int64, minimum int64) bool {
	return n != nil && *n >= minimum && *n <= zoneCapacity
}

func buildPlan(ctx context.Context, db stateReader, e Event, version int) (*plan, error) {
	if !validID(e.ID) || e.At <= 0 {
		return nil, invalid("event_id and positive occurred_at are required")
	}
	result := &plan{ID: e.ID, Type: e.Type, At: e.At, Version: version}
	if e.Type == received {
		if e.Supplier != nil && !validID(*e.Supplier) {
			return nil, invalid("invalid supplier_id")
		}
		result.Supplier = e.Supplier
	}

	changes := make(map[stockKey]balance)
	add := func(key stockKey, available, reserved int64) {
		old := changes[key]
		changes[key] = balance{old.Available + available, old.Reserved + reserved}
	}

	switch e.Type {
	case created, completed:
		id := textValue(e.Order)
		if !validID(id) {
			return nil, invalid("order_id is required")
		}
		order, err := db.order(ctx, id)
		if err != nil {
			return nil, err
		}
		if e.At <= order.At {
			return nil, nil
		}
		items, status := e.Items, "CREATED"
		if e.Type == completed {
			if order.Status != "CREATED" {
				return nil, reject("STATE_CONFLICT", "order %s must have status CREATED", id)
			}
			items, status = order.Items, "COMPLETED"
		} else if order.Status != "" {
			return nil, reject("STATE_CONFLICT", "order %s already exists", id)
		}
		if len(items) == 0 || len(items) > 20 {
			return nil, invalid("orders require 1 to 20 items")
		}
		for _, item := range items {
			if !validID(item.Product) || !validID(item.Zone) || !validAmount(&item.Quantity, 1) {
				return nil, invalid("invalid product_id, zone_id or quantity in order item")
			}
			key := stockKey{item.Product, item.Zone}
			if e.Type == created {
				add(key, -item.Quantity, item.Quantity)
			} else {
				add(key, 0, -item.Quantity)
			}
		}
		result.Order = &orderRow{id, status, items, e.At}
	case received, shipped, moved, reserved, released, counted:
		product := textValue(e.Product)
		if !validID(product) {
			return nil, invalid("product_id is required")
		}
		if e.Type != counted && !validAmount(e.Quantity, 1) {
			return nil, invalid("quantity must be between 1 and %d", zoneCapacity)
		}
		if e.Type == moved {
			from, to := textValue(e.From), textValue(e.To)
			if !validID(from) || !validID(to) || from == to {
				return nil, invalid("from_zone_id and to_zone_id must be distinct zone IDs")
			}
			add(stockKey{product, from}, -*e.Quantity, 0)
			add(stockKey{product, to}, *e.Quantity, 0)
			break
		}
		zone := textValue(e.Zone)
		if !validID(zone) {
			return nil, invalid("zone_id is required")
		}
		key := stockKey{product, zone}
		switch e.Type {
		case received:
			add(key, *e.Quantity, 0)
		case shipped:
			add(key, -*e.Quantity, 0)
		case reserved:
			add(key, -*e.Quantity, *e.Quantity)
		case released:
			add(key, *e.Quantity, -*e.Quantity)
		case counted:
			if !validAmount(e.Count, 0) {
				return nil, invalid("counted_quantity must be between 0 and %d", zoneCapacity)
			}
			add(key, 0, 0)
		}
	default:
		return nil, invalid("unknown event_type %q", e.Type)
	}

	products := make(map[string]productRow)
	for key := range changes {
		if _, loaded := products[key.Product]; loaded {
			continue
		}
		row, err := db.product(ctx, key.Product)
		if err != nil {
			return nil, err
		}
		if e.At <= row.At {
			return nil, nil
		}
		products[key.Product] = row
	}

	zoneChanges := make(map[string]int64)
	productChanges := make(map[string]balance)
	for key, change := range changes {
		row, err := db.stock(ctx, key)
		if err != nil {
			return nil, err
		}
		if e.Type == counted {
			change.Available = *e.Count - row.Available
		}
		row.Available += change.Available
		row.Reserved += change.Reserved
		if row.Available < 0 || row.Reserved < 0 {
			return nil, reject("INSUFFICIENT_STOCK", "insufficient stock for %s in %s", key.Product, key.Zone)
		}
		if e.Type == received {
			row.Supplier = e.Supplier
		}
		result.Stock = append(result.Stock, row)
		zoneChanges[key.Zone] += change.Available + change.Reserved
		old := productChanges[key.Product]
		productChanges[key.Product] = balance{old.Available + change.Available, old.Reserved + change.Reserved}
	}

	for id, change := range productChanges {
		product := products[id]
		if (change.Available > 0 && product.Available > math.MaxInt64-change.Available) ||
			(change.Reserved > 0 && product.Reserved > math.MaxInt64-change.Reserved) {
			return nil, reject("QUANTITY_OVERFLOW", "stock total exceeds bigint for %s", id)
		}
		product.Available += change.Available
		product.Reserved += change.Reserved
		product.At = e.At
		result.Products = append(result.Products, product)
	}
	for id, change := range zoneChanges {
		zone, err := db.zone(ctx, id)
		if err != nil {
			return nil, err
		}
		zone.Used += change
		if zone.Used < 0 || zone.Used > zone.Capacity {
			return nil, reject("ZONE_CAPACITY", "zone %s would hold %d units with capacity %d", id, zone.Used, zone.Capacity)
		}
		result.Zones = append(result.Zones, zone)
	}
	return result, nil
}
