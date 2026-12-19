package admin

import (
	"errors"
	"strings"
	"testing"
)

func TestCredentialsForAdmin(t *testing.T) {
	env := func(values map[string]string) func(string) string {
		return func(key string) string { return values[key] }
	}

	if _, err := CredentialsForAdmin("", env(map[string]string{})); err != nil {
		t.Fatalf("disabled panel must not require credentials: %v", err)
	}

	creds, err := CredentialsForAdmin(":8081", env(map[string]string{
		EnvAdminUser:     "admin",
		EnvAdminPassword: "secret-value",
	}))
	if err != nil {
		t.Fatalf("credentials should load: %v", err)
	}
	if creds.Username != "admin" || creds.Password != "secret-value" {
		t.Fatalf("unexpected credentials: %+v", creds)
	}

	for _, missing := range []string{EnvAdminUser, EnvAdminPassword} {
		values := map[string]string{EnvAdminUser: "admin", EnvAdminPassword: "secret-value"}
		values[missing] = ""
		_, err := CredentialsForAdmin(":8081", env(values))
		if err == nil {
			t.Fatalf("expected error when %s is empty", missing)
		}
		if !strings.Contains(err.Error(), missing) {
			t.Fatalf("error should mention %s: %v", missing, err)
		}
		if strings.Contains(err.Error(), "secret-value") {
			t.Fatalf("error must not contain password: %v", err)
		}
		if errors.Is(err, nil) {
			t.Fatal("unreachable")
		}
	}

	creds = Credentials{Username: "admin", Password: "pass"}
	if !creds.Verify("admin", "pass") {
		t.Fatal("valid credentials must verify")
	}
	if creds.Verify("admin", "wrong") || creds.Verify("other", "pass") {
		t.Fatal("invalid credentials must not verify")
	}
}
