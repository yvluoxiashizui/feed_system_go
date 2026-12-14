package services

import (
	"os"
	"path/filepath"
	"time"

	"feed/repos"
)

// 孤儿对象清理参数：上传成功但没发布的文件，超过一小时仍无引用就删除。
const (
	orphanGCTTL      = time.Hour
	orphanGCInterval = 30 * time.Minute
)

// referencedURLs 查一批地址里哪些仍被引用。抽成变量是为了单测能替换掉数据库查询。
var referencedURLs = repos.ReferencedPlayURLs

// StartOrphanGC 清理只上传、没有发布引用的文件，收到 stop 信号时退出。
// 上传成功但发布失败时，对象存储（或本地目录）里会留下没有任何记录指向的文件，
// 不清理就会一直占空间；这里只处理本地磁盘，对象存储需要列目录能力，另行处理。
func StartOrphanGC(stop <-chan struct{}) {
	go func() {
		cleanOrphanFiles(time.Now())
		ticker := time.NewTicker(orphanGCInterval)
		defer ticker.Stop()
		for {
			select {
			case <-stop:
				return
			case <-ticker.C:
				cleanOrphanFiles(time.Now())
			}
		}
	}()
}

// cleanOrphanFiles 扫一遍上传目录顶层文件，删掉过期且没有引用的。
func cleanOrphanFiles(now time.Time) {
	if _, ok := Storage().(diskStore); !ok {
		return
	}
	dir := UploadDir()
	entries, err := os.ReadDir(dir)
	if err != nil {
		return
	}

	type candidate struct {
		name string
		url  string
	}
	var candidates []candidate
	for _, e := range entries {
		if e.IsDir() {
			continue // 分片目录由分片清理任务负责
		}
		info, err := e.Info()
		if err != nil {
			continue
		}
		if now.Sub(info.ModTime()) < orphanGCTTL {
			continue
		}
		candidates = append(candidates, candidate{
			name: e.Name(),
			url:  "/media/" + e.Name(),
		})
	}
	if len(candidates) == 0 {
		return
	}

	urls := make([]string, 0, len(candidates))
	for _, c := range candidates {
		urls = append(urls, c.url)
	}
	referenced, err := referencedURLs(urls)
	if err != nil {
		return // 查询失败时不动手，宁可多留一轮
	}

	for _, c := range candidates {
		if referenced[c.url] {
			continue
		}
		os.Remove(filepath.Join(dir, c.name))
	}
}
