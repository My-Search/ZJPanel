package logmap

import (
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"hash"
	"io"
	"os"
	"path/filepath"
)

// 每读满一整个 ring 的有效记录，上一段才确定会被覆盖。只记录这个边界和
// 校验值，不持久化任何 IP、路径、UA、GeoIP 等内容。解析规则变更时升级文件版本。
type logPrefix struct {
	Offset, Total, Failed, Valid int64
	Latest                       int64
}

type replayCheckpoint struct {
	Skip    logPrefix
	Through int64 // 校验范围包括保留段，不能只验证准备跳过的内容
	Window  int64
	Digest  [sha256.Size]byte
}

func (c replayCheckpoint) checksum(h hash.Hash) [sha256.Size]byte {
	c.Digest = [sha256.Size]byte{}
	meta, _ := json.Marshal(c)
	return sha256.Sum256(h.Sum(meta))
}

// 只由日志扫描循环使用。增量维护校验值，不为保存检查点重新读取文件。
type replayIndex struct {
	path     string
	hash     hash.Hash
	current  logPrefix
	previous logPrefix
	verified int64
	next     replayCheckpoint
}

func (s *Service) openReplay(f *os.File, size, off int64) *replayIndex {
	if off != 0 && s.replay[f.Name()] != nil {
		return s.replay[f.Name()]
	}
	if s.cfg.DataDir == "" || off != 0 {
		return &replayIndex{current: logPrefix{Offset: off}}
	}
	if s.replay == nil {
		s.replay = make(map[string]*replayIndex)
	}
	name := fmt.Sprintf("%x.json", sha256.Sum256([]byte(filepath.Base(f.Name()))))
	r := &replayIndex{path: filepath.Join(s.cfg.DataDir, "logmap", "replay-v1", name), hash: sha256.New()}
	s.replay[f.Name()] = r
	data, err := os.ReadFile(r.path)
	var c replayCheckpoint
	if err != nil || json.Unmarshal(data, &c) != nil || c.Window != int64(s.ringN) ||
		c.Skip.Offset <= 0 || c.Skip.Offset >= c.Through || c.Through > size || c.Skip.Latest >= s.startedAt.Unix() {
		return r
	}
	// 顺序读校验比逐行解析、查 GeoIP、加锁写 ring 便宜。轮转或原地改写即回退全扫。
	if _, err := io.Copy(r.hash, io.NewSectionReader(f, 0, c.Through)); err != nil || c.checksum(r.hash) != c.Digest {
		r.hash.Reset()
		return r
	}
	r.current, r.previous, r.verified = c.Skip, c.Skip, c.Through
	return r
}

// 只对已消费的字节调用；EOF 残行必须留到下次追加补全后再计入。
func (r *replayIndex) consume(frag []byte) {
	r.current.Offset += int64(len(frag))
	if r.hash != nil && r.current.Offset > r.verified {
		r.hash.Write(frag)
	}
}

func (r *replayIndex) record(at int64, window int) {
	r.current.Latest = max(r.current.Latest, at)
	r.current.Valid++
	if r.hash == nil || r.current.Valid%int64(window) != 0 {
		return
	}
	if r.previous.Offset > 0 && r.current.Offset > r.verified {
		r.next = replayCheckpoint{Skip: r.previous, Through: r.current.Offset, Window: int64(window)}
		r.next.Digest = r.next.checksum(r.hash)
	}
	r.previous = r.current
}

// 一次扫描至多落盘一次。缓存缺失（例如只读目录）不影响日志消费。
func (r *replayIndex) save() {
	if r == nil || r.next.Through == 0 {
		return
	}
	data, _ := json.Marshal(r.next)
	r.next = replayCheckpoint{}
	if os.MkdirAll(filepath.Dir(r.path), 0700) != nil {
		return
	}
	tmp := r.path + ".tmp"
	if os.WriteFile(tmp, data, 0600) == nil {
		_ = os.Rename(tmp, r.path)
	}
}
