package config

import (
	"os"
	"path/filepath"
	"testing"
)

func TestAttachmentExtractEnabledDefaultAndMigration(t *testing.T) {
	if !Default().AttachmentExtractEnabled {
		t.Fatal("AttachmentExtractEnabled must default to true")
	}
	dir := t.TempDir()
	path := filepath.Join(dir, "config.json")
	// Legacy config.json without the field keeps the new default (true).
	if err := os.WriteFile(path, []byte(`{"llm_backend":"ollama","llm_model":"qwen2.5:7b"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	mgr, err := NewManager(path)
	if err != nil {
		t.Fatal(err)
	}
	if !mgr.Current().AttachmentExtractEnabled {
		t.Fatal("legacy config without field should default attachment_extract_enabled=true")
	}
	if _, err := mgr.Update(func(c *Config) error {
		c.AttachmentExtractEnabled = false
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	mgr2, err := NewManager(path)
	if err != nil {
		t.Fatal(err)
	}
	if mgr2.Current().AttachmentExtractEnabled {
		t.Fatal("explicit false attachment_extract_enabled did not persist")
	}
}
