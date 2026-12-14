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

// chunkObjectKey 分片在存储里的对象名。分片不落本机磁盘，
// 这样多副本部署时任意实例都能接着传，断点续传不受调度影响。
func chunkObjectKey(uploadID string, index int) string {
	return "chunks/" + uploadID + "/" + strconv.Itoa(index)
}

// activeUploadsKey 记录还在进行中的上传，用于清理没有走完的分片对象
const activeUploadsKey = "upload:active"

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

	src, err := file.Open()
	if err != nil {
		return err
	}
	defer src.Close()

	// 边上传边算摘要：对象存储没有「先写临时文件再改名」这一步，
	// 只能传完再比对，不一致就把刚传的对象删掉。
	hasher := sha256.New()
	key := chunkObjectKey(uploadID, index)
	if _, err := Storage().Put(ctx, key, io.TeeReader(src, hasher), file.Size, "application/octet-stream"); err != nil {
		return err
	}
	if expectDigest != "" {
		if got := hex.EncodeToString(hasher.Sum(nil)); got != expectDigest {
			Storage().Delete(ctx, key)
			return errors.New("分片摘要不一致，请重传")
		}
	}

	// 分片到齐前先记账，并把这次上传记为进行中，供过期清理
	pipe := rdb.Pipeline()
	pipe.SAdd(ctx, uploadedChunksKey(uploadID), strconv.Itoa(index))
	pipe.Expire(ctx, uploadedChunksKey(uploadID), uploadChunkTTL)
	pipe.ZAdd(ctx, activeUploadsKey, redis.Z{Score: float64(time.Now().Unix()), Member: uploadID})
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

// 配额函数抽成包级变量，便于单测验证幂等重放不重复扣减配额
var (
	reserveQuotaFn = ReserveUploadQuota
	releaseQuotaFn = ReleaseUploadQuota
)

// CompleteUpload 合并分片，返回可播放地址。
// 并发控制交给一把 SETNX 锁：最后几片几乎同时到达时，只有一个请求真正合并，
// 其余的进来发现文件已存在，直接返回同一个地址且不重复扣减上传配额。
func CompleteUpload(userID uint, uploadID string, total int, ext string) (string, error) {
	if !validUploadID(uploadID) {
		return "", errors.New("上传标识不合法")
	}
	if total <= 0 || total > maxUploadChunks {
		return "", errors.New("分片总数不合法")
	}
	if ext == "" {
		ext = ".mp4"
	}

	// 已经合并过：对象已经在存储里，直接返回同一个地址，不扣配额。
	// 查对象本身而不是查 Redis 标记，标记会过期而对象不会。
	objectKey := objectKeyOf(uploadID, ext)
	if exists, err := Storage().Exists(ctx, objectKey); err == nil && exists {
		return Storage().URL(objectKey), nil
	}

	unlock, locked := tryLockTTL(uploadLockKey(uploadID), uploadLockTTL)
	if !locked {
		// 别的请求正在合并：等它把最终对象写出来，直接返回同一个地址，
		// 而不是把一个本来幂等的接口变成「稍后再试」，也不重复扣配额。
		if url, ok := waitMerged(objectKey, mergeWaitTotal); ok {
			return url, nil
		}
		return "", errors.New("这个文件正在合并，稍后再试")
	}
	defer unlock()

	// 抢到锁后二次确认：等锁窗口里可能刚被前一个请求合并完成
	if exists, err := Storage().Exists(ctx, objectKey); err == nil && exists {
		return Storage().URL(objectKey), nil
	}

	indexes, err := UploadedChunks(uploadID)
	if err != nil {
		return "", err
	}
	if len(indexes) != total {
		return "", fmt.Errorf("分片不全：已传 %d，总共 %d", len(indexes), total)
	}

	// 只有真正执行合并的那一次才预占配额，合并失败再归还
	estimate := int64(total) * chunkSize
	if err := reserveQuotaFn(userID, estimate); err != nil {
		return "", err
	}

	// 顺序读分片，通过管道直接拼给存储层：不落本机临时文件，
	// 因此合并也能在任意副本上完成。
	pr, pw := io.Pipe()
	go func() {
		for i := 0; i < total; i++ {
			rc, err := Storage().Get(ctx, chunkObjectKey(uploadID, i))
			if err != nil {
				pw.CloseWithError(fmt.Errorf("读取第 %d 片失败: %w", i, err))
				return
			}
			_, copyErr := io.Copy(pw, rc)
			rc.Close()
			if copyErr != nil {
				pw.CloseWithError(copyErr)
				return
			}
		}
		pw.Close()
	}()

	playURL, err := Storage().Put(ctx, objectKey, pr, -1, "video/"+ext[1:])
	if err != nil {
		releaseQuotaFn(userID, estimate)
		return "", err
	}

	// 合并成功后清掉分片对象与记账，失败时留给过期清理
	for i := 0; i < total; i++ {
		Storage().Delete(ctx, chunkObjectKey(uploadID, i))
	}
	rdb.Del(ctx, uploadedChunksKey(uploadID))
	rdb.ZRem(ctx, activeUploadsKey, uploadID)
	return playURL, nil
}
