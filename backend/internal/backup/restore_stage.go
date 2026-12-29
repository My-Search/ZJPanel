package backup

import (
	"database/sql"
	"encoding/json"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"time"

	// 快照和恢复校验使用与 OpenDB 同源的 database/sql 驱动。
	_ "github.com/glebarez/go-sqlite"
)

// 数据库恢复采用两阶段提交，避免在面板运行中就地覆盖正在使用的库：
//
//	阶段 1（恢复请求时）：把包内 db/* 解到 DataDir/.restore-incoming-*/，校验完整性，
//	                       再写 restore-pending.json。此时线上库一个字节都没动。
//	阶段 2（下次启动、任何写者之前）：校验通过后把旧库改名为 .pre-restore（可回退），
//	                       删除旧 -wal/-shm，把新库 rename 进来。
//
// 这样即使恢复包损坏/校验失败，也不会破坏当前正在运行的数据库；
// 代价是数据库改动需要重启面板后生效（文档原本就要求重启）。
const (
	restoreStagingDir  = ".restore-incoming"
	restorePendingFile = "restore-pending.json"
)

// pendingRestore 落盘的「待生效恢复」标记。
type pendingRestore struct {
	Dir string    `json:"dir"`
	At  time.Time `json:"at"`
}

// 兼容旧版固定目录与新版每次恢复独立的暂存目录。
func validStagingDir(dataDir, dir string) bool {
	root, err := filepath.Abs(dataDir)
	if err != nil || dir == "" {
		return false
	}
	abs, err := filepath.Abs(dir)
	if err != nil || filepath.Dir(abs) != root {
		return false
	}
	base := filepath.Base(abs)
	if base != restoreStagingDir {
		suffix, ok := strings.CutPrefix(base, restoreStagingDir+"-")
		if !ok || suffix == "" || strings.Trim(suffix, "0123456789") != "" {
			return false
		}
	}
	info, err := os.Lstat(dir)
	return err == nil && info.IsDir() && info.Mode()&os.ModeSymlink == 0
}

// allowedDBFileName 限定备份包只能还原这三件套。
// 旧实现用 filepath.Base 拼到 DataDir，archive 里写 db/secret.key 就能覆盖主密钥。
func allowedDBFileName(name string) bool {
	switch name {
	case "zjpanel.db", "zjpanel.db-wal", "zjpanel.db-shm", "zjpanel.db-journal":
		return true
	}
	return false
}

// verifyStagedDatabase 校验副本可独立打开且结构完好，并把 WAL 折回主文件，
// 得到一个自包含的单文件快照（这样启动时只需 rename 一个文件）。
func verifyStagedDatabase(dir string) error {
	dbPath := filepath.Join(dir, "zjpanel.db")
	st, err := os.Stat(dbPath)
	if err != nil {
		return fmt.Errorf("备份包内未找到数据库文件: %w", err)
	}
	if st.Size() == 0 {
		return fmt.Errorf("备份包内数据库文件为空")
	}
	// 直接用裸路径打开（不拼 DSN 参数）：Windows 盘符路径不会与 URI 解析纠缠，
	// 参数留给打开后的 PRAGMA。
	db, err := sql.Open("sqlite", dbPath)
	if err != nil {
		return fmt.Errorf("打开备份数据库失败: %w", err)
	}
	defer db.Close()
	db.SetMaxOpenConns(1)
	var res string
	if err := db.QueryRow("PRAGMA integrity_check").Scan(&res); err != nil {
		return fmt.Errorf("数据库完整性校验失败: %w", err)
	}
	if res != "ok" {
		return fmt.Errorf("备份数据库已损坏（integrity_check=%s），已放弃恢复，原数据库未改动", res)
	}
	// 强制折回 WAL 并切成单文件模式：不完成这一步就不允许替换 ——
	// 否则替换后遗留/缺失的 WAL 会造成数据丢失或库损坏。这一步在暂存副本上做，
	// 失败只影响本次恢复（线上库未动）。
	if _, err := db.Exec("PRAGMA wal_checkpoint(TRUNCATE)"); err != nil {
		return fmt.Errorf("备份数据库 WAL 折回失败: %w", err)
	}
	var jm string
	if err := db.QueryRow("PRAGMA journal_mode=DELETE").Scan(&jm); err != nil {
		return fmt.Errorf("备份数据库无法转换为单文件模式: %w", err)
	}
	if !strings.EqualFold(jm, "delete") {
		return fmt.Errorf("备份数据库仍处于 %s 日志模式，无法安全替换（请重新生成备份）", jm)
	}
	return nil
}

