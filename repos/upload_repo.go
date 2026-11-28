package repos

import "feed/models"

// ReferencedPlayURLs 返回这批地址里，哪些还被视频记录引用着。
// 上传成功但发布失败的文件不会有记录指向它，用这个查询可以把它们挑出来。
func ReferencedPlayURLs(candidates []string) (map[string]bool, error) {
	out := make(map[string]bool, len(candidates))
	if len(candidates) == 0 {
		return out, nil
	}
	var urls []string
	if err := db.Model(&models.Video{}).Where("play_url IN ?", candidates).Pluck("play_url", &urls).Error; err != nil {
		return nil, err
	}
	for _, u := range urls {
		out[u] = true
	}
	return out, nil
}
