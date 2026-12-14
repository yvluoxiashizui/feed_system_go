package services

import (
	"os"
	"path/filepath"
	"testing"
)

// 已合并完成的对象再次调用 CompleteUpload 时，应直接返回同一地址且不重复扣配额
func TestCompleteUploadIdempotentDoesNotRechargeQuota(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("FEED_UPLOAD_DIR", dir)

	origStore := store
	store = diskStore{}
	defer func() { store = origStore }()

	uploadID := "0123456789abcdef0123456789abcdef"
	key := objectKeyOf(uploadID, ".mp4")
	if err := os.WriteFile(filepath.Join(dir, key), []byte("merged-video"), 0o644); err != nil {
		t.Fatal(err)
	}

	reserveCalls := 0
	origReserve := reserveQuotaFn
	reserveQuotaFn = func(userID uint, size int64) error {
		reserveCalls++
		return nil
	}
	defer func() { reserveQuotaFn = origReserve }()

	got, err := CompleteUpload(7, uploadID, 3, ".mp4")
	if err != nil {
		t.Fatalf("幂等重放不应报错: %v", err)
	}
	want := "/media/" + key
	if got != want {
		t.Fatalf("返回地址 = %q，期望 %q", got, want)
	}
	if reserveCalls != 0 {
		t.Fatalf("已合并对象重放不应扣配额，实际调用 %d 次", reserveCalls)
	}
}
