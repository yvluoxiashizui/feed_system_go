package services

import (
	"context"
	"io"
	"strings"
	"testing"
)

// 替身存储：只记录被删掉的对象名
type fakeStore struct {
	deleted []string
}

func (f *fakeStore) Put(context.Context, string, io.Reader, int64, string) (string, error) {
	return "", nil
}

func (f *fakeStore) Exists(context.Context, string) (bool, error) { return false, nil }

func (f *fakeStore) URL(string) string { return "" }

func (f *fakeStore) Get(context.Context, string) (io.ReadCloser, error) {
	return io.NopCloser(strings.NewReader("")), nil
}

func (f *fakeStore) Delete(_ context.Context, key string) error {
	f.deleted = append(f.deleted, key)
	return nil
}

// 清理时要删掉这个上传的每一片，键名必须按 chunks/<标识>/<序号> 拼
func TestDeleteChunkObjects(t *testing.T) {
	store := &fakeStore{}
	deleteChunkObjects(context.Background(), store, "abc123", []int{0, 2})

	if len(store.deleted) != 2 {
		t.Fatalf("应删 2 个分片，实际 %d", len(store.deleted))
	}
	if store.deleted[0] != "chunks/abc123/0" || store.deleted[1] != "chunks/abc123/2" {
		t.Fatalf("删除的键不对: %v", store.deleted)
	}
}
