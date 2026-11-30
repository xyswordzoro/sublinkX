package models

import (
	"crypto/subtle"
	"errors"
	"strings"

	"golang.org/x/crypto/bcrypt"
)

type User struct {
	ID           int
	Username     string
	Password     string
	Role         string
	Nickname     string
	Avatar       string // 头像 URL（如 /avatars/admin_xxx.png），为空时前端显示首字母
	TokenVersion int    // 登录态版本号：退出登录或修改密码时自增，使旧 JWT 立即失效
}

func isBcryptHash(s string) bool {
	return len(s) >= 59 && (strings.HasPrefix(s, "$2a$") || strings.HasPrefix(s, "$2b$") || strings.HasPrefix(s, "$2y$"))
}

func hashPassword(raw string) (string, error) {
	if raw == "" || isBcryptHash(raw) {
		return raw, nil
	}
	hashed, err := bcrypt.GenerateFromPassword([]byte(raw), bcrypt.DefaultCost)
	if err != nil {
		return "", err
	}
	return string(hashed), nil
}

func (user *User) Create() error { // 创建用户
	hashed, err := hashPassword(user.Password)
	if err != nil {
		return err
	}
	user.Password = hashed
	return DB.Create(user).Error
}

func (user *User) Set(UpdateUser *User) error { // 设置用户（修改账号或密码时自增 TokenVersion 使旧会话失效）
	updates := map[string]interface{}{}
	if UpdateUser.Username != "" {
		updates["username"] = UpdateUser.Username
	}
	if UpdateUser.Password != "" {
		hashed, err := hashPassword(UpdateUser.Password)
		if err != nil {
			return err
		}
		updates["password"] = hashed
	}
	if UpdateUser.Nickname != "" {
		updates["nickname"] = UpdateUser.Nickname
	}
	if UpdateUser.Role != "" {
		updates["role"] = UpdateUser.Role
	}
	if UpdateUser.Avatar != "" {
		updates["avatar"] = UpdateUser.Avatar
	}
	if len(updates) == 0 {
		return nil
	}
	if UpdateUser.Username != "" || UpdateUser.Password != "" {
		var current User
		if err := DB.Where("username = ?", user.Username).First(&current).Error; err == nil {
			updates["token_version"] = current.TokenVersion + 1
		}
	}
	return DB.Model(&User{}).Where("username = ?", user.Username).Updates(updates).Error
}

// BumpTokenVersion 自增指定用户的 TokenVersion，立即吊销其所有已签发 JWT
func BumpTokenVersion(username string) error {
	if DB == nil || username == "" {
		return nil
	}
	var current User
	if err := DB.Where("username = ?", username).First(&current).Error; err != nil {
		return err
	}
	return DB.Model(&User{}).Where("id = ?", current.ID).Update("token_version", current.TokenVersion+1).Error
}

// IsDefaultPassword 判断账号是否仍在使用初始默认弱口令 admin / 123456
func (user *User) IsDefaultPassword() bool {
	if user.Username != "admin" {
		return false
	}
	if isBcryptHash(user.Password) {
		return bcrypt.CompareHashAndPassword([]byte(user.Password), []byte("123456")) == nil
	}
	return subtle.ConstantTimeCompare([]byte(user.Password), []byte("123456")) == 1
}

func (user *User) Verify() error { // 验证用户（兼容旧明文密码并自动升级为 bcrypt）
	var dbUser User
	if err := DB.Where("username = ?", user.Username).First(&dbUser).Error; err != nil {
		return err
	}
	if isBcryptHash(dbUser.Password) {
		if err := bcrypt.CompareHashAndPassword([]byte(dbUser.Password), []byte(user.Password)); err != nil {
			return errors.New("invalid credentials")
		}
	} else {
		if subtle.ConstantTimeCompare([]byte(dbUser.Password), []byte(user.Password)) != 1 {
			return errors.New("invalid credentials")
		}
		// 兼容旧版明文密码，验证通过后自动升级为 bcrypt 哈希
		if hashed, err := hashPassword(user.Password); err == nil {
			_ = DB.Model(&dbUser).Where("id = ?", dbUser.ID).Update("password", hashed).Error
			dbUser.Password = hashed
		}
	}
	*user = dbUser
	return nil
}

func (user *User) Find() error { // 查找用户
	return DB.Where("username = ?", user.Username).First(user).Error
}

func (user *User) All() ([]User, error) { // 获取所有用户
	var users []User
	err := DB.Find(&users).Error
	return users, err
}

func (user *User) Del() error { // 删除用户
	return DB.Delete(user).Error
}
