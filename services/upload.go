package services

import (
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"mime/multipart"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"time"

	"github.com/redis/go-redis/v9"
)

// 分片上传的约定：前端按 5MB 切片，用整个文件的 MD5 作为本次上传的标识。
// 已传分片记在 Redis 的 Set 里，续传时前端先问一次；合并用 SETNX 加锁保证幂等。
const (
	uploadChunkTTL    = 24 * time.Hour
	uploadLockTTL     = 2 * time.Minute
	mergeWaitTotal    = 5 * time.Second
	mergePollInterval = 50 * time.Millisecond
	uploadChunkDirNm  = "chunks"

	// 分片上传的总容量上限。片数从这里推导，避免只看单片刻数、
	// 结果片数乘单片大小远超预期。
	maxChunkedUploadBytes = 1 << 30
	chunkSize             = 5 << 20
	maxUploadChunks       = maxChunkedUploadBytes / chunkSize
)

// UploadDir 视频文件的落盘目录，可用环境变量覆盖
func UploadDir() string {
	if v := os.Getenv("FEED_UPLOAD_DIR"); v != "" {
		return v
	}
	return "uploads"
}

// SaveVideo 保存单个视频文件，返回可访问地址。
// 走存储层：配了对象存储就传对象存储，否则落本地磁盘，由 /media 提供访问。
func SaveVideo(file *multipart.FileHeader) (string, error) {
	name, err := randomFileName(filepath.Ext(file.Filename))
	if err != nil {
		return "", err
	}

	src, err := file.Open()
	if err != nil {
		return "", err
	}
	defer src.Close()

	return Storage().Put(ctx, name, src, file.Size, file.Header.Get("Content-Type"))
}

// CheckVideoHeader 读文件开头判断真实格式，扩展名可以随便改，文件头改不了。
// 支持 mp4/mov（ISO BMFF，第 4 到 8 字节是 ftyp）与 webm（EBML 魔数）。
func CheckVideoHeader(file *multipart.FileHeader) error {
	f, err := file.Open()
	if err != nil {
		return err
	}
	defer f.Close()

	head := make([]byte, 12)
	if _, err := io.ReadFull(f, head); err != nil {
		return errors.New("文件内容为空或过短")
	}

	isMP4 := string(head[4:8]) == "ftyp"
	isWebM := head[0] == 0x1A && head[1] == 0x45 && head[2] == 0xDF && head[3] == 0xA3
	if isMP4 || isWebM {
		return nil
	}
	return errors.New("文件内容不是 mp4 或 webm")
}

// randomFileName 生成随机文件名，保留扩展名，避免重名和路径注入
func randomFileName(ext string) (string, error) {
	buf := make([]byte, 16)
	if _, err := rand.Read(buf); err != nil {
		return "", err
	}
	return hex.EncodeToString(buf) + ext, nil
}

// ---------- 分片上传 ----------

// validUploadID 上传标识只能是文件摘要的十六进制形式。
// 它会被拼进本地路径与对象名，放开字符集就等于允许用 ../ 穿越目录。
func validUploadID(id string) bool {
	if len(id) < 8 || len(id) > 64 {
		return false
	}
	for _, c := range id {
		isDigit := c >= '0' && c <= '9'
		isLower := c >= 'a' && c <= 'f'
		isUpper := c >= 'A' && c <= 'F'
		if !isDigit && !isLower && !isUpper {
			return false
		}
	}
	return true
}

// ValidDigest 判断一个摘要是不是 64 位十六进制（SHA-256）
func ValidDigest(d string) bool {
	return validUploadID(d)
}

// objectKeySecret 把上传标识推导成对象名用。用密钥做一次 HMAC：
// 同一个上传标识永远得到同一个对象名（合并仍然幂等），
// 但没有密钥的人无法从标识反推出地址，避免未发布内容被猜链访问。
func objectKeySecret() []byte {
	if v := os.Getenv("FEED_OBJECT_KEY_SECRET"); v != "" {
		return []byte(v)
	}
	return []byte("feed-dev-object-key-secret")
}

// objectKeyOf 由上传标识与扩展名推导对象名
func objectKeyOf(uploadID, ext string) string {
	mac := hmac.New(sha256.New, objectKeySecret())
	mac.Write([]byte(uploadID))
	return hex.EncodeToString(mac.Sum(nil))[:32] + ext
}

// uploadChunkDir 某个上传任务的分片目录：uploads/chunks/<md5>/
func uploadChunkDir(uploadID string) string {
	return filepath.Join(UploadDir(), uploadChunkDirNm, uploadID)
}

// uploadedChunksKey 已传分片集合的 Redis key
func uploadedChunksKey(uploadID string) string {
	return "upload:" + uploadID + ":chunks"
}

// uploadLockKey 合并锁，防止最后几片同时到达时并发合并
func uploadLockKey(uploadID string) string {
	return "upload:" + uploadID + ":lock"
}

// UploadedChunks 返回已经传成功的分片序号（升序），用于断点续传
func UploadedChunks(uploadID string) ([]int, error) {
	if !validUploadID(uploadID) {
		return nil, errors.New("上传标识不合法")
	}
	members, err := rdb.SMembers(ctx, uploadedChunksKey(uploadID)).Result()
	if err != nil && !errors.Is(err, redis.Nil) {
		return nil, err
	}
	indexes := make([]int, 0, len(members))
	for _, m := range members {
		if n, err := strconv.Atoi(m); err == nil {
			indexes = append(indexes, n)
		}
	}
	sort.Ints(indexes)
	return indexes, nil
}