// 每次恢复在独立目录校验。只有标记原子替换成功后，旧的待生效副本才可清理。
func (s *Service) markRestorePending(dir string) error {
	if err := verifyStagedDatabase(dir); err != nil {
		return err
	}
	// 单文件模式已确认：残留的附属文件不再有意义，清掉避免被误用。
	for _, suffix := range []string{"-wal", "-shm", "-journal"} {
		_ = os.Remove(filepath.Join(dir, "zjpanel.db"+suffix))
	}
	b, _ := json.Marshal(pendingRestore{Dir: dir, At: time.Now()})
	marker := filepath.Join(s.cfg.DataDir, restorePendingFile)
	var previous pendingRestore
	if data, err := os.ReadFile(marker); err == nil {
		_ = json.Unmarshal(data, &previous)
	}
	tmp := marker + ".tmp"
	if err := os.WriteFile(tmp, b, 0o600); err != nil {
		return fmt.Errorf("写入恢复标记失败: %w", err)
	}
	if err := os.Rename(tmp, marker); err != nil {
		_ = os.Remove(tmp)
		return fmt.Errorf("写入恢复标记失败: %w", err)
	}
	previous.Dir = filepath.Clean(previous.Dir)
	if previous.Dir != filepath.Clean(dir) && validStagingDir(s.cfg.DataDir, previous.Dir) {
		_ = os.RemoveAll(previous.Dir)
	}
	return nil
}

// ApplyPendingRestore 在 OpenDB 之前调用：把上次恢复留下的数据库副本原子换入。
// 任何失败都不会阻断启动 —— 保留原库、记录错误、清掉坏标记，避免反复踩同一个坑。
func ApplyPendingRestore(dataDir string) error {
	marker := filepath.Join(dataDir, restorePendingFile)
	b, err := os.ReadFile(marker)
	if err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		return fmt.Errorf("读取恢复标记失败（继续使用原数据库）: %w", err)
	}
	var p pendingRestore
	if err := json.Unmarshal(b, &p); err != nil {
		_ = os.Remove(marker)
		return fmt.Errorf("恢复标记损坏，已忽略（继续使用原数据库）: %w", err)
	}
	p.Dir = filepath.Clean(p.Dir)
	if !validStagingDir(dataDir, p.Dir) {
		_ = os.Remove(marker)
		return fmt.Errorf("恢复暂存目录无效，已忽略（继续使用原数据库）")
	}
	src := filepath.Join(p.Dir, "zjpanel.db")
	if st, err := os.Lstat(src); err != nil || !st.Mode().IsRegular() || st.Size() == 0 {
		_ = os.Remove(marker)
		return fmt.Errorf("待恢复的数据库副本缺失或无效，已忽略（继续使用原数据库）")
	}
	dst := filepath.Join(dataDir, "zjpanel.db")
	bak := dst + ".pre-restore"
	// 旧的回退副本没有保留价值（每次恢复都会重写），先清掉避免 rename 失败。
	_ = os.Remove(bak)
	hadOld := false
	if _, err := os.Stat(dst); err == nil {
		if err := os.Rename(dst, bak); err != nil {
			return fmt.Errorf("备份当前数据库失败，已放弃本次恢复: %w", err)
		}
		hadOld = true
	}
	if err := os.Rename(src, dst); err != nil {
		if hadOld {
			_ = os.Rename(bak, dst)
		}
		return fmt.Errorf("替换数据库失败，已回退原库: %w", err)
	}
	// 新库已在暂存阶段被强制转为单文件模式。替换成功后旧库残留的 -wal/-shm/-journal
	// 必须立刻清掉，否则会被重放到新库上。删除放在 rename 之后：万一替换失败，
	// 旧库及其 WAL 仍完整可回退（renames 不可撤销，删除应该晚一步）。
	for _, suf := range []string{"-wal", "-shm", "-journal"} {
		if rerr := os.Remove(dst + suf); rerr != nil && !os.IsNotExist(rerr) {
			slog.Error("清理旧库 WAL/SHM 失败，新库可能被旧日志污染", "file", dst+suf, "err", rerr)
		}
	}
	if err := os.Remove(marker); err != nil {
		slog.Warn("删除恢复标记失败（下次启动会重复应用同一副本）", "err", err)
	}
	_ = os.RemoveAll(p.Dir)
	slog.Info("已应用待生效的数据库恢复", "restoredAt", p.At, "backup", bak)
	return nil
}
