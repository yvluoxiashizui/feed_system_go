package services

import (
	"context"
	"strconv"
	"time"

	"github.com/redis/go-redis/v9"
)

// 分片清理参数：进行中的上传超过一天没有新分片，就把它的分片对象删掉。
const (
	chunkGCTTL      = 24 * time.Hour
	chunkGCInterval = 10 * time.Minute
)

// StartChunkGC 清理没有走完的上传留下的分片对象，收到 stop 信号时退出。
// 分片存在对象存储里，放弃的上传不会自己消失，要靠这里定期删。
func StartChunkGC(stop <-chan struct{}) {
	go func() {
		cleanExpiredChunks(time.Now())
		ticker := time.NewTicker(chunkGCInterval)
		defer ticker.Stop()
		for {
			select {
			case <-stop:
				return
			case <-ticker.C:
				cleanExpiredChunks(time.Now())
			}
		}
	}()
}

// cleanExpiredChunks 找出超时未更新的上传，逐个删掉它的分片对象与记账。
func cleanExpiredChunks(now time.Time) {
	if rdb == nil {
		return
	}
	deadline := strconv.FormatInt(now.Add(-chunkGCTTL).Unix(), 10)
	stale, err := rdb.ZRangeByScore(ctx, activeUploadsKey, &redis.ZRangeBy{Max: deadline}).Result()
	if err != nil {
		return
	}
	for _, uploadID := range stale {
		members, err := rdb.SMembers(ctx, uploadedChunksKey(uploadID)).Result()
		if err != nil {
			continue
		}
		indexes := make([]int, 0, len(members))
		for _, m := range members {
			if n, err := strconv.Atoi(m); err == nil {
				indexes = append(indexes, n)
			}
		}
		deleteChunkObjects(ctx, Storage(), uploadID, indexes)

		rdb.Del(ctx, uploadedChunksKey(uploadID))
		rdb.ZRem(ctx, activeUploadsKey, uploadID)
	}
}

// deleteChunkObjects 删除一次上传的全部分片对象。抽出来是为了单测能传替身存储。
func deleteChunkObjects(ctx context.Context, store ObjectStore, uploadID string, indexes []int) {
	for _, i := range indexes {
		store.Delete(ctx, chunkObjectKey(uploadID, i))
	}
}
