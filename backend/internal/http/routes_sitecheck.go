package httpapi

import (
	"errors"
	"net/http"
	"strconv"
	"time"

	"github.com/gin-gonic/gin"
	"gorm.io/gorm"

	"zjpanel/backend/internal/model"
	"zjpanel/backend/internal/sitecheck"
)

// registerSiteCheckRoutes 站点探测配置/立即检测/历史/全局设置。
// 与站点 CRUD 同前缀，单独装配避免 routes.go 继续膨胀。
func (s *Server) registerSiteCheckRoutes() {
	g := s.r.Group("/api/sites", s.auth.Require())

	g.GET("/check-settings", func(c *gin.Context) {
		c.JSON(http.StatusOK, s.Check.Settings())
	})
	g.PUT("/check-settings", func(c *gin.Context) {
		var st sitecheck.Settings
		if err := c.ShouldBindJSON(&st); err != nil {
			failErr(c, http.StatusBadRequest, "errors.bind_invalid", err)
			return
		}
		if st.Concurrency < 1 || st.Concurrency > 20 {
			fail(c, http.StatusBadRequest, "errors.invalid_request", nil)
			return
		}
		if st.IntervalSec < 30 || st.IntervalSec > 3600 {
			fail(c, http.StatusBadRequest, "errors.invalid_request", nil)
			return
		}
		if err := s.Check.SaveSettings(st); err != nil {
			failErr(c, http.StatusInternalServerError, "settings.save_failed", err)
			return
		}
		s.audit(c, "site.check.settings", strconv.Itoa(st.Concurrency)+"/"+strconv.Itoa(st.IntervalSec))
		c.JSON(http.StatusOK, s.Check.Settings())
	})

	g.GET("/:id/check", func(c *gin.Context) {
		site, ok := s.siteForCheck(c)
		if !ok {
			return
		}
		c.JSON(http.StatusOK, s.Check.ConfigFor(site))
	})
	g.PUT("/:id/check", func(c *gin.Context) {
		site, ok := s.siteForCheck(c)
		if !ok {
			return
		}
		var cfg model.SiteCheckConfig
		if err := c.ShouldBindJSON(&cfg); err != nil {
			failErr(c, http.StatusBadRequest, "errors.bind_invalid", err)
			return
		}
		if err := s.Check.SaveConfig(site.ID, cfg); err != nil {
			failErr(c, http.StatusBadRequest, "sites.update_failed", err)
			return
		}
		s.audit(c, "site.check.config", site.Domain)
		c.JSON(http.StatusOK, s.Check.ConfigFor(site))
	})
	g.POST("/:id/check/test", func(c *gin.Context) {
		site, ok := s.siteForCheck(c)
		if !ok {
			return
		}
		var cfg model.SiteCheckConfig
		if err := c.ShouldBindJSON(&cfg); err != nil {
			failErr(c, http.StatusBadRequest, "errors.bind_invalid", err)
			return
		}
		c.JSON(http.StatusOK, s.Check.Test(site, cfg))
	})
	g.POST("/:id/check/now", func(c *gin.Context) {
		site, ok := s.siteForCheck(c)
		if !ok {
			return
		}
		info, err := s.Check.ProbeNow(site)
		if err != nil {
			failErr(c, http.StatusInternalServerError, "sites.list_failed", err)
			return
		}
		s.audit(c, "site.check.now", site.Domain)
		c.JSON(http.StatusOK, info)
	})
	g.GET("/:id/checks", func(c *gin.Context) {
		site, ok := s.siteForCheck(c)
		if !ok {
			return
		}
		hours := 24
		if raw := c.Query("hours"); raw != "" {
			if v, err := strconv.Atoi(raw); err == nil {
				hours = v
			}
		}
		if hours < 1 {
			hours = 1
		}
		if hours > 720 {
			hours = 720
		}
		rows, err := s.Check.Samples(site.ID, time.Now().Add(-time.Duration(hours)*time.Hour), 720)
		if err != nil {
			failErr(c, http.StatusInternalServerError, "sites.list_failed", err)
			return
		}
		c.JSON(http.StatusOK, gin.H{"hours": hours, "samples": rows})
	})
}

func (s *Server) siteForCheck(c *gin.Context) (model.Site, bool) {
	id := idParam(c)
	if id == 0 {
		fail(c, http.StatusBadRequest, "errors.invalid_request", nil)
		return model.Site{}, false
	}
	var site model.Site
	if err := s.db.First(&site, id).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			fail(c, http.StatusNotFound, "errors.not_found", nil)
		} else {
			failErr(c, http.StatusInternalServerError, "sites.list_failed", err)
		}
		return model.Site{}, false
	}
	return site, true
}
