package api

import (
	"testing"
	"time"
)

func TestLoginRateLimiterAndCaptchaThreshold(t *testing.T) {
	ip := "203.0.113.42"
	resetLoginFailures(ip)
	defer resetLoginFailures(ip)

	now := time.Now()
	if locked, _, needCap := checkLoginState(ip, now); locked || needCap {
		t.Fatalf("fresh ip should not be locked or require captcha")
	}

	// 第 1 次失败：不触发验证码、不锁定
	_, locked, needCap := recordLoginFailure(ip, now)
	if locked || needCap {
		t.Fatalf("1st failure should not lock or require captcha")
	}

	// 第 2 次失败：触发验证码，未锁定
	_, locked, needCap = recordLoginFailure(ip, now.Add(time.Second))
	if locked || !needCap {
		t.Fatalf("2nd failure should require captcha without lock")
	}

	// 第 3、4 次失败：仍需验证码，未锁定
	recordLoginFailure(ip, now.Add(2*time.Second))
	recordLoginFailure(ip, now.Add(3*time.Second))
	if locked, _, needCap := checkLoginState(ip, now.Add(4*time.Second)); locked || !needCap {
		t.Fatalf("4th failure should still require captcha without lock")
	}

	// 第 5 次失败：触发 15 分钟锁定
	_, locked, _ = recordLoginFailure(ip, now.Add(5*time.Second))
	if !locked {
		t.Fatalf("5th failure should lock ip")
	}
	if locked, remain, _ := checkLoginState(ip, now.Add(6*time.Second)); !locked || remain <= 0 {
		t.Fatalf("expected locked state with positive remain duration")
	}

	// 登录成功重置后立即恢复正常
	resetLoginFailures(ip)
	if locked, _, needCap := checkLoginState(ip, now.Add(7*time.Second)); locked || needCap {
		t.Fatalf("expected clean state after reset")
	}
}
