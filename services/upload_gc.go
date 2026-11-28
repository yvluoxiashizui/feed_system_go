package services

import (
	"os"
	"path/filepath"
	"time"
)

// 上传残留清理参数：分片目录超过一天没人动就删，孤儿对象超过一小时没人引用就删。
const (
	chunkGCTTL      = 24 * time.Hour
	chunkGCInterval = 10 * time.Minute
)

// StartChunkGC 清理过期的分片目录。
// 上传中途放弃时，Redis 里的记账会过期，磁盘上的分片不会——不清理就会一直占空间。
func StartChunkGC() {
	go func() {
		for {
			cleanExpiredChunks(time.Now())
			time.Sleep(chunkGCInterval)
		}
	}()
}

// cleanExpiredChunks 扫一遍分片目录，删掉超过 chunkGCTTL 没有写入的。
func cleanExpiredChunks(now time.Time) {
	root := filepath.Join(UploadDir(), uploadChunkDirNm)
	entries, err := os.ReadDir(root)
	if err != nil {
		return
	}
	for _, e := range entries {
		if !e.IsDir() {
			continue
		}
		dir := filepath.Join(root, e.Name())
		info, err := e.Info()
		if err != nil {
			continue
		}
		// 以目录的修改时间为准：每次写入分片都会刷新它
		if now.Sub(info.ModTime()) < chunkGCTTL {
			continue
		}
		os.RemoveAll(dir)
		if rdb != nil {
			rdb.Del(ctx, uploadedChunksKey(e.Name()))
		}
	}
}
