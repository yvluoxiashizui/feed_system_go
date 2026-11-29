package bootstrap

import (
	"fmt"
	"log"
	"os"
	"time"

	"github.com/redis/go-redis/v9"
	"gorm.io/driver/mysql"
	"gorm.io/gorm"

	"feed/repos"
	"feed/services"
)

// Env 读取环境变量，未设置时回退到本地开发默认值
func Env(key, fallback string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return fallback
}

// dsn 拼 MySQL 连接串
func dsn(addr string) string {
	return fmt.Sprintf("%s:%s@tcp(%s)/%s?charset=utf8mb4&parseTime=True",
		Env("FEED_DB_USER", "goapp"),
		Env("FEED_DB_PASSWORD", "goapp123"),
		addr,
		Env("FEED_DB_NAME", "feed"),
	)
}

// tunePool 设置连接池参数
func tunePool(db *gorm.DB, maxOpen, maxIdle int) {
	sqlDB, err := db.DB()
	if err != nil {
		log.Fatal("获取数据库连接池失败: ", err)
	}
	sqlDB.SetMaxOpenConns(maxOpen)
	sqlDB.SetMaxIdleConns(maxIdle)
	sqlDB.SetConnMaxLifetime(time.Hour)
}

// OpenDB 连接 MySQL、配置连接池并注入数据层。
// 迁移只在 API 进程做，Worker 只连接不建表，避免两个进程同时执行 DDL。
//
// 主库负责写与事务；配了 FEED_DB_READ_ADDR 时再建一个从库连接池，
// 只读查询走它。没配时读也走主库，单机开发不需要起从库。
func OpenDB() *gorm.DB {
	db, err := gorm.Open(mysql.Open(dsn(Env("FEED_DB_ADDR", "127.0.0.1:3306"))), &gorm.Config{})
	if err != nil {
		log.Fatal("连接数据库失败: ", err)
	}
	tunePool(db, 100, 20)
	repos.SetDB(db)

	if readAddr := Env("FEED_DB_READ_ADDR", ""); readAddr != "" {
		readDB, err := gorm.Open(mysql.Open(dsn(readAddr)), &gorm.Config{})
		if err != nil {
			log.Fatal("连接从库失败: ", err)
		}
		// 读连接数按从库承受力单独配，上限比主库高
		tunePool(readDB, 200, 40)
		repos.SetReplica(readDB)
		log.Println("读写分离已启用，从库地址:", readAddr)
	}
	return db
}

// OpenRedis 创建 Redis 客户端并注入业务层
func OpenRedis() *redis.Client {
	rdb := redis.NewClient(&redis.Options{Addr: Env("FEED_REDIS_ADDR", "localhost:6379")})
	services.SetRedis(rdb)
	return rdb
}
