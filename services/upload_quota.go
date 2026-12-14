package services

import (
	"errors"
	"fmt"
	"strconv"

	"github.com/redis/go-redis/v9"
)

// 每个用户的上传总容量配额。没有删除功能，额度只增不减，
// 换句话说是「累计上传量上限」，用来挡住单账号无限占盘。
const uploadQuotaBytes = 2 << 30 // 2GB

var reserveQuotaScript = redis.NewScript(`
local used = redis.call('INCRBY', KEYS[1], ARGV[1])
local limit = tonumber(ARGV[2])
if used > limit then
  redis.call('DECRBY', KEYS[1], ARGV[1])
  return 0
end
return 1
`)

func quotaKey(userID uint) string {
	return "upload:quota:" + strconv.FormatUint(uint64(userID), 10)
}

// ErrUploadQuotaExceeded 用户累计上传配额不足时返回，用于接口层映射 403
var ErrUploadQuotaExceeded = errors.New("已超过上传配额")

// ReserveUploadQuota 预占上传额度。返回错误说明超过配额，调用方应拒绝这次上传。
// 用 Lua 把「加」与「比较」合成一步，避免并发下两个请求同时通过检查。
func ReserveUploadQuota(userID uint, size int64) error {
	if size <= 0 || rdb == nil {
		return nil
	}
	ok, err := reserveQuotaScript.Run(ctx, rdb, []string{quotaKey(userID)}, size, uploadQuotaBytes).Int()
	if err != nil {
		// 配额依赖 Redis，Redis 故障时放行，避免把上传整体挡死
		return nil
	}
	if ok == 0 {
		return fmt.Errorf("%w %s", ErrUploadQuotaExceeded, humanSize(uploadQuotaBytes))
	}
	return nil
}

// ReleaseUploadQuota 上传失败时把预占的额度还回去。
func ReleaseUploadQuota(userID uint, size int64) {
	if size <= 0 || rdb == nil {
		return
	}
	rdb.DecrBy(ctx, quotaKey(userID), size)
}

// UsedUploadQuota 查询已用额度，供测试与调用方使用。
func UsedUploadQuota(userID uint) (int64, error) {
	if rdb == nil {
		return 0, errors.New("redis 未初始化")
	}
	n, err := rdb.Get(ctx, quotaKey(userID)).Int64()
	if errors.Is(err, redis.Nil) {
		return 0, nil
	}
	return n, err
}

// humanSize 把字节数换成带单位的文本，用于错误提示
func humanSize(n int64) string {
	const gb = 1 << 30
	const mb = 1 << 20
	if n >= gb {
		return fmt.Sprintf("%dGB", n/gb)
	}
	return fmt.Sprintf("%dMB", n/mb)
}
