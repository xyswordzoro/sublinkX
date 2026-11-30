package api

import (
	"fmt"
	"log"
	"net/http"
	"strings"
	"sync"
	"time"

	"sublink/middlewares"
	"sublink/models"
	"sublink/utils"

	"github.com/gin-gonic/gin"
	"github.com/golang-jwt/jwt/v5"
)

const (
	loginFailWindow       = 5 * time.Minute
	loginCaptchaThreshold = 2 // 连续失败 >= 2 次强制校验验证码
	loginLockThreshold    = 5 // 5 分钟内失败 >= 5 次锁定该 IP
	loginLockDuration     = 15 * time.Minute
)

type loginAttempt struct {
	fails     int
	firstFail time.Time
	lockedTil time.Time
}

var (
	loginMu       sync.Mutex
	loginAttempts = map[string]*loginAttempt{}
)

func checkLoginState(ip string, now time.Time) (locked bool, remain time.Duration, needCaptcha bool) {
	loginMu.Lock()
	defer loginMu.Unlock()
	a, ok := loginAttempts[ip]
	if !ok {
		return false, 0, false
	}
	if now.Before(a.lockedTil) {
		return true, a.lockedTil.Sub(now), true
	}
	if !a.firstFail.IsZero() && now.Sub(a.firstFail) > loginFailWindow {
		delete(loginAttempts, ip)
		return false, 0, false
	}
	return false, 0, a.fails >= loginCaptchaThreshold
}

func recordLoginFailure(ip string, now time.Time) (fails int, locked bool, needCaptcha bool) {
	loginMu.Lock()
	defer loginMu.Unlock()
	if len(loginAttempts) > 4096 {
		for k, v := range loginAttempts {
			if now.After(v.lockedTil) && now.Sub(v.firstFail) > loginFailWindow {
				delete(loginAttempts, k)
			}
		}
	}
	a, ok := loginAttempts[ip]
	if !ok || now.Sub(a.firstFail) > loginFailWindow {
		a = &loginAttempt{firstFail: now}
		loginAttempts[ip] = a
	}
	a.fails++
	if a.fails >= loginLockThreshold {
		a.lockedTil = now.Add(loginLockDuration)
		return a.fails, true, true
	}
	return a.fails, false, a.fails >= loginCaptchaThreshold
}

func resetLoginFailures(ip string) {
	loginMu.Lock()
	delete(loginAttempts, ip)
	loginMu.Unlock()
}

// GetToken 签发携带 TokenVersion 的 JWT
func GetToken(username string, tokenVersion int) (string, error) {
	expireDays := models.ReadConfig().ExpireDays
	if expireDays <= 0 {
		expireDays = 14
	}
	now := time.Now()
	c := &middlewares.JwtClaims{
		Username:     username,
		TokenVersion: tokenVersion,
		RegisteredClaims: jwt.RegisteredClaims{
			ExpiresAt: jwt.NewNumericDate(now.Add(time.Hour * 24 * time.Duration(expireDays))),
			IssuedAt:  jwt.NewNumericDate(now),
			Subject:   username,
		},
	}
	token := jwt.NewWithClaims(jwt.SigningMethodHS256, c)
	return token.SignedString(middlewares.GetSecret())
}

// GetCaptcha 获取图形数学验证码
func GetCaptcha(c *gin.Context) {
	id, bs4, _, err := utils.GetCaptcha()
	if err != nil {
		log.Println("获取验证码失败")
		c.JSON(http.StatusBadRequest, gin.H{
			"msg": "获取验证码失败",
		})
		return
	}
	c.JSON(http.StatusOK, gin.H{
		"code": "00000",
		"data": gin.H{
			"captchaKey":    id,
			"captchaBase64": bs4,
		},
		"msg": "获取验证码成功",
	})
}

// UserLogin 用户登录（含 IP 失败限流锁定、失败触发验证码、审计日志）
func UserLogin(c *gin.Context) {
	ip := c.ClientIP()
	now := time.Now()

	if locked, remain, _ := checkLoginState(ip, now); locked {
		mins := int(remain.Minutes()) + 1
		c.JSON(http.StatusTooManyRequests, gin.H{
			"code":        "42900",
			"needCaptcha": true,
			"msg":         fmt.Sprintf("登录失败次数过多，请 %d 分钟后再试", mins),
		})
		return
	}

	_, _, needCaptcha := checkLoginState(ip, now)
	if needCaptcha {
		capKey := strings.TrimSpace(c.PostForm("captchaKey"))
		capCode := strings.TrimSpace(c.PostForm("captchaCode"))
		if capKey == "" || capCode == "" || !utils.VerifyCaptcha(capKey, capCode) {
			c.JSON(http.StatusBadRequest, gin.H{
				"code":        "40001",
				"needCaptcha": true,
				"msg":         "请输入正确的图形验证码",
			})
			return
		}
	}

	username := strings.TrimSpace(c.PostForm("username"))
	password := c.PostForm("password")
	user := &models.User{Username: username, Password: password}
	if err := user.Verify(); err != nil {
		fails, nowLocked, reqCap := recordLoginFailure(ip, now)
		models.OpLogAdd("面板", "登录失败", fmt.Sprintf("账号 %s | IP %s | 连续失败 %d 次", username, ip, fails))
		if nowLocked {
			c.JSON(http.StatusTooManyRequests, gin.H{
				"code":        "42900",
				"needCaptcha": true,
				"msg":         "登录失败次数过多，该 IP 已被临时锁定 15 分钟",
			})
			return
		}
		c.JSON(http.StatusBadRequest, gin.H{
			"code":        "40000",
			"needCaptcha": reqCap,
			"msg":         "账号或者密码错误",
		})
		return
	}

	resetLoginFailures(ip)
	token, err := GetToken(user.Username, user.TokenVersion)
	if err != nil {
		log.Println("获取token失败", err)
		c.JSON(http.StatusInternalServerError, gin.H{
			"msg": "获取token失败",
		})
		return
	}
	models.OpLogAdd("面板", "用户登录", fmt.Sprintf("%s (%s)", user.Username, ip))

	c.JSON(http.StatusOK, gin.H{
		"code": "00000",
		"data": gin.H{
			"accessToken":  token,
			"tokenType":    "Bearer",
			"refreshToken": nil,
			"expires":      nil,
			"weakPassword": user.IsDefaultPassword(),
		},
		"msg": "登录成功",
	})
}

// UserOut 退出登录（自增 TokenVersion 使旧 JWT 立即失效）
func UserOut(c *gin.Context) {
	if username, ok := c.Get("username"); ok {
		if u, ok := username.(string); ok && u != "" {
			_ = models.BumpTokenVersion(u)
			models.OpLogAdd("面板", "退出登录", u)
		}
		c.JSON(http.StatusOK, gin.H{
			"code": "00000",
			"msg":  "退出成功",
		})
	}
}
