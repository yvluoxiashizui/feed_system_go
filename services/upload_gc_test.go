package services

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestCleanExpiredChunks(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("FEED_UPLOAD_DIR", dir)

	oldDir := filepath.Join(dir, uploadChunkDirNm, "oldchunk01")
	newDir := filepath.Join(dir, uploadChunkDirNm, "newchunk01")
	for _, d := range []string{oldDir, newDir} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
		os.WriteFile(filepath.Join(d, "0"), []byte("x"), 0o644)
	}
	// 把老目录的修改时间往前挪两天
	old := time.Now().Add(-48 * time.Hour)
	os.Chtimes(oldDir, old, old)

	cleanExpiredChunks(time.Now())

	if _, err := os.Stat(oldDir); !os.IsNotExist(err) {
		t.Fatalf("过期目录未被删除: %v", err)
	}
	if _, err := os.Stat(newDir); err != nil {
		t.Fatalf("未过期目录被误删: %v", err)
	}
}
