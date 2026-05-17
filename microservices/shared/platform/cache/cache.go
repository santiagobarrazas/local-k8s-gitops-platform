package cache

import (
	"context"
	"time"

	"github.com/redis/go-redis/v9"
)

type Client struct {
	RDB *redis.Client
}

func Connect(addr string) *Client {
	return &Client{RDB: redis.NewClient(&redis.Options{Addr: addr})}
}

func (c *Client) Get(ctx context.Context, key string) ([]byte, bool) {
	if c == nil || c.RDB == nil {
		return nil, false
	}
	value, err := c.RDB.Get(ctx, key).Bytes()
	return value, err == nil
}

func (c *Client) Set(ctx context.Context, key string, value []byte, ttl time.Duration) {
	if c == nil || c.RDB == nil {
		return
	}
	_ = c.RDB.Set(ctx, key, value, ttl).Err()
}

func (c *Client) DeletePattern(ctx context.Context, pattern string) {
	if c == nil || c.RDB == nil {
		return
	}
	var cursor uint64
	for {
		keys, next, err := c.RDB.Scan(ctx, cursor, pattern, 100).Result()
		if err != nil {
			return
		}
		if len(keys) > 0 {
			_ = c.RDB.Del(ctx, keys...).Err()
		}
		cursor = next
		if cursor == 0 {
			return
		}
	}
}
