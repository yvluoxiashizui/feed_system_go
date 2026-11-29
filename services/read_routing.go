package services

import (
	"strconv"
	"time"
)

// 写后多久内的读走主库。从库复制是异步的，这期间的读可能看不到刚写的数据，
// 覆盖太长时间等于废掉读写分离，所以只给两秒，够一次「写完立刻刷新」。
const recentWriteTTL = 2 * time.Second

func recentWriteKey(userID uint) string {
	return "read:primary:" + strconv.FormatUint(uint64(userID), 10)
}

// markRecentWrite 写操作成功后调用，标记该用户接下来两秒的读走主库
func markRecentWrite(userID uint) {
	if rdb == nil || userID == 0 {
		return
	}
	rdb.Set(ctx, recentWriteKey(userID), "1", recentWriteTTL)
}

// recentWrite 判断该用户是否刚写过
func recentWrite(userID uint) bool {
	if rdb == nil || userID == 0 {
		return false
	}
	n, err := rdb.Exists(ctx, recentWriteKey(userID)).Result()
	return err == nil && n > 0
}
