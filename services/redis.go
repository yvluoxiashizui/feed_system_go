package services

import "github.com/redis/go-redis/v9"

// rdb 全局 Redis 客户端，由 main 注入
var rdb *redis.Client

// SetRedis 注入 Redis 客户端
func SetRedis(r *redis.Client) {
	rdb = r
}

// PingRedis 探活 Redis
func PingRedis() error {
	return rdb.Ping(ctx).Err()
}

// CloseRedis 停机时关闭 Redis 客户端
func CloseRedis() {
	if rdb != nil {
		_ = rdb.Close()
	}
}
