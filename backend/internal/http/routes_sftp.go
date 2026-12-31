package httpapi

import (
	"errors"
	"io"
	"mime"
	"net/http"
	"os"
	"path"
	"strconv"
	"strings"

	"github.com/gin-gonic/gin"
	sftplib "github.com/pkg/sftp"

	"zjpanel/backend/internal/sftp"
)

// ===================== 主机文件管理（Agent 优先，SFTP 回退） =====================
//
// 接口路径/参数/返回字段对前端保持不变：
//   - 主机 Agent 在线且具备 fsmanage 能力时，文件操作全部走 Agent 通道，不依赖主机 SSH 密码/私钥，
//     因此主机改密码、换密钥后文件管理依然可用，Windows 等无 SFTP 的主机也能管理文件。
//   - Agent 不在线（或旧版本 Agent 尚无 fsmanage 能力）时回退原有 SSH SFTP 实现。
//   - 只读操作（list/stat/read/download）在 Agent 中途掉线且 SSH 凭据可用时自动回退 SFTP 一次；
//     写操作不做自动跨通道重试，避免非幂等操作重复执行造成副作用。

func (s *Server) registerSftpRoutes() {
	// Agent 文件流数据面：一次性 ticket（X-Fs-Stream-Ticket）鉴权，无需登录 session（与 transfer 数据面同模式）。
	if s.Agent != nil {
		s.r.POST("/api/agent/fs-bridge/stream", func(c *gin.Context) { s.Agent.FsBridgeStream(c.Writer, c.Request) })
		s.r.GET("/api/agent/fs-bridge/stream", func(c *gin.Context) { s.Agent.FsBridgeStream(c.Writer, c.Request) })
		s.r.POST("/api/agent/fs-bridge/result", func(c *gin.Context) { s.Agent.FsBridgeResult(c.Writer, c.Request) })
	}

	g := s.r.Group("/api/sftp", s.auth.Require())
	g.GET("/hosts/:hostId/list", func(c *gin.Context) {
		if s.useAgentFS(c) {
			// roots=1 显式取起点（盘符）列表；空 path 由 Agent 展开默认起点并回填真实 path。
			if c.Query("roots") == "1" {
				out, err := s.Agent.FsManage(hostIDParam(c), "listRoots", map[string]any{})
				if err == nil {
					if out["entries"] == nil {
						out["entries"] = []any{}
					}
					c.JSON(http.StatusOK, gin.H{
						"ok": true, "entries": out["entries"], "path": "", "parent": "",
						"roots": out["roots"], "sep": out["sep"],
					})
					return
				}
				if !s.agentLostWithSftpFallback(c, err) {
					failErr(c, http.StatusBadRequest, "sftp.operation_failed", err)
					return
				}
			}
			res, err := s.Agent.FsManageList(hostIDParam(c), strings.TrimSpace(c.Query("path")))
			if err == nil {
				c.JSON(http.StatusOK, gin.H{
					"ok": true, "entries": res.Entries, "path": res.Path, "parent": res.Parent,
					"roots": res.Roots, "sep": res.Sep, "truncated": res.Truncated,
				})
				return
			}
			if !s.agentLostWithSftpFallback(c, err) {
				failErr(c, http.StatusBadRequest, "sftp.operation_failed", err)
				return
			}
		}
		p := cleanSftpPath(c.Query("path"))
		s.withSftp(c, func(cli *sftplib.Client) (map[string]any, error) {
			entries, err := sftp.List(cli, p)
			if err != nil {
				return nil, err
			}
			return map[string]any{"entries": entries, "path": p, "sep": "/"}, nil
		})
	})
	// 单路径元信息：前端定位消息里的路径时用它判定是目录还是文件
	g.GET("/hosts/:hostId/stat", func(c *gin.Context) {
		if s.useAgentFS(c) {
			out, err := s.Agent.FsManage(hostIDParam(c), "stat", map[string]any{"path": s.cleanHostPath(c, c.Query("path"))})
			if err == nil {
				c.JSON(http.StatusOK, gin.H{"ok": true, "stat": out["stat"]})
				return
			}
			if !s.agentLostWithSftpFallback(c, err) {
				failErr(c, http.StatusBadRequest, "sftp.operation_failed", err)
				return
			}
		}
		p := cleanSftpPath(c.Query("path"))
		s.withSftp(c, func(cli *sftplib.Client) (map[string]any, error) {
			st, err := sftp.Stat(cli, p)
			if err != nil {
				return nil, err
			}
			return map[string]any{"stat": st}, nil
		})
	})
	g.GET("/hosts/:hostId/read", func(c *gin.Context) {
		if s.useAgentFS(c) {
			out, err := s.Agent.FsManage(hostIDParam(c), "read", map[string]any{"path": s.cleanHostPath(c, c.Query("path"))})
			if err == nil {
				c.JSON(http.StatusOK, gin.H{"ok": true, "read": out["read"]})
				return
			}
			if !s.agentLostWithSftpFallback(c, err) {
				failErr(c, http.StatusBadRequest, "sftp.operation_failed", err)
				return
			}
		}
		p := cleanSftpPath(c.Query("path"))
		s.withSftp(c, func(cli *sftplib.Client) (map[string]any, error) {
			res, err := sftp.Read(cli, p)
			if err != nil {
				return nil, err
			}
			return map[string]any{"read": res}, nil
		})
	})
	g.POST("/hosts/:hostId/write", func(c *gin.Context) {
		var req struct {
			Path    string `json:"path"`
			Content string `json:"content"`
		}
		if err := c.ShouldBindJSON(&req); err != nil || req.Path == "" {
			fail(c, http.StatusBadRequest, "sftp.path_required", nil)
			return
		}
		if s.useAgentFS(c) {
			_, err := s.Agent.FsManage(hostIDParam(c), "write", map[string]any{"path": s.cleanHostPath(c, req.Path), "content": req.Content})
			s.finishAgentWrite(c, err)
			return
		}
		s.withSftp(c, func(cli *sftplib.Client) (map[string]any, error) {
			return nil, sftp.Write(cli, req.Path, req.Content)
		})
	})
	g.POST("/hosts/:hostId/mkdir", func(c *gin.Context) {
		var req struct {
			Path string `json:"path"`
		}
		if err := c.ShouldBindJSON(&req); err != nil || req.Path == "" {
			fail(c, http.StatusBadRequest, "sftp.path_required", nil)
			return
		}
		if s.useAgentFS(c) {
			_, err := s.Agent.FsManage(hostIDParam(c), "mkdir", map[string]any{"path": s.cleanHostPath(c, req.Path)})
			s.finishAgentWrite(c, err)
			return
		}
		s.withSftp(c, func(cli *sftplib.Client) (map[string]any, error) {
			return nil, sftp.Mkdir(cli, req.Path)
		})
	})
	g.POST("/hosts/:hostId/touch", func(c *gin.Context) {
		var req struct {
			Path string `json:"path"`
		}
		if err := c.ShouldBindJSON(&req); err != nil || req.Path == "" {
			fail(c, http.StatusBadRequest, "sftp.path_required", nil)
			return
		}
		if s.useAgentFS(c) {
			_, err := s.Agent.FsManage(hostIDParam(c), "touch", map[string]any{"path": s.cleanHostPath(c, req.Path)})
			s.finishAgentWrite(c, err)
			return
		}
		s.withSftp(c, func(cli *sftplib.Client) (map[string]any, error) {
			return nil, sftp.Touch(cli, req.Path)
		})
	})
	g.POST("/hosts/:hostId/rename", func(c *gin.Context) {
		var req struct {
			From string `json:"from"`
			To   string `json:"to"`
		}
		if err := c.ShouldBindJSON(&req); err != nil || req.From == "" || req.To == "" {
			fail(c, http.StatusBadRequest, "sftp.rename_required", nil)
			return
		}
		if s.useAgentFS(c) {
			_, err := s.Agent.FsManage(hostIDParam(c), "rename", map[string]any{
				"from": s.cleanHostPath(c, req.From), "to": s.cleanHostPath(c, req.To),
			})
			s.finishAgentWrite(c, err)
			return
		}
		s.withSftp(c, func(cli *sftplib.Client) (map[string]any, error) {
			return nil, sftp.Rename(cli, req.From, req.To)
		})
	})
	g.POST("/hosts/:hostId/chmod", func(c *gin.Context) {
		var req struct {
			Path string `json:"path"`
			Mode string `json:"mode"`
		}
		if err := c.ShouldBindJSON(&req); err != nil || req.Path == "" || req.Mode == "" {
			fail(c, http.StatusBadRequest, "sftp.chmod_required", nil)
			return
		}
		if s.useAgentFS(c) {
			_, err := s.Agent.FsManage(hostIDParam(c), "chmod", map[string]any{
				"path": s.cleanHostPath(c, req.Path), "mode": req.Mode,
			})
			s.finishAgentWrite(c, err)
			return
		}
		s.withSftp(c, func(cli *sftplib.Client) (map[string]any, error) {
			return nil, sftp.Chmod(cli, req.Path, req.Mode)
		})
	})
	g.POST("/hosts/:hostId/delete", func(c *gin.Context) {
		var req struct {
			Paths []string `json:"paths"`
		}
		if err := c.ShouldBindJSON(&req); err != nil || len(req.Paths) == 0 {
			fail(c, http.StatusBadRequest, "sftp.paths_required", nil)
			return
		}
		if s.useAgentFS(c) {
			_, err := s.Agent.FsManage(hostIDParam(c), "delete", map[string]any{"paths": req.Paths})
			s.finishAgentWrite(c, err)
			return
		}
		s.withSftp(c, func(cli *sftplib.Client) (map[string]any, error) {
			for _, p := range req.Paths {
				if err := sftp.DeleteAll(cli, p); err != nil {
					return nil, err
				}
			}
			return nil, nil
		})
	})
	g.POST("/hosts/:hostId/compress", func(c *gin.Context) {
		var req struct {
			Paths  []string `json:"paths"`
			Format string   `json:"format"` // zip | targz
			Dest   string   `json:"dest"`
		}
		if err := c.ShouldBindJSON(&req); err != nil || len(req.Paths) == 0 || req.Dest == "" {
			fail(c, http.StatusBadRequest, "sftp.compress_required", nil)
			return
		}
		if s.useAgentFS(c) {
			_, err := s.Agent.FsManage(hostIDParam(c), "compress", map[string]any{
				"paths": req.Paths, "format": req.Format, "dest": s.cleanHostPath(c, req.Dest),
			})
			s.finishAgentWrite(c, err)
			return
		}
		s.withSftp(c, func(cli *sftplib.Client) (map[string]any, error) {
			return nil, sftp.Compress(cli, req.Paths, req.Format, req.Dest)
		})
	})
	g.POST("/hosts/:hostId/decompress", func(c *gin.Context) {
		var req struct {
			Path    string `json:"path"`
			DestDir string `json:"destDir"`
		}
		if err := c.ShouldBindJSON(&req); err != nil || req.Path == "" || req.DestDir == "" {
			fail(c, http.StatusBadRequest, "sftp.decompress_required", nil)
			return
		}
		if s.useAgentFS(c) {
			_, err := s.Agent.FsManage(hostIDParam(c), "decompress", map[string]any{
				"path": s.cleanHostPath(c, req.Path), "destDir": s.cleanHostPath(c, req.DestDir),
			})
			s.finishAgentWrite(c, err)
			return
		}
		s.withSftp(c, func(cli *sftplib.Client) (map[string]any, error) {
			return nil, sftp.Decompress(cli, req.Path, req.DestDir)
		})
	})
	// 上传：multipart file 字段 + path 查询参数（目标文件完整路径，覆盖写）
	g.POST("/hosts/:hostId/upload", func(c *gin.Context) {
		fh, err := c.FormFile("file")
		if err != nil || strings.TrimSpace(c.Query("path")) == "" {
			fail(c, http.StatusBadRequest, "sftp.upload_required", nil)
			return
		}
		if s.useAgentFS(c) {
			src, err := fh.Open()
			if err != nil {
				failErr(c, http.StatusBadRequest, "sftp.operation_failed", err)
				return
			}
			defer src.Close()
			n, err := s.Agent.BridgeUpload(c.Request.Context(), hostIDParam(c), s.cleanHostPath(c, c.Query("path")), src, fh.Size)
			if err != nil {
				if !s.agentLostWithSftpFallback(c, err) {
					failErr(c, http.StatusBadRequest, "sftp.operation_failed", err)
					return
				}
			} else {
				c.JSON(http.StatusOK, gin.H{"ok": true, "size": n})
				return
			}
			// Agent 掉线回退 SFTP 时重新打开上传文件句柄（上面 src 可能已部分消费）
			src.Close()
			src2, err := fh.Open()
			if err != nil {
				failErr(c, http.StatusBadRequest, "sftp.operation_failed", err)
				return
			}
			defer src2.Close()
			s.uploadViaSftp(c, s.cleanHostPath(c, c.Query("path")), src2)
			return
		}
		p := cleanSftpPath(c.Query("path"))
		src, err := fh.Open()
		if err != nil {
			failErr(c, http.StatusBadRequest, "sftp.operation_failed", err)
			return
		}
		defer src.Close()
		s.uploadViaSftp(c, p, src)
	})
	// 下载：流式输出（SFTP 支持 Range；Agent 走流式桥整文件输出）
	g.GET("/hosts/:hostId/download", func(c *gin.Context) {
		if strings.TrimSpace(c.Query("path")) == "" || strings.TrimSpace(c.Query("path")) == "/" {
			fail(c, http.StatusBadRequest, "sftp.download_path_required", nil)
			return
		}
		if s.useAgentFS(c) {
			d, err := s.Agent.OpenFsDownload(c.Request.Context(), hostIDParam(c), s.cleanHostPath(c, c.Query("path")))
			if err == nil {
				defer d.Close()
				name := baseNameCrossPlatform(c.Query("path"))
				c.Header("Content-Disposition", mime.FormatMediaType("attachment", map[string]string{"filename": name}))
				c.Header("Content-Type", "application/octet-stream")
				c.Header("Content-Length", strconv.FormatInt(d.Size, 10))
				_, _ = io.Copy(c.Writer, d)
				return
			}
			if !s.agentLostWithSftpFallback(c, err) {
				failErr(c, http.StatusBadRequest, "sftp.download_failed", err)
				return
			}
		}
		s.downloadViaSftp(c, cleanSftpPath(c.Query("path")))
	})
}

