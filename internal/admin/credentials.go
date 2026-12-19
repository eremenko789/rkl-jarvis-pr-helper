// Package admin реализует веб-панель администрирования сервиса.
package admin

import (
	"crypto/sha256"
	"crypto/subtle"
	"fmt"
	"os"
)

const (
	// EnvAdminUser — переменная окружения с логином администратора.
	EnvAdminUser = "WEBHOOK_ADMIN_USER"
	// EnvAdminPassword — переменная окружения с паролем администратора.
	EnvAdminPassword = "WEBHOOK_ADMIN_PASSWORD"
)

// Credentials хранит логин и пароль администратора панели.
type Credentials struct {
	Username string
	Password string
}

// CredentialsForAdmin читает учётные данные администратора, если панель включена.
// При пустом listenAddr панель отключена и переменные окружения не требуются.
func CredentialsForAdmin(listenAddr string, getenv func(string) string) (Credentials, error) {
	if listenAddr == "" {
		return Credentials{}, nil
	}
	if getenv == nil {
		getenv = os.Getenv
	}
	username := getenv(EnvAdminUser)
	if username == "" {
		return Credentials{}, fmt.Errorf("%s must be set when admin panel is enabled", EnvAdminUser)
	}
	password := getenv(EnvAdminPassword)
	if password == "" {
		return Credentials{}, fmt.Errorf("%s must be set when admin panel is enabled", EnvAdminPassword)
	}
	return Credentials{Username: username, Password: password}, nil
}

// Verify проверяет логин и пароль за постоянное время по SHA-256-хешам.
func (c Credentials) Verify(username, password string) bool {
	gotUser := sha256.Sum256([]byte(username))
	wantUser := sha256.Sum256([]byte(c.Username))
	gotPass := sha256.Sum256([]byte(password))
	wantPass := sha256.Sum256([]byte(c.Password))
	userOK := subtle.ConstantTimeCompare(gotUser[:], wantUser[:]) == 1
	passOK := subtle.ConstantTimeCompare(gotPass[:], wantPass[:]) == 1
	return userOK && passOK
}