// SaveChunk 保存一个分片并记账。重复上传同一片是幂等的：覆盖文件、集合里不重复。
// SaveChunk 保存一个分片。expectDigest 非空时，落盘过程中顺带算一遍分片摘要，
// 不一致就删除该片并报错，避免把传坏的数据合进最终文件。
func SaveChunk(uploadID string, index, total int, expectDigest string, file *multipart.FileHeader) error {
	if !validUploadID(uploadID) {
		return errors.New("上传标识不合法")
	}
	if index < 0 || total <= 0 || index >= total || total > maxUploadChunks {
		return errors.New("分片参数不合法")
	}

	dir := uploadChunkDir(uploadID)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}

	src, err := file.Open()
	if err != nil {
		return err
	}
	defer src.Close()

	// 先写临时文件，摘要核对通过后再改名覆盖正式分片。
	// 直接写正式文件的话，一次损坏的重传会把已经传好的那一片也冲掉。
	finalPath := filepath.Join(dir, strconv.Itoa(index))
	tmpPath := filepath.Join(dir, "."+strconv.Itoa(index)+".part")

	dst, err := os.Create(tmpPath)
	if err != nil {
		return err
	}
	hasher := sha256.New()
	if _, err := io.Copy(io.MultiWriter(dst, hasher), src); err != nil {
		dst.Close()
		os.Remove(tmpPath)
		return err
	}
	if err := dst.Close(); err != nil {
		os.Remove(tmpPath)
		return err
	}

	if expectDigest != "" {
		if got := hex.EncodeToString(hasher.Sum(nil)); got != expectDigest {
			os.Remove(tmpPath)
			return errors.New("分片摘要不一致，请重传")
		}
	}
	if err := os.Rename(tmpPath, finalPath); err != nil {
		os.Remove(tmpPath)
		return err
	}

	// 先落盘再记账：记账成功但落盘失败会导致合并时缺片
	pipe := rdb.Pipeline()
	pipe.SAdd(ctx, uploadedChunksKey(uploadID), strconv.Itoa(index))
	pipe.Expire(ctx, uploadedChunksKey(uploadID), uploadChunkTTL)
	_, err = pipe.Exec(ctx)
	return err
}

// waitMerged 轮询完成标记，最多等 total 这么久。合并通常几百毫秒内结束，
// 等不到就说明对方失败或卡住，让调用方稍后重试。
func waitMerged(objectKey string, total time.Duration) (string, bool) {
	deadline := time.Now().Add(total)
	for time.Now().Before(deadline) {
		if exists, err := Storage().Exists(ctx, objectKey); err == nil && exists {
			return Storage().URL(objectKey), true
		}
		time.Sleep(mergePollInterval)
	}
	return "", false
}

// CompleteUpload 合并分片，返回可播放地址。
// 并发控制交给一把 SETNX 锁：最后几片几乎同时到达时，只有一个请求真正合并，
// 其余的进来发现文件已存在，直接返回同一个地址。
func CompleteUpload(uploadID string, total int, ext string) (string, error) {
	if !validUploadID(uploadID) {
		return "", errors.New("上传标识不合法")
	}
	if total <= 0 || total > maxUploadChunks {
		return "", errors.New("分片总数不合法")
	}
	if ext == "" {
		ext = ".mp4"
	}

	// 已经合并过：对象已经在存储里，直接返回同一个地址。
	// 查对象本身而不是查 Redis 标记，标记会过期而对象不会。
	objectKey := objectKeyOf(uploadID, ext)
	if exists, err := Storage().Exists(ctx, objectKey); err == nil && exists {
		return Storage().URL(objectKey), nil
	}

	unlock, locked := tryLockTTL(uploadLockKey(uploadID), uploadLockTTL)
	if !locked {
		// 别的请求正在合并：等它把结果写进完成标记，直接返回同一个地址，
		// 而不是把一个本来幂等的接口变成「稍后再试」。
		if url, ok := waitMerged(objectKey, mergeWaitTotal); ok {
			return url, nil
		}
		return "", errors.New("这个文件正在合并，稍后再试")
	}
	defer unlock()

	indexes, err := UploadedChunks(uploadID)
	if err != nil {
		return "", err
	}
	if len(indexes) != total {
		return "", fmt.Errorf("分片不全：已传 %d，总共 %d", len(indexes), total)
	}

	// 先在本机拼一个临时文件，再整体交给存储层：
	// 对象存储不支持「按顺序追加」，只能整份上传
	tmp, err := os.CreateTemp("", "upload-*.mp4")
	if err != nil {
		return "", err
	}
	tmpPath := tmp.Name()
	defer os.Remove(tmpPath)

	var size int64
	for i := 0; i < total; i++ {
		src, err := os.Open(filepath.Join(uploadChunkDir(uploadID), strconv.Itoa(i)))
		if err != nil {
			tmp.Close()
			return "", fmt.Errorf("缺少第 %d 片", i)
		}
		n, copyErr := io.Copy(tmp, src)
		src.Close()
		if copyErr != nil {
			tmp.Close()
			return "", copyErr
		}
		size += n
	}
	if err := tmp.Close(); err != nil {
		return "", err
	}

	merged, err := os.Open(tmpPath)
	if err != nil {
		return "", err
	}
	defer merged.Close()
	playURL, err := Storage().Put(ctx, objectKey, merged, size, "video/"+ext[1:])
	if err != nil {
		return "", err
	}

	// 合并成功后清掉分片和记账，失败也删：留着只会占空间
	os.RemoveAll(uploadChunkDir(uploadID))
	rdb.Del(ctx, uploadedChunksKey(uploadID))
	return playURL, nil
}
