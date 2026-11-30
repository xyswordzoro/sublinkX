package middlewares

import (
	"errors"
	"net/http"
	"strings"
	"sublink/models"

	"github.com/golang-jwt/jwt/v5"
	"github.com/gin-gonic/gin"
)

// GetSecret 运行时读取 JWT 密钥，避免包初始化早于 ConfigInit 导致密钥为空
func GetSecret() []byte {
	return []byte(models.ReadConfig().JwtSecret)
}

// JwtClaims jwt声明
type JwtClaims struct {
	Username     string `json:"username"`
	TokenVersion int    `json:"tv,omitempty"`
	jwt.RegisteredClaims
}

// AuthorToken 安全响应头 + JWT 鉴权中间件
func AuthorToken(c *gin.Context) {
	// 基础安全响应头
	c.Header("X-Content-Type-Options", "nosniff")
	c.Header("X-Frame-Options", "DENY")
	c.Header("Referrer-Policy", "same-origin")

	path := c.Request.URL.Path
	// 精确匹配白名单（注意：/api/v1/version/check 不放行，防止未登录滥用 GitHub API）
	if path == "/" || path == "/api/v1/version" || path == "/api/v1/auth/login" || path == "/api/v1/auth/captcha" {
		c.Next()
		return
	}
	// 前缀白名单
	prefixList := []string{"/static/", "/avatars/", "/c/"}
	for _, v := range prefixList {
		if strings.HasPrefix(path, v) {
			c.Next()
			return
		}
	}

	token := strings.TrimSpace(c.Request.Header.Get("Authorization"))
	if token == "" {
		c.JSON(http.StatusUnauthorized, gin.H{"code": 401, "msg": "请求未携带token"})
		c.Abort()
		return
	}
	// 去掉Bearer前缀
	token = strings.TrimSpace(strings.TrimPrefix(token, "Bearer "))
	parts := strings.Split(token, ".")
	if len(parts) != 3 {
		c.JSON(http.StatusUnauthorized, gin.H{"code": 401, "msg": "token格式错误"})
		c.Abort()
		return
	}
	mc, err := ParseToken(token)
	if err != nil {
		c.JSON(http.StatusUnauthorized, gin.H{
			"code": 401,
			"msg":  err.Error(),
		})
		c.Abort()
		return
	}
	// 校验 TokenVersion：退出登录或修改密码后旧 Token 立即失效
	if models.DB != nil {
		user := &models.User{Username: mc.Username}
		if err := user.Find(); err != nil || user.TokenVersion != mc.TokenVersion {
			c.JSON(http.StatusUnauthorized, gin.H{
				"code": 401,
				"msg":  "登录状态已失效，请重新登录",
			})
			c.Abort()
			return
		}
	}
	c.Set("username", mc.Username)
	c.Next()
}

// ParseToken 解析JWT
func ParseToken(tokenString string) (*JwtClaims, error) {
	secret := GetSecret()
	if len(secret) == 0 {
		return nil, errors.New("jwt secret is not configured")
	}
	token, err := jwt.ParseWithClaims(
		tokenString,
		&JwtClaims{},
		func(token *jwt.Token) (interface{}, error) {
			return secret, nil
		},
		jwt.WithValidMethods([]string{jwt.SigningMethodHS256.Alg()}),
	)
	if err != nil {
		return nil, err
	}
	if claims, ok := token.Claims.(*JwtClaims); ok && token.Valid {
		return claims, nil
	}
	return nil, errors.New("invalid token")
}
