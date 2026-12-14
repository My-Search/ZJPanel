package httpapi

import (
	"errors"
	"io"
	"mime"
	"net/http"
	"os"
	"path"

	"github.com/gin-gonic/gin"
	sftplib "github.com/pkg/sftp"

	"zjpanel/backend/internal/sftp"
)

// ===================== SSH 主机文件管理（SFTP） =====================

func (s *Server) registerSftpRoutes() {
	g := s.r.Group("/api/sftp", s.auth.Require())
	g.GET("/hosts/:hostId/list", func(c *gin.Context) {
		p := cleanSftpPath(c.Query("path"))
		s.withSftp(c, func(cli *sftplib.Client) (map[string]any, error) {
			entries, err := sftp.List(cli, p)
			if err != nil {
				return nil, err
			}
			return map[string]any{"entries": entries}, nil
		})
	})
	// 单路径元信息：前端定位消息里的路径时用它判定是目录还是文件
	// （列父目录猜类型会把符号链接目录误判成文件）。
	g.GET("/hosts/:hostId/stat", func(c *gin.Context) {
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
		s.withSftp(c, func(cli *sftplib.Client) (map[string]any, error) {
			return nil, sftp.Decompress(cli, req.Path, req.DestDir)
		})
	})
	// 上传：multipart file 字段 + path 查询参数（目标文件完整路径，覆盖写）
	g.POST("/hosts/:hostId/upload", func(c *gin.Context) {
		p := cleanSftpPath(c.Query("path"))
		fh, err := c.FormFile("file")
		if err != nil || p == "" {
			fail(c, http.StatusBadRequest, "sftp.upload_required", nil)
			return
		}
		s.withSftp(c, func(cli *sftplib.Client) (map[string]any, error) {
			src, err := fh.Open()
			if err != nil {
				return nil, err
			}
			defer src.Close()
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
	})
	// 下载：流式输出（支持 Range）；连接级失败重拨一次
	g.GET("/hosts/:hostId/download", func(c *gin.Context) {
		p := cleanSftpPath(c.Query("path"))
		if p == "/" {
			fail(c, http.StatusBadRequest, "sftp.download_path_required", nil)
			return
		}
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
			name := path.Base(p)
			c.Header("Content-Disposition", mime.FormatMediaType("attachment", map[string]string{"filename": name}))
			http.ServeContent(c.Writer, c.Request, name, st.ModTime(), f)
			return
		}
	})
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
// SFTP 的 StatusError 是服务端应答（no such file、permission denied 等应用错误），
// 连接本来好好的；此时 Drop 会关闭其它并发请求正在用的共享连接，
// 把一次 404 放大成一串失败。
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
