package flight

import (
	"context"
	"crypto/rand"
	"log/slog"
	"strconv"
	"time"

	"github.com/redis/go-redis/v9"
	"google.golang.org/protobuf/encoding/protojson"
	"google.golang.org/protobuf/proto"
)

const cacheTTL = 5 * time.Minute
const generationKey = "cache:generation"

type Cache struct{ client *redis.Client }

func NewCache(client *redis.Client) *Cache { return &Cache{client: client} }

func (c *Cache) get(ctx context.Context, key string, message proto.Message) (bool, string) {
	ctx, cancel := context.WithTimeout(ctx, 300*time.Millisecond)
	defer cancel()
	// Версия нужна, чтобы медленный запрос к БД не заполнил кеш после инвалидации.
	values, err := c.client.MGet(ctx, generationKey, key).Result()
	if err != nil {
		slog.Warn("cache miss", "key", key, "error", err)
		return false, ""
	}
	version, _ := values[0].(string)
	if data, ok := values[1].(string); ok && protojson.Unmarshal([]byte(data), message) == nil {
		slog.Info("cache hit", "key", key)
		return true, version
	}
	proto.Reset(message)
	slog.Info("cache miss", "key", key)
	return false, version
}

var cacheSet = redis.NewScript(`
if (redis.call('GET', KEYS[1]) or '') == ARGV[1] then
  return redis.call('SET', KEYS[2], ARGV[2], 'EX', ARGV[3])
end
return false`)

func (c *Cache) set(ctx context.Context, key, version string, message proto.Message) {
	data, err := protojson.Marshal(message)
	if err != nil {
		return
	}
	ctx, cancel := context.WithTimeout(ctx, 300*time.Millisecond)
	defer cancel()
	if err := cacheSet.Run(ctx, c.client, []string{generationKey, key}, version, string(data), int(cacheTTL.Seconds())).Err(); err != nil && err != redis.Nil {
		slog.Warn("cache write failed", "error", err)
	}
}

var cacheInvalidate = redis.NewScript(`
redis.call('SET', KEYS[1], ARGV[1], 'EX', ARGV[2])
return redis.call('DEL', KEYS[2], KEYS[3], KEYS[4])`)

func searchKey(origin, destination, date string) string {
	return "search:" + origin + ":" + destination + ":" + date
}

func (c *Cache) invalidate(id int64, origin, destination string, departure time.Time) {
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	keys := []string{generationKey, "flight:" + strconv.FormatInt(id, 10),
		searchKey(origin, destination, departure.UTC().Format(time.DateOnly)),
		searchKey(origin, destination, "any")}
	if err := cacheInvalidate.Run(ctx, c.client, keys, rand.Text(), int(cacheTTL.Seconds())).Err(); err != nil {
		slog.Warn("cache invalidation failed", "flight_id", id, "error", err)
	}
}