func baseNameCrossPlatform(p string) string {
	if i := strings.LastIndexAny(p, `/\`); i >= 0 {
		p = p[i+1:]
	}
	if strings.TrimSpace(p) == "" {
		return "file"
	}
	return p
}

func (s *Server) uploadViaSftp(c *gin.Context, p string, src io.Reader) {
	s.withSftp(c, func(cli *sftplib.Client) (map[string]any, error) {
		if dir := path.Dir(p); dir != "" && dir != "." {
			_ = cli.MkdirAll(dir)
		}
		dst, err := cli.Create(p)
		if err != nil {
			return nil, err
		}
		defer dst.Close()
		n, err := io.Copy(dst, src)
		if err != nil {
			return nil, err
		}
		return map[string]any{"size": n}, nil
	})
}

func (s *Server) downloadViaSftp(c *gin.Context, p string) {
	hostID := hostIDParam(c)
	for attempt := 0; attempt < 2; attempt++ {
		cli, err := s.Sftp.Client(hostID)
		if err != nil {
			failErr(c, http.StatusBadRequest, "sftp.operation_failed", err)
			return
		}
		f, err := cli.Open(p)
		if err != nil {
			if attempt == 0 {
				s.Sftp.Drop(hostID) // 缓存连接可能已失效，重拨一次
				continue
			}
			failErr(c, http.StatusBadRequest, "sftp.download_failed", err)
			return
		}
		st, err := f.Stat()
		if err != nil || st.IsDir() {
			_ = f.Close()
			fail(c, http.StatusBadRequest, "sftp.not_regular_file", nil)
			return
		}
		defer f.Close()
		name := path.Base(p)
		c.Header("Content-Disposition", mime.FormatMediaType("attachment", map[string]string{"filename": name}))
		http.ServeContent(c.Writer, c.Request, name, st.ModTime(), f)
		return
	}
}

func (s *Server) finishAgentWrite(c *gin.Context, err error) {
	if err != nil {
		failErr(c, http.StatusBadRequest, "sftp.operation_failed", err)
		return
	}
	c.JSON(http.StatusOK, gin.H{"ok": true})
}

// useAgentFS 判断当前请求是否应走 Agent 文件管理通道。
func (s *Server) useAgentFS(c *gin.Context) bool {
	if s.Agent == nil {
		return false
	}
	id := hostIDParam(c)
	return s.Agent.Online(id) && s.Agent.Supports(id, "fsmanage")
}

// agentLostWithSftpFallback 只读/可重开句柄的场景下，Agent 中途掉线时若主机仍有 SSH 凭据允许回退 SFTP。
func (s *Server) agentLostWithSftpFallback(c *gin.Context, err error) bool {
	if err == nil || s.Agent == nil || s.Agent.Online(hostIDParam(c)) {
		return false
	}
	var h struct {
		AuthType string `gorm:"column:auth_type"`
	}
	if err := s.db.Table("ssh_hosts").Select("auth_type").Where("id = ?", hostIDParam(c)).Scan(&h).Error; err != nil {
		return false
	}
	return h.AuthType == "password" || h.AuthType == "key"
}

// cleanHostPath 目标机路径清洗：Windows 盘符/反斜杠路径不做 Unix path.Clean（避免 C:\ 被洗成 \），
// 由 Agent 端按本机 filepath 语义规整；普通 Unix 路径沿用 cleanSftpPath。
func (s *Server) cleanHostPath(c *gin.Context, p string) string {
	p = strings.TrimSpace(p)
	if len(p) >= 2 && p[1] == ':' || strings.Contains(p, `\`) {
		return p
	}
	return cleanSftpPath(p)
}

// withSftp 取主机 SFTP 客户端执行操作；连接级失败时 Drop 缓存重拨重试一次
// （连接可能因网络抖动/远端重启失效），应用级错误（路径不存在/无权限等）
// 重试结果不变，直接返回——那样才不会把共享连接踢掉，误伤并发请求。
func (s *Server) withSftp(c *gin.Context, fn func(*sftplib.Client) (map[string]any, error)) {
	hostID := hostIDParam(c)
	if hostID == 0 {
		fail(c, http.StatusBadRequest, "hosts.invalid_id", nil)
		return
	}
	res, err := s.sftpDo(hostID, fn)
	if err != nil {
		failErr(c, http.StatusBadRequest, "sftp.operation_failed", err)
		return
	}
	out := gin.H{"ok": true}
	for k, v := range res {
		out[k] = v
	}
	c.JSON(http.StatusOK, out)
}

func (s *Server) sftpDo(hostID uint, fn func(*sftplib.Client) (map[string]any, error)) (map[string]any, error) {
	cli, err := s.Sftp.Client(hostID)
	if err != nil {
		return nil, err
	}
	res, err := fn(cli)
	if err == nil {
		return res, nil
	}
	if !isConnErr(err) {
		return nil, err
	}
	s.Sftp.Drop(hostID)
	cli2, err2 := s.Sftp.Client(hostID)
	if err2 != nil {
		return nil, err // 重拨失败时报原错误：至少保留第一次的真实原因
	}
	return fn(cli2)
}

// isConnErr 判断错误是否值得「丢弃连接再重试」。
func isConnErr(err error) bool {
	var se *sftplib.StatusError
	if errors.As(err, &se) {
		return false
	}
	if errors.Is(err, os.ErrNotExist) || errors.Is(err, os.ErrPermission) {
		return false
	}
	return true
}

func hostIDParam(c *gin.Context) uint {
	var id uint
	for _, ch := range c.Param("hostId") {
		if ch < '0' || ch > '9' {
			return 0
		}
		id = id*10 + uint(ch-'0')
	}
	return id
}

// cleanSftpPath 规整路径：空值回退根目录。
func cleanSftpPath(p string) string {
	if p == "" {
		return "/"
	}
	return path.Clean("/" + p)
}
