package storage

import (
	"context"
	"errors"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/example/gitea-jenkins-webhook/internal/history"
)

func TestIsValidUUID(t *testing.T) {
	for _, valid := range []string{
		"11111111-1111-4111-8111-111111111111",
		"aaaaaaaa-bbbb-4ccc-8ddd-eeeeeeeeeeee",
		"AAAAAAAA-BBBB-4CCC-8DDD-EEEEEEEEEEEE",
	} {
		if !history.IsValidUUID(valid) {
			t.Fatalf("expected valid UUID %q", valid)
		}
	}
	for _, invalid := range []string{"", "not-a-uuid", "11111111-1111-4111-8111", "11111111_1111_4111_8111_111111111111", "zzzzzzzz-zzzz-4zzz-8zzz-zzzzzzzzzzzz"} {
		if history.IsValidUUID(invalid) {
			t.Fatalf("expected invalid UUID %q", invalid)
		}
	}
}

func TestSanitizeDSNError(t *testing.T) {
	dsn := "postgres://user:supersecret@localhost:5432/db"
	err := sanitizeDSNError(errors.New("failed to connect to "+dsn+" with password supersecret"), dsn)
	if strings.Contains(err.Error(), "supersecret") || strings.Contains(err.Error(), dsn) {
		t.Fatalf("secret leaked in sanitized error: %v", err)
	}
	if sanitizeDSNError(nil, dsn) != nil {
		t.Fatal("nil error must stay nil")
	}
}

func TestLoadMigrations(t *testing.T) {
	fsys := fstest.MapFS{
		"migrations/0002_second.sql": &fstest.MapFile{Data: []byte("SELECT 2;")},
		"migrations/0001_first.sql":  &fstest.MapFile{Data: []byte("SELECT 1;")},
		"migrations/readme.txt":      &fstest.MapFile{Data: []byte("ignored")},
	}
	migrations, err := loadMigrations(fsys)
	if err != nil {
		t.Fatalf("loadMigrations: %v", err)
	}
	if len(migrations) != 2 || migrations[0].version != 1 || migrations[1].version != 2 {
		t.Fatalf("unexpected migrations order: %+v", migrations)
	}

	if _, err := loadMigrations(fstest.MapFS{"migrations/bad-name.sql": &fstest.MapFile{Data: []byte("x")}}); err == nil {
		t.Fatal("expected error for invalid migration filename")
	}
}

func TestOpenInvalidDSNDoesNotLeakPassword(t *testing.T) {
	_, err := Open(context.Background(), "postgres://user:supersecret@localhost:badport/db", nil)
	if err == nil {
		t.Skip("invalid dsn unexpectedly accepted")
	}
	if strings.Contains(err.Error(), "supersecret") {
		t.Fatalf("password leaked in Open error: %v", err)
	}
}
