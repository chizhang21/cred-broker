package main

import (
	"strings"
	"testing"
)

func TestDatabaseTransport(t *testing.T) {
	for _, tc := range []struct {
		dsn     string
		allowed bool
	}{
		{"postgres://localhost.invalid/db?sslmode=verify-full", true},
		{"postgres://127.0.0.1/db?sslmode=disable", true},
		{"host=/var/run/postgresql dbname=broker sslmode=disable", true},
		{"postgres://user:private-token@db.example/db?sslmode=disable", false},
		{"postgres://db.example/db?sslmode=prefer", false},
		{"postgres://db.example/db?sslmode=require", false},
		{"postgres://db.example/db?sslmode=verify-ca", false},
		{"host=127.0.0.1,db.example sslmode=disable", false},
		{"host=db1.example,db2.example sslmode=verify-full", true},
		{"postgres://user:private-token@db.example/db?sslmode=bad", false},
	} {
		_, err := databaseConfig(tc.dsn)
		if (err == nil) != tc.allowed {
			t.Errorf("%s allowed=%t", tc.dsn, err == nil)
		}
		if err != nil && strings.Contains(err.Error(), "private-token") {
			t.Fatal("database password in error")
		}
	}
}
