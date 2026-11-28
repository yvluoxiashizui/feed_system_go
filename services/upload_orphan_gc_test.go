package services

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

// 没有引用的旧文件要被删掉；有引用的、以及刚上传的都要留下
func TestCleanOrphanFiles(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("FEED_UPLOAD_DIR", dir)

	old := time.Now().Add(-2 * time.Hour)
	mk := func(name string, mod time.Time) string {
		p := filepath.Join(dir, name)
		if err := os.WriteFile(p, []byte("x"), 0o644); err != nil {
			t.Fatal(err)
		}
		os.Chtimes(p, mod, mod)
		return p
	}

	orphan := mk("orphan.mp4", old)
	kept := mk("kept.mp4", old)
	fresh := mk("fresh.mp4", time.Now())

	// 用真实的仓储查询需要数据库，这里替换成固定结果
	original := referencedURLs
	referencedURLs = func(urls []string) (map[string]bool, error) {
		return map[string]bool{"/media/kept.mp4": true}, nil
	}
	defer func() { referencedURLs = original }()

	cleanOrphanFiles(time.Now())

	if _, err := os.Stat(orphan); !os.IsNotExist(err) {
		t.Fatalf("无引用的旧文件应被删除: %v", err)
	}
	if _, err := os.Stat(kept); err != nil {
		t.Fatalf("有引用的文件被误删: %v", err)
	}
	if _, err := os.Stat(fresh); err != nil {
		t.Fatalf("刚上传的文件被误删: %v", err)
	}
}
