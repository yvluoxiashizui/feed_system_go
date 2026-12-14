package repos

import "gorm.io/gorm"

// db 主库连接，所有写操作与事务都走它
var db *gorm.DB

// replica 从库连接，只读查询走它；未配置时回落到主库
var replica *gorm.DB

// SetDB 注入主库连接
func SetDB(d *gorm.DB) {
	db = d
}

// SetReplica 注入从库连接。不调用时读查询会走主库，
// 单机开发环境不需要起从库。
func SetReplica(d *gorm.DB) {
	replica = d
}

// readDB 返回读连接：配了从库就用从库，否则用主库
func readDB() *gorm.DB {
	if replica != nil {
		return replica
	}
	return db
}

// Ping 探活主库连接
func Ping() error {
	sqlDB, err := db.DB()
	if err != nil {
		return err
	}
	return sqlDB.Ping()
}

// Close 停机时关闭主库与从库连接池
func Close() {
	if db != nil {
		if sqlDB, err := db.DB(); err == nil {
			_ = sqlDB.Close()
		}
	}
	if replica != nil {
		if sqlDB, err := replica.DB(); err == nil {
			_ = sqlDB.Close()
		}
	}
}
