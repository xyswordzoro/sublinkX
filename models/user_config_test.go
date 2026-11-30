package models

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/glebarez/sqlite"
	"gorm.io/gorm"
)

func TestConfigInitCreatesDirAndDefaults(t *testing.T) {
	origWD, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	tmp := t.TempDir()
	if err := os.Chdir(tmp); err != nil {
		t.Fatal(err)
	}
	defer func() {
		_ = os.Chdir(origWD)
		configMu.Lock()
		configLoaded = false
		configMu.Unlock()
	}()

	configMu.Lock()
	configLoaded = false
	configMu.Unlock()

	ConfigInit()

	if _, err := os.Stat(filepath.Join(tmp, "db", "config.yaml")); err != nil {
		t.Fatalf("expected db/config.yaml to be created: %v", err)
	}
	cfg := ReadConfig()
	if cfg.Port != 8000 {
		t.Fatalf("expected default port 8000, got %d", cfg.Port)
	}
	if cfg.JwtSecret == "" {
		t.Fatalf("expected non-empty default jwt_secret")
	}

	SetConfig(Config{Port: 9090})
	cfg2 := ReadConfig()
	if cfg2.Port != 9090 || cfg2.JwtSecret != cfg.JwtSecret {
		t.Fatalf("SetConfig failed: got %+v", cfg2)
	}
}

func TestUserBcryptCreateAndLegacyUpgrade(t *testing.T) {
	dbPath := filepath.Join(t.TempDir(), "test.db")
	db, err := gorm.Open(sqlite.Open(dbPath), &gorm.Config{})
	if err != nil {
		t.Fatal(err)
	}
	origDB := DB
	DB = db
	defer func() {
		DB = origDB
		if sqlDB, err := db.DB(); err == nil {
			_ = sqlDB.Close()
		}
	}()

	if err := db.AutoMigrate(&User{}); err != nil {
		t.Fatal(err)
	}

	// 1. 新创建用户自动 bcrypt 哈希
	u := &User{Username: "alice", Password: "secret123", Role: "admin"}
	if err := u.Create(); err != nil {
		t.Fatalf("Create failed: %v", err)
	}
	if u.Password == "secret123" || !isBcryptHash(u.Password) {
		t.Fatalf("expected bcrypt hash, got %q", u.Password)
	}
	if err := (&User{Username: "alice", Password: "secret123"}).Verify(); err != nil {
		t.Fatalf("Verify valid password failed: %v", err)
	}
	if err := (&User{Username: "alice", Password: "wrong"}).Verify(); err == nil {
		t.Fatalf("Verify should fail for wrong password")
	}

	// 2. 兼容老明文密码并在首次登录验证通过后自动升级为 bcrypt
	if err := db.Create(&User{Username: "legacy", Password: "oldplain", Role: "admin"}).Error; err != nil {
		t.Fatal(err)
	}
	if err := (&User{Username: "legacy", Password: "oldplain"}).Verify(); err != nil {
		t.Fatalf("Verify legacy plaintext failed: %v", err)
	}
	var upgraded User
	if err := db.Where("username = ?", "legacy").First(&upgraded).Error; err != nil {
		t.Fatal(err)
	}
	if !isBcryptHash(upgraded.Password) {
		t.Fatalf("expected legacy password to be upgraded to bcrypt, got %q", upgraded.Password)
	}
}
