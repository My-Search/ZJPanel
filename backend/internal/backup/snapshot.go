package backup

import (
	"database/sql"
	"fmt"
	"os"
	"path/filepath"
)

// snapshotDatabase 通过 SQLite 读取一个事务一致的视图，包含已提交但尚未
// checkpoint 的 WAL 数据。逐个复制运行库、WAL、SHM 无法保证取自同一时刻。
func (s *Service) snapshotDatabase(dir string) error {
	path := filepath.Join(s.cfg.DataDir, "zjpanel.db")
	st, err := os.Stat(path)
	if err != nil {
		return err
	}
	if st.Size() == 0 {
		return fmt.Errorf("面板数据库为空")
	}
	if free := diskFreeBytes(dir); free >= 0 && free-st.Size() < minFreeBytes {
		return fmt.Errorf("磁盘剩余空间不足以生成数据库快照（仅剩 %s）", humanBytes(free))
	}
	db, err := sql.Open("sqlite", path+"?_pragma=busy_timeout(5000)")
	if err != nil {
		return err
	}
	defer db.Close()
	if _, err := db.Exec("VACUUM INTO ?", filepath.Join(dir, "zjpanel.db")); err != nil {
		return err
	}
	return verifyStagedDatabase(dir)
}
