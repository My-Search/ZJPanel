// Package fsrange 计算并读取文本文件的「字节窗口」：按字节游标分页、按行游标定位、
// 读取末尾 N 行。面板（本机 / SFTP）与主机 Agent（fs_read）共用同一套语义，
// 保证三条通道给模型的字节位置、行位置和内容边界完全一致。
//
// 设计要点：
//   - 只读窗口，不整文件读；文件多大都能按需取一段（文本通道不再设文件大小门）。
//   - nextOffsetBytes 永远落在真实内容边界上，模型拿它续读不会重复也不会漏。
//   - 行游标/尾部需要从文件头/尾扫描，扫描量超过 LineScanLimit 就明确报错，
//     让调用方改用字节游标，而不是把磁盘读穿。
package fsrange

import (
	"bufio"
	"errors"
	"io"
)

const (
	// DefaultMaxBytes 缺省单次窗口字节数：约 6 万字符，足够填满一次工具结果预算。
	DefaultMaxBytes = 64 << 10
	// MaxMaxBytes 单次窗口字节上限：超过它模型也用不上（结果会被字符预算收缩）。
	MaxMaxBytes = 1 << 20
	// LineScanLimit 行游标/尾部扫描的字节上限。
	LineScanLimit = 32 << 20
	chunkSize     = 64 << 10
)

// ErrLineScanTooFar 行偏移超出扫描上限：调用方应改用 nextOffsetBytes 续读。
var ErrLineScanTooFar = errors.New("行偏移太深：定位需要从文件头扫描超过 32MB，请改用返回的 nextOffsetBytes 续读")

// Request 一次窗口读取请求；零值表示从文件头开始读。
type Request struct {
	StartByte  int64 // 起始字节；TailLines/LineOffset 优先
	MaxBytes   int   // 窗口最大字节数，<=0 用 DefaultMaxBytes，上限 MaxMaxBytes
	TailLines  int   // >0：读文件最后 N 行（优先于其它起点）
	LineOffset int   // >1：从第 N 行开始（1 基，从文件头扫描）
}

// NormalizeMaxBytes 归一窗口字节数：缺省 64KB，上限 1MB。
func NormalizeMaxBytes(n int) int {
	if n <= 0 {
		return DefaultMaxBytes
	}
	if n > MaxMaxBytes {
		return MaxMaxBytes
	}
	return n
}

// Resolve 计算实际起始字节。TailLines 优先，其次 LineOffset，最后 StartByte。
func Resolve(r io.ReaderAt, size int64, req Request) (int64, error) {
	if req.TailLines > 0 {
		start, err := tailStart(r, size, req.TailLines)
		if err != nil {
			return 0, err
		}
		// 尾部窗口必须贴着文件尾：请求的最后 N 行超过窗口字节数时，牺牲靠前的旧行，
		// 保证调用方拿到的是最新的那段（而不是中间一段）。
		if max := int64(NormalizeMaxBytes(req.MaxBytes)); size-start > max {
			start = alignAfterNewline(r, size-max, size)
		}
		return start, nil
	}
	if req.LineOffset > 1 {
		return lineStart(r, size, req.LineOffset)
	}
	start := req.StartByte
	if start < 0 {
		start = 0
	}
	if start > size {
		start = size
	}
	return start, nil
}

// Read 从 start 起读取至多 maxBytes 个字节；start 超出文件末尾返回空。
func Read(r io.ReaderAt, size, start int64, maxBytes int) ([]byte, error) {
	n := NormalizeMaxBytes(maxBytes)
	if start < 0 {
		start = 0
	}
	if start >= size || n <= 0 {
		return nil, nil
	}
	if int64(n) > size-start {
		n = int(size - start)
	}
	buf := make([]byte, n)
	off := 0
	for off < n {
		m, err := r.ReadAt(buf[off:], start+int64(off))
		off += m
		if err != nil {
			if err == io.EOF {
				break
			}
			return nil, err
		}
		if m == 0 {
			break
		}
	}
	return buf[:off], nil
}

// alignAfterNewline 把落在行中间的起始位置推到下一行开头（尾部窗口贴文件尾时用）。
// 找不到换行（整段没有行尾）时返回文件尾，宁可空也不给出残行。
func alignAfterNewline(r io.ReaderAt, start, size int64) int64 {
	if start <= 0 {
		return 0
	}
	if start >= size {
		return size
	}
	one := make([]byte, 1)
	if _, err := readAtFull(r, one, start-1); err != nil {
		return start
	}
	if one[0] == '\n' {
		return start
	}
	buf := make([]byte, chunkSize)
	pos := start
	for pos < size {
		n := int64(len(buf))
		if size-pos < n {
			n = size - pos
		}
		got, err := readAtFull(r, buf[:n], pos)
		for i := 0; i < got; i++ {
			if buf[i] == '\n' {
				return pos + int64(i) + 1
			}
		}
		pos += int64(got)
		if err != nil || got == 0 {
			break
		}
	}
	return size
}

// tailStart 从文件尾往前数 lines 个换行，返回最后 lines 行的起始字节。
// 文件末尾的换行本身不算一行（"a\n" 只有一行）。
func tailStart(r io.ReaderAt, size int64, lines int) (int64, error) {
	if size <= 0 || lines <= 0 {
		return 0, nil
	}
	end := size
	one := make([]byte, 1)
	if _, err := readAtFull(r, one, size-1); err == nil && one[0] == '\n' {
		end--
	}
	need := lines
	buf := make([]byte, chunkSize)
	var scanned int64
	pos := end
	for pos > 0 {
		n := int64(len(buf))
		if pos < n {
			n = pos
		}
		pos -= n
		if _, err := readAtFull(r, buf[:n], pos); err != nil {
			return 0, err
		}
		for i := n - 1; i >= 0; i-- {
			if buf[i] != '\n' {
				continue
			}
			need--
			if need == 0 {
				start := pos + i + 1
				if start > end {
					start = end
				}
				return start, nil
			}
		}
		scanned += n
		if scanned > LineScanLimit {
			// 尾部 N 行跨了 32MB 以上：多半是 requesting 太多行，直接从头给起更实在。
			return 0, ErrLineScanTooFar
		}
	}
	return 0, nil
}

// lineStart 从文件头扫描，返回第 line 行（1 基）的起始字节。
// 行数不足时返回文件尾（size），由调用方决定如何呈现。
func lineStart(r io.ReaderAt, size int64, line int) (int64, error) {
	if line <= 1 {
		return 0, nil
	}
	br := bufio.NewReaderSize(io.NewSectionReader(r, 0, size), chunkSize)
	var offset int64
	remaining := line - 1
	for {
		b, err := br.ReadByte()
		if err != nil {
			if err == io.EOF {
				return size, nil
			}
			return 0, err
		}
		offset++
		if b == '\n' {
			remaining--
			if remaining == 0 {
				return offset, nil
			}
		}
		if offset > LineScanLimit {
			return 0, ErrLineScanTooFar
		}
	}
}

// readAtFull 让 ReaderAt 的短读/EOF 变得可预期：整整读完返回 nil，
// 文件尾（币未填满）才返回 io.EOF。
func readAtFull(r io.ReaderAt, p []byte, off int64) (int, error) {
	got := 0
	for got < len(p) {
		n, err := r.ReadAt(p[got:], off+int64(got))
		got += n
		if got >= len(p) {
			return got, nil
		}
		if err != nil {
			return got, err
		}
		if n == 0 {
			return got, io.EOF
		}
	}
	return got, nil
}
