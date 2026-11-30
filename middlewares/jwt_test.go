package middlewares

import (
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"

	"sublink/models"

	"github.com/gin-gonic/gin"
	"github.com/glebarez/sqlite"
	"github.com/golang-jwt/jwt/v5"
	"gorm.io/gorm"
)

func TestAuthorTokenWhitelistHeadersAndRevocation(t *testing.T) {
	origWD, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	tmp := t.TempDir()
	if err := os.Chdir(tmp); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = os.Chdir(origWD) }()

	models.ConfigInit()
	secret := GetSecret()
	if len(secret) == 0 {
		t.Fatal("expected non-empty dynamic JWT secret after ConfigInit")
	}

	// 初始化临时数据库用于校验 TokenVersion
	db, err := gorm.Open(sqlite.Open(filepath.Join(tmp, "auth.db")), &gorm.Config{})
	if err != nil {
		t.Fatal(err)
	}
	origDB := models.DB
	models.DB = db
	defer func() {
		models.DB = origDB
		if sqlDB, err := db.DB(); err == nil {
			_ = sqlDB.Close()
		}
	}()
	if err := db.AutoMigrate(&models.User{}); err != nil {
		t.Fatal(err)
	}
	u := &models.User{Username: "admin", Password: "password123", Role: "admin"}
	if err := u.Create(); err != nil {
		t.Fatal(err)
	}

	gin.SetMode(gin.TestMode)
	r := gin.New()
	r.Use(AuthorToken)
	r.GET("/api/v1/version", func(c *gin.Context) { c.String(http.StatusOK, "0.22") })
	r.GET("/api/v1/version/check", func(c *gin.Context) { c.String(http.StatusOK, "ok") })
	r.GET("/api/v1/protected", func(c *gin.Context) { c.String(http.StatusOK, c.GetString("username")) })

	// 1. /api/v1/version 精确放行且带安全响应头
	wVer := httptest.NewRecorder()
	reqVer, _ := http.NewRequest(http.MethodGet, "/api/v1/version", nil)
	r.ServeHTTP(wVer, reqVer)
	if wVer.Code != http.StatusOK {
		t.Fatalf("expected 200 for /api/v1/version, got %d", wVer.Code)
	}
	if wVer.Header().Get("X-Frame-Options") != "DENY" || wVer.Header().Get("X-Content-Type-Options") != "nosniff" {
		t.Fatalf("missing expected security headers")
	}

	// 2. /api/v1/version/check 不在白名单，必须鉴权返回 401
	wChk := httptest.NewRecorder()
	reqChk, _ := http.NewRequest(http.MethodGet, "/api/v1/version/check", nil)
	r.ServeHTTP(wChk, reqChk)
	if wChk.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401 for unauthenticated /api/v1/version/check, got %d", wChk.Code)
	}

	// 3. 合法 Bearer token 放行
	tok := jwt.NewWithClaims(jwt.SigningMethodHS256, &JwtClaims{
		Username:     "admin",
		TokenVersion: 0,
		RegisteredClaims: jwt.RegisteredClaims{
			ExpiresAt: jwt.NewNumericDate(time.Now().Add(time.Hour)),
		},
	})
	signed, err := tok.SignedString(secret)
	if err != nil {
		t.Fatal(err)
	}

	w2 := httptest.NewRecorder()
	req2, _ := http.NewRequest(http.MethodGet, "/api/v1/protected", nil)
	req2.Header.Set("Authorization", "Bearer "+signed)
	r.ServeHTTP(w2, req2)
	if w2.Code != http.StatusOK || w2.Body.String() != "admin" {
		t.Fatalf("expected 200 admin, got %d %q", w2.Code, w2.Body.String())
	}

	// 4. 自增 TokenVersion（退出登录/改密）后，旧 Token 立即返回 401
	if err := models.BumpTokenVersion("admin"); err != nil {
		t.Fatal(err)
	}
	w3 := httptest.NewRecorder()
	req3, _ := http.NewRequest(http.MethodGet, "/api/v1/protected", nil)
	req3.Header.Set("Authorization", "Bearer "+signed)
	r.ServeHTTP(w3, req3)
	if w3.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401 after token revocation, got %d", w3.Code)
	}
}
