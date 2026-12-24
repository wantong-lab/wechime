package main

import (
	"path/filepath"
	"testing"

	"wx-todo-studio/core/internal/config"
)

func TestBuildSecretStoreBackends(t *testing.T) {
	home, err := config.ResolveHome(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("WX_TODO_SECRET_FILE", filepath.Join(home.Root, "secrets.json"))

	t.Setenv("WX_TODO_SECRET_BACKEND", "memory")
	if _, err := buildSecretStore(home); err != nil {
		t.Fatalf("memory backend: %v", err)
	}
	t.Setenv("WX_TODO_SECRET_BACKEND", "file")
	if _, err := buildSecretStore(home); err != nil {
		t.Fatalf("file backend: %v", err)
	}
	t.Setenv("WX_TODO_SECRET_BACKEND", "keychain")
	if _, err := buildSecretStore(home); err != nil {
		t.Fatalf("keychain backend: %v", err)
	}
	t.Setenv("WX_TODO_SECRET_BACKEND", "unsupported")
	if _, err := buildSecretStore(home); err == nil {
		t.Fatal("expected unsupported backend error")
	}
}
