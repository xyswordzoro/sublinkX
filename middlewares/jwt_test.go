package middlewares

import (
	"net/http"
	"net/http/httptest"
	"os"
	"testing"
	"time"

	"sublink/models"

	"github.com/dgrijalva/jwt-go"
	"github.com/gin-gonic/gin"
)

func TestAuthorTokenAndDynamicSecret(t *testing.T) {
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

	gin.SetMode(gin.TestMode)
	r := gin.New()
	r.Use(AuthorToken)
	r.GET("/api/v1/protected", func(c *gin.Context) {
		c.String(http.StatusOK, c.GetString("username"))
	})

	// 1. 缺少 token 应返回 401
	w := httptest.NewRecorder()
	req, _ := http.NewRequest(http.MethodGet, "/api/v1/protected", nil)
	r.ServeHTTP(w, req)
	if w.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401 when missing token, got %d", w.Code)
	}

	// 2. 合法 Bearer token 放行并注入 username
	tok := jwt.NewWithClaims(jwt.SigningMethodHS256, &JwtClaims{
		Username: "admin",
		StandardClaims: jwt.StandardClaims{
			ExpiresAt: time.Now().Add(time.Hour).Unix(),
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
}
